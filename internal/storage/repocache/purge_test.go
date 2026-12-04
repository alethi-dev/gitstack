package repocache

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

var purgeNow = PurgeOptions{Age: time.Microsecond}

// markDeleted deletes repo and waits a moment, so a purge age of a
// microsecond has passed.
func (e *env) markDeleted(t *testing.T, repo string) {
	t.Helper()
	if err := e.refs.MarkDeleted(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
}

// A purge leaves nothing: no rows, no files, no cache on its server.
func TestPurgeRemovesEverything(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic")
	compact(t, wr.s, wr.repo, now)
	orphanWrite(t, e, wr.repo)
	keep := e.writer(t) // another repo in the same bucket
	keep.set("refs/heads/main")
	e.markDeleted(t, wr.repo)

	res, err := wr.s.m.Purge(context.Background(), wr.repo, purgeNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 8 { // two packs, a merged one and an orphan
		t.Fatalf("purge deleted %v", res.Files)
	}
	if _, err := e.refs.State(context.Background(), wr.repo); !errors.Is(err, refstore.ErrRepoNotFound) {
		t.Fatalf("state after purge: %v", err)
	}
	if got := e.bucketKeys(t, wr.repo); len(got) != 0 {
		t.Fatalf("bucket after purge %v", got)
	}
	if _, err := os.Stat(dirOf(wr.s, wr.repo)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the purging server kept its cache: %v", err)
	}
	e.wantIntact(t, keep.repo)
}

// Only a repo deleted long enough ago is purged.
func TestPurgeOnlyWhenDue(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	ctx := context.Background()
	if _, err := wr.s.m.Purge(ctx, wr.repo, purgeNow); !errors.Is(err, refstore.ErrNotDue) {
		t.Fatalf("purge of a live repo: %v", err)
	}
	e.markDeleted(t, wr.repo)
	if _, err := wr.s.m.Purge(ctx, wr.repo, PurgeOptions{}); !errors.Is(err, refstore.ErrNotDue) {
		t.Fatalf("purge a moment after the delete, with the 45-day default: %v", err)
	}
	if err := e.refs.Restore(ctx, wr.repo); err != nil {
		t.Fatal(err)
	}
	e.wantIntact(t, wr.repo)
}

// Another server still holds a synced cache of the repo. After the purge
// it serves nothing from it, cannot write, and drops the cache.
func TestPurgeAgainstAServerHoldingACache(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	other := e.server(t, "other", serverOpts{})
	sync1(t, other, wr.repo)
	e.markDeleted(t, wr.repo)
	if _, err := wr.s.m.Purge(context.Background(), wr.repo, purgeNow); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := other.m.Open(ctx, wr.repo); !errors.Is(err, refstore.ErrRepoNotFound) {
		t.Fatalf("read on a server holding a cache of the purged repo: %v", err)
	}
	if _, err := os.Stat(dirOf(other, wr.repo)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the other server kept its cache: %v", err)
	}
	if _, err := other.m.BeginWrite(ctx, wr.repo, WriteOptions{}); !errors.Is(err, refstore.ErrRepoNotFound) {
		t.Fatalf("write on the purged repo: %v", err)
	}
}

// The race: a server is writing the repo when the purge comes. While its
// lease is live the purge waits. A writer that stalls past its lease
// (never renewing) is purged around, and its late commit reaches nothing:
// the truth has no row for it, and its upload is gone with the prefix or
// left for the sweep.
func TestPurgeAndAWriterInFlight(t *testing.T) {
	// Not parallel: short lease.
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	ctx := context.Background()

	// A live writer holds the purge off, and its commit is refused once
	// the repo is deleted.
	live := e.server(t, "live", serverOpts{})
	w := live.begin(t, wr.repo)
	e.markDeleted(t, wr.repo)
	if _, err := wr.s.m.Purge(ctx, wr.repo, purgeNow); !errors.Is(err, refstore.ErrLeaseHeld) {
		t.Fatalf("purge beside a live writer: %v, want ErrLeaseHeld", err)
	}
	c := commitIn(t, w.Dir(), "", map[string]string{"x": "x"}, "while deleted")
	live.refused(t, w, ReasonStore, "", "update-ref", "refs/heads/x", c)
	end(t, w)

	// A writer that stops renewing: the purge goes ahead once its lease
	// expires, during its commit step, and the commit lands nowhere.
	if err := e.refs.Restore(ctx, wr.repo); err != nil {
		t.Fatal(err)
	}
	// The purge runs in the hook handler; its result crosses on a channel
	// (git's process sits between, out of the race detector's sight).
	purged := make(chan error, 1)
	stalls := e.server(t, "stalls", serverOpts{ttl: 1500 * time.Millisecond, renew: time.Hour,
		cs: []CommitStepOption{WithCrashPoints(func(p CrashPoint) error {
			if p != CrashAfterUpload {
				return nil
			}
			if err := e.refs.MarkDeleted(ctx, wr.repo); err != nil {
				return err
			}
			time.Sleep(1700 * time.Millisecond) // past the lease
			_, err := wr.s.m.Purge(ctx, wr.repo, purgeNow)
			purged <- err
			return nil
		})}})
	w = stalls.begin(t, wr.repo)
	main := cacheRefsOf(t, w.Dir())["refs/heads/main"]
	c = commitIn(t, w.Dir(), main, map[string]string{"y": "y"}, "stalled")
	r := stalls.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c, main)
	if !hookRefused(r) {
		t.Fatalf("the stalled write: exit %d\n%s", r.code, r.err)
	}
	w.End(ctx)
	if err := <-purged; err != nil {
		t.Fatalf("purge during the stalled commit step: %v", err)
	}
	if _, err := e.refs.State(ctx, wr.repo); !errors.Is(err, refstore.ErrRepoNotFound) {
		t.Fatalf("state: %v", err)
	}
	// The stalled write's upload was under the prefix, so it went too.
	if got := e.bucketKeys(t, wr.repo); len(got) != 0 {
		t.Fatalf("files of the purged repo left after the purge: %v", got)
	}
}

// A crash after the rows, or between file deletes, leaves files of a repo
// with no row and an unfinished repo_purged row; nothing can commit to
// it, and the next purge finishes it from the repo's own prefix.
func TestPurgeCrashAtEachStep(t *testing.T) {
	t.Parallel()
	for _, point := range []CrashPoint{CrashPurgeRows, CrashPurgeFile} {
		t.Run(string(point), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wr := e.writer(t)
			wr.set("refs/heads/main", "refs/heads/topic")
			e.markDeleted(t, wr.repo)
			opts := purgeNow
			opts.crash = func(p CrashPoint) error {
				if p == point {
					return errCrash
				}
				return nil
			}
			if _, err := wr.s.m.Purge(context.Background(), wr.repo, opts); !errors.Is(err, errCrash) {
				t.Fatalf("purge: %v, want the crash", err)
			}
			if len(e.bucketKeys(t, wr.repo)) == 0 {
				t.Fatal("the crash left no files to finish")
			}
			ctx := context.Background()
			if open, err := e.purgedOf(ctx); err != nil || !slices.Equal(open, []string{wr.repo}) {
				t.Fatalf("unfinished purges after the crash: %v %v", open, err)
			}
			if _, err := wr.s.m.Purge(ctx, wr.repo, purgeNow); err != nil {
				t.Fatalf("second purge: %v", err)
			}
			if got := e.bucketKeys(t, wr.repo); len(got) != 0 {
				t.Fatalf("files left after the second purge: %v", got)
			}
			if open, err := e.purgedOf(ctx); err != nil || len(open) != 0 {
				t.Fatalf("unfinished purges after the second purge: %v %v", open, err)
			}
			if _, err := wr.s.m.Purge(ctx, wr.repo, purgeNow); !errors.Is(err, refstore.ErrRepoNotFound) {
				t.Fatalf("a third purge: %v, want ErrRepoNotFound", err)
			}
		})
	}
}

// A purge refuses a bucket that is not this database's, before it
// touches a row.
func TestPurgeRefusesAnUnboundBucket(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	e.markDeleted(t, wr.repo)
	putOther := func() {
		if err := e.objs.Delete(context.Background(), BindingKey); err != nil {
			t.Fatal(err)
		}
		putBytes(t, e, BindingKey, "another-database\n")
	}
	putOther()
	if _, err := wr.s.m.Purge(context.Background(), wr.repo, purgeNow); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("purge into another database's bucket: %v", err)
	}
	if _, err := e.refs.State(context.Background(), wr.repo); err != nil {
		t.Fatalf("the refused purge touched the rows: %v", err)
	}
	if len(e.bucketKeys(t, wr.repo)) == 0 {
		t.Fatal("the refused purge deleted files")
	}
}

// A repo due for purge whose prefix holds a file newer than its delete
// was used after it (a restored undelete): the purge refuses, records an
// anomaly once, and touches nothing, until an operator resolves the
// anomaly, after which it purges.
func TestPurgeRefusesARepoUsedAfterItsDelete(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr := e.writer(t)
	wr.set("refs/heads/main")
	e.markDeleted(t, wr.repo)
	// Every file reads as written after the delete.
	opts := purgeNow
	opts.usedSlack = -time.Hour
	keys := e.bucketKeys(t, wr.repo)
	for range 2 {
		if _, err := wr.s.m.Purge(ctx, wr.repo, opts); !errors.Is(err, ErrUsedAfterDelete) {
			t.Fatalf("purge of a repo used after its delete: %v, want ErrUsedAfterDelete", err)
		}
	}
	open, err := e.refs.Anomalies(ctx, wr.repo)
	if err != nil || len(open) != 1 || open[0].Kind != refstore.AnomalyUsedAfterDelete {
		t.Fatalf("anomalies %+v %v, want one %s", open, err, refstore.AnomalyUsedAfterDelete)
	}
	if got := e.bucketKeys(t, wr.repo); !slices.Equal(got, keys) {
		t.Fatalf("the refused purge touched the bucket: %v", got)
	}
	if _, err := e.refs.State(ctx, wr.repo); err != nil {
		t.Fatalf("the refused purge touched the rows: %v", err)
	}
	if err := e.refs.ResolveAnomaly(ctx, wr.repo, open[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := wr.s.m.Purge(ctx, wr.repo, opts); err != nil {
		t.Fatalf("purge once the anomaly is resolved: %v", err)
	}
	if got := e.bucketKeys(t, wr.repo); len(got) != 0 {
		t.Fatalf("files left: %v", got)
	}
}

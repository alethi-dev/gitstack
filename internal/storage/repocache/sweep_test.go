package repocache

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
)

var sweepNow = SweepOptions{MinAge: time.Microsecond}

func sweep(t *testing.T, e *env, opts SweepOptions) SweepResult {
	t.Helper()
	res, err := SweepOrphans(context.Background(), e.refs, e.objs, e.scoped(opts))
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return res
}

// orphanWrite makes a write whose upload lands and whose commit never
// runs, as a server dying between the two would, and returns the orphan's
// bucket keys.
func orphanWrite(t *testing.T, e *env, repo string) []string {
	t.Helper()
	before := e.bucketKeys(t, repo)
	s := e.server(t, "dies", serverOpts{cs: []CommitStepOption{WithCrashPoints(func(p CrashPoint) error {
		if p == CrashAfterUpload {
			return errCrash
		}
		return nil
	})}})
	w := s.begin(t, repo)
	main := cacheRefsOf(t, w.Dir())["refs/heads/main"]
	c := commitIn(t, w.Dir(), main, map[string]string{"orphan": ulid.Make().String()}, "never committed")
	s.refused(t, w, ReasonStore, "", "update-ref", "refs/heads/main", c)
	end(t, w)
	keys := slices.DeleteFunc(e.bucketKeys(t, repo), func(k string) bool { return slices.Contains(before, k) })
	if len(keys) != 2 {
		t.Fatalf("the crashed upload left %v", keys)
	}
	return keys
}

// The sweep deletes the files no row lists and nothing else: live packs
// and the tombstones compaction left keep their files.
func TestSweepDeletesOnlyOrphans(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic")
	compact(t, wr.s, wr.repo, now) // two tombstones and a live merged pack
	wr.set("refs/heads/topic")
	orphan := orphanWrite(t, e, wr.repo)
	keep := slices.DeleteFunc(e.bucketKeys(t, wr.repo), func(k string) bool { return slices.Contains(orphan, k) })

	res := sweep(t, e, sweepNow)
	if !slices.Equal(slices.Sorted(slices.Values(res.Deleted)), slices.Sorted(slices.Values(orphan))) {
		t.Fatalf("deleted %v, want the orphan %v", res.Deleted, orphan)
	}
	if got := e.bucketKeys(t, wr.repo); !slices.Equal(got, keep) {
		t.Fatalf("bucket after the sweep %v, want %v", got, keep)
	}
	e.wantIntact(t, wr.repo)
	if res := sweep(t, e, sweepNow); len(res.Deleted) != 0 {
		t.Fatalf("second sweep deleted %v", res.Deleted)
	}
}

// An orphan younger than MinAge may be an upload whose commit is on its
// way: it stays.
func TestSweepKeepsYoungFiles(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	orphan := orphanWrite(t, e, wr.repo)
	res := sweep(t, e, SweepOptions{MinAge: time.Hour})
	if len(res.Deleted) != 0 {
		t.Fatalf("sweep %+v, want the young orphan kept", res)
	}
	for _, k := range orphan {
		if !slices.Contains(e.bucketKeys(t, wr.repo), k) {
			t.Fatalf("young orphan %s deleted", k)
		}
	}
}

// The race the sweep must win: an upload whose commit comes after the
// sweep looked. Here the commit step stalls between its upload and its
// transaction for longer than MinAge, and the sweep runs in the gap and
// deletes the upload's files. The late commit is refused, not recorded,
// so no ref ever points into the deleted files, and a retry commits under
// a fresh name.
func TestSweepRefusesALateCommit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	// The hook handler runs the sweep; git's process sits between it and
	// this goroutine, where the race detector sees no ordering, so the
	// result crosses on a channel.
	var swept atomic.Bool
	sweeps := make(chan []string, 1)
	s := e.server(t, "stalls", serverOpts{cs: []CommitStepOption{WithCrashPoints(func(p CrashPoint) error {
		if p == CrashAfterUpload && swept.CompareAndSwap(false, true) {
			res, err := SweepOrphans(context.Background(), e.refs, e.objs, e.scoped(sweepNow))
			sweeps <- res.Deleted
			return err
		}
		return nil
	})}})
	w := s.begin(t, wr.repo)
	main := cacheRefsOf(t, w.Dir())["refs/heads/main"]
	c := commitIn(t, w.Dir(), main, map[string]string{"late": "late"}, "late")
	refsBefore, vBefore := e.truth(t, wr.repo)
	s.refused(t, w, ReasonPackSwept, "", "update-ref", "refs/heads/main", c, main)
	deleted := <-sweeps
	if len(deleted) != 2 {
		t.Fatalf("the sweep in the gap deleted %v, want the upload's two files", deleted)
	}
	if refs, v := e.truth(t, wr.repo); v != vBefore || refs["refs/heads/main"] != refsBefore["refs/heads/main"] {
		t.Fatalf("the late commit moved the truth: main %s at v%d", refs["refs/heads/main"], v)
	}
	e.wantIntact(t, wr.repo)

	// The refusal is retryable: the retry uploads under a fresh name.
	if !errors.Is(&Refusal{Reason: ReasonPackSwept}, ErrRetry) {
		t.Fatal("a swept upload's refusal does not match ErrRetry")
	}
	s.must(t, w, "", "update-ref", "refs/heads/main", c, main)
	end(t, w)
	for _, f := range e.rowPacks(t, wr.repo) {
		for _, d := range deleted {
			if PackKey(wr.repo, f, ".pack") == d {
				t.Fatalf("a row names the swept file %s", d)
			}
		}
	}
	e.wantIntact(t, wr.repo)
}

// A crash after the claim, or between one file's deletes, loses nothing:
// a claimed file can never get a row, and the next sweep finishes.
func TestSweepCrashAtEachStep(t *testing.T) {
	t.Parallel()
	for _, point := range []CrashPoint{CrashSweepClaimed, CrashSweepDeleted} {
		t.Run(string(point), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wr := e.writer(t)
			wr.set("refs/heads/main")
			orphan := orphanWrite(t, e, wr.repo)
			opts := sweepNow
			opts.crash = func(p CrashPoint) error {
				if p == point {
					return errCrash
				}
				return nil
			}
			if _, err := SweepOrphans(context.Background(), e.refs, e.objs, e.scoped(opts)); !errors.Is(err, errCrash) {
				t.Fatalf("sweep: %v, want the crash", err)
			}
			e.wantIntact(t, wr.repo)
			res := sweep(t, e, sweepNow)
			left := e.bucketKeys(t, wr.repo)
			for _, k := range orphan {
				if slices.Contains(left, k) {
					t.Fatalf("the rerun left %s (deleted %v)", k, res.Deleted)
				}
			}
			e.wantIntact(t, wr.repo)
		})
	}
}

// The sweep works from upload records alone and never lists the bucket:
// files no record names stay, whatever they are (a repo the database has
// no row for, keys outside the pack layout). The audit reports them.
func TestSweepLeavesFilesNoRecordNames(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	ghost := ulid.Make().String()
	keys := []string{
		PackKey(ghost, NewPackFile(sha(1)), ".pack"),
		PackKey(ghost, NewPackFile(sha(2)), ".idx"),
		"repos/" + ghost + "/notes.txt", "repos/" + ghost + "/packs/not-a-pack.pack", "feedback/x.png",
	}
	for _, k := range keys {
		putBytes(t, e, k, k)
	}
	lists := len(e.objs.Lists())
	res := sweep(t, e, sweepNow)
	if len(res.Deleted) != 0 {
		t.Fatalf("sweep %+v, want nothing deleted", res)
	}
	if got := e.objs.Lists()[lists:]; len(got) != 0 {
		t.Fatalf("the sweep listed the bucket: %q", got)
	}
	for _, k := range keys {
		if _, err := e.objs.Get(ctx, k); err != nil {
			t.Fatalf("key %s: %v", k, err)
		}
	}
}

// A sweep refuses to run against a bucket that is not this database's:
// one with another database's marker, or none.
func TestSweepRefusesAnUnboundBucket(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	orphan := orphanWrite(t, e, wr.repo)
	ctx := context.Background()
	if err := e.objs.Delete(ctx, BindingKey); err != nil {
		t.Fatal(err)
	}
	if _, err := SweepOrphans(ctx, e.refs, e.objs, e.scoped(sweepNow)); !errors.Is(err, ErrUnbound) {
		t.Fatalf("sweep with no marker: %v, want ErrUnbound", err)
	}
	putBytes(t, e, BindingKey, "someone-else\n")
	if _, err := SweepOrphans(ctx, e.refs, e.objs, e.scoped(sweepNow)); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("sweep with another marker: %v, want ErrBindingMismatch", err)
	}
	for _, k := range orphan {
		if _, err := e.objs.Get(ctx, k); err != nil {
			t.Fatalf("orphan %s deleted by a refused sweep: %v", k, err)
		}
	}
}

// Past either cap a sweep deletes nothing at all and fails.
func TestSweepCaps(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	// Five repos with files: four with one orphan each, one with two.
	var repos []string
	for i := range 5 {
		repo := e.newRepo(t)
		repos = append(repos, repo)
		for j := range 1 + i/4 {
			e.fakeUpload(t, repo, NewPackFile(sha(byte(i*2+j))))
		}
	}
	all := func() int {
		n := 0
		for _, r := range repos {
			n += len(e.bucketKeys(t, r))
		}
		return n
	}
	for name, opts := range map[string]SweepOptions{
		"files": {MinAge: time.Microsecond, MaxFiles: 11},
		"repos": {MinAge: time.Microsecond, MaxRepoShare: 0.5}, // 5 repos: at most 3
	} {
		if _, err := SweepOrphans(ctx, e.refs, e.objs, e.scoped(opts)); !errors.Is(err, ErrSweepCap) {
			t.Fatalf("%s cap: %v, want ErrSweepCap", name, err)
		}
		if n := all(); n != 12 {
			t.Fatalf("%s cap: %d of 12 files left", name, n)
		}
	}
	res := sweep(t, e, SweepOptions{MinAge: time.Microsecond, MaxFiles: 12, MaxRepoShare: 1})
	if len(res.Deleted) != 12 || all() != 0 {
		t.Fatalf("sweep within the caps %+v", res)
	}
}

// One repo's failed claim is logged and skipped; the rest are swept.
func TestSweepContinuesPastAFailedClaim(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	bad, good := e.newRepo(t), e.newRepo(t)
	for _, repo := range []string{bad, good} {
		e.fakeUpload(t, repo, NewPackFile(sha(3)))
	}
	opts := sweepNow
	opts.claim = func(ctx context.Context, repo string, files []string) (refstore.Orphans, error) {
		if repo == bad {
			return refstore.Orphans{}, errors.New("postgres hiccup")
		}
		return e.refs.ClaimOrphans(ctx, repo, files)
	}
	res := sweep(t, e, opts)
	if !slices.Equal(res.Failed, []string{bad}) || len(res.Deleted) != 2 || len(e.bucketKeys(t, bad)) != 2 || len(e.bucketKeys(t, good)) != 0 {
		t.Fatalf("sweep %+v", res)
	}
}

// A pack file of a known repo with no upload record and no pack row is
// not known to be an orphan: the sweep leaves it and reports it. Upload
// records go once their files are deleted.
func TestSweepNeedsAnUploadRecord(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	orphan := orphanWrite(t, e, wr.repo) // recorded by the commit step
	stranger := NewPackFile(sha(4))
	for _, ext := range []string{".pack", ".idx"} {
		putBytes(t, e, PackKey(wr.repo, stranger, ext), "x")
	}
	res := sweep(t, e, sweepNow)
	if !slices.Equal(slices.Sorted(slices.Values(res.Deleted)), slices.Sorted(slices.Values(orphan))) {
		t.Fatalf("sweep %+v, want the recorded orphan deleted and the stranger kept", res)
	}
	if got := e.bucketKeys(t, wr.repo); !slices.Contains(got, PackKey(wr.repo, stranger, ".pack")) {
		t.Fatalf("the stranger was deleted: %v", got)
	}
	sn, err := e.refs.Snapshot(context.Background(), wr.repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(context.Background())
	if u, err := sn.UploadsOf(context.Background()); err != nil || len(u) != 0 {
		t.Fatalf("upload records after the sweep: %v %v", u, err)
	}
}

// fakeUpload records an upload of file for repo and puts its two files,
// as an uploader that died before its commit leaves them.
func (e *env) fakeUpload(t *testing.T, repo, file string) {
	t.Helper()
	if err := e.refs.BeginUpload(context.Background(), repo, file); err != nil {
		t.Fatal(err)
	}
	putBytes(t, e, PackKey(repo, file, ".pack"), "p")
	putBytes(t, e, PackKey(repo, file, ".idx"), "i")
}

func putBytes(t *testing.T, e *env, key, body string) {
	t.Helper()
	b := []byte(body)
	if err := e.objs.Put(context.Background(), key, bytes.NewReader(b), int64(len(b)), objstore.SumOf(b)); err != nil {
		t.Fatal(err)
	}
}

// sha is a fake 40-hex pack checksum.
func sha(n byte) string {
	b := bytes.Repeat([]byte{'a' + n%6}, 40)
	return string(b)
}

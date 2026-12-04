package repocache

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
)

var cleanNow = TombstoneOptions{RefAge: time.Microsecond, PackAge: time.Microsecond}

// clean runs a full integrity check of repo, which a replaced pack's
// files wait for, then the cleanup.
func clean(t *testing.T, e *env, repo string, opts TombstoneOptions) TombstoneResult {
	t.Helper()
	e.fullChecked(t, repo)
	res, err := CleanTombstones(context.Background(), e.refs, e.objs, repo, opts)
	if err != nil {
		t.Fatalf("clean tombstones: %v", err)
	}
	return res
}

// Old ref tombstones go and the horizon rises; replaced packs lose their
// files and rows; the repo stays whole and fills from what is left.
func TestCleanTombstones(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b", "refs/heads/c")
	wr.del("refs/heads/a") // v4
	merged := compact(t, wr.s, wr.repo, now)
	wr.set("refs/heads/d") // a young pack, live

	res := clean(t, e, wr.repo, cleanNow)
	if res.Refs != 1 || res.Horizon != 4 || len(res.Packs) != 3 || len(res.Kept) != 0 {
		t.Fatalf("cleanup %+v", res)
	}
	live := e.rowPacks(t, wr.repo)
	if got := e.allPacks(t, wr.repo); len(got) != 2 || got[merged.File] != "" {
		t.Fatalf("pack rows after the cleanup %v, want the merged pack and d's", got)
	}
	var want []string
	for _, f := range live {
		want = append(want, packKeys(wr.repo, f)...)
	}
	slices.Sort(want)
	if got := e.bucketKeys(t, wr.repo); !slices.Equal(got, want) {
		t.Fatalf("bucket %v, want only the live packs' files %v", got, want)
	}
	e.wantIntact(t, wr.repo)
	fresh := e.server(t, "fresh", serverOpts{})
	sync1(t, fresh, wr.repo)
	e.wantMatch(t, wr.repo, dirOf(fresh, wr.repo))
	if again := clean(t, e, wr.repo, cleanNow); again.Refs != 0 || len(again.Packs) != 0 {
		t.Fatalf("second cleanup %+v", again)
	}
}

// Young tombstones stay.
func TestCleanTombstonesKeepsYoungOnes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	wr.del("refs/heads/a")
	compact(t, wr.s, wr.repo, now)
	before := e.bucketKeys(t, wr.repo)
	res := clean(t, e, wr.repo, TombstoneOptions{})
	if res.Refs != 0 || len(res.Packs) != 0 || res.Horizon != 0 {
		t.Fatalf("cleanup with the default week %+v", res)
	}
	if got := e.bucketKeys(t, wr.repo); !slices.Equal(got, before) {
		t.Fatalf("bucket changed: %v", got)
	}
}

// Caches at every age stay correct across a cleanup: one older than the
// new horizon cold-fills (and loses the deleted ref), one newer stays
// current.
func TestCachesAcrossATombstoneCleanup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a")
	old := e.server(t, "old", serverOpts{})
	sync1(t, old, wr.repo) // v1: a, and the first pack
	wr.set("refs/heads/b", "refs/heads/c")
	wr.del("refs/heads/a") // v4
	recent := e.server(t, "recent", serverOpts{})
	sync1(t, recent, wr.repo)
	compact(t, wr.s, wr.repo, now)
	clean(t, e, wr.repo, cleanNow)

	if got := sync1(t, old, wr.repo); !got.Full {
		t.Fatalf("sync of a cache older than the horizon %+v, want a full one", got)
	}
	e.wantMatch(t, wr.repo, dirOf(old, wr.repo))
	if _, ok := cacheRefsOf(t, dirOf(old, wr.repo))["refs/heads/a"]; ok {
		t.Fatal("the old cache kept a ref whose tombstone was dropped")
	}
	if got := sync1(t, recent, wr.repo); !got.Current {
		t.Fatalf("sync of a cache past the horizon %+v, want current", got)
	}
	e.wantIntact(t, wr.repo)
}

// The race this deletion has to survive: a sync whose snapshot predates
// the swap is still downloading an old pack when its files are deleted
// (here at once; in production a week later). The sync must fail or
// recover, never fill a cache that lacks objects. An incremental sync
// retries in full from a new snapshot and finishes; a cold fill fails and
// records nothing, and the next one succeeds.
func TestSyncRacingATombstoneCleanup(t *testing.T) {
	t.Parallel()
	for _, warm := range []bool{true, false} {
		name := map[bool]string{true: "incremental", false: "cold"}[warm]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wr := e.writer(t)
			wr.set("refs/heads/a")
			first := e.rowPacks(t, wr.repo)
			s := e.server(t, "racer", serverOpts{})
			if warm {
				sync1(t, s, wr.repo) // v1
			}
			wr.set("refs/heads/b", "refs/heads/c")
			// The download to hold: one the racer lacks.
			target := PackKey(wr.repo, first[0], ".pack")
			if warm {
				lacks := slices.DeleteFunc(e.rowPacks(t, wr.repo), func(f string) bool { return f == first[0] })
				target = PackKey(wr.repo, lacks[0], ".pack")
			}
			var armed atomic.Bool
			armed.Store(true)
			started, proceed := make(chan struct{}), make(chan struct{})
			e.objs.BeforeGet(func(key string) {
				if key == target && armed.CompareAndSwap(true, false) {
					close(started)
					<-proceed
				}
			})
			done := make(chan error)
			go func() {
				_, err := s.m.Sync(context.Background(), wr.repo)
				done <- err
			}()
			<-started
			compact(t, wr.s, wr.repo, now)
			if res := clean(t, e, wr.repo, cleanNow); len(res.Packs) != 3 {
				t.Fatalf("cleanup %+v", res)
			}
			close(proceed)
			err := <-done
			e.objs.BeforeGet(nil)
			if warm {
				if err != nil {
					t.Fatalf("incremental sync across the cleanup: %v", err)
				}
			} else {
				if !errors.Is(err, objstore.ErrNotFound) {
					t.Fatalf("cold fill across the cleanup: %v, want the missing pack", err)
				}
				if st, _ := (&cache{dir: dirOf(s, wr.repo)}).readState(); st != nil {
					t.Fatalf("a failed cold fill recorded state %+v", st)
				}
				sync1(t, s, wr.repo)
			}
			e.wantMatch(t, wr.repo, dirOf(s, wr.repo))
			if got, want := objectsIn(t, dirOf(s, wr.repo)), objectsIn(t, dirOf(wr.s, wr.repo)); !slices.Equal(got, want) {
				t.Fatalf("the racer holds %d objects, the repo %d", len(got), len(want))
			}
		})
	}
}

// A crash between the deletes, or before the row goes, loses nothing: a
// tombstone row whose files are gone is never read, and the rerun
// finishes.
func TestCleanTombstonesCrashAtEachStep(t *testing.T) {
	t.Parallel()
	for _, point := range []CrashPoint{CrashTombstonePackDeleted, CrashTombstoneFilesDeleted} {
		t.Run(string(point), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wr := e.writer(t)
			wr.set("refs/heads/a")
			behind := e.server(t, "behind", serverOpts{})
			sync1(t, behind, wr.repo)
			wr.set("refs/heads/b", "refs/heads/c")
			merged := compact(t, wr.s, wr.repo, now)
			opts := cleanNow
			opts.crash = func(p CrashPoint) error {
				if p == point {
					return errCrash
				}
				return nil
			}
			e.fullChecked(t, wr.repo)
			if _, err := CleanTombstones(context.Background(), e.refs, e.objs, wr.repo, opts); !errors.Is(err, errCrash) {
				t.Fatalf("cleanup: %v, want the crash", err)
			}
			e.wantIntact(t, wr.repo)
			sync1(t, behind, wr.repo)
			e.wantMatch(t, wr.repo, dirOf(behind, wr.repo))
			fresh := e.server(t, "fresh", serverOpts{})
			sync1(t, fresh, wr.repo)
			e.wantMatch(t, wr.repo, dirOf(fresh, wr.repo))

			clean(t, e, wr.repo, cleanNow)
			if got, want := e.bucketKeys(t, wr.repo), packKeys(wr.repo, merged.File); !slices.Equal(got, want) {
				t.Fatalf("bucket after the rerun %v, want %v", got, want)
			}
			if got := e.allPacks(t, wr.repo); len(got) != 1 {
				t.Fatalf("pack rows after the rerun %v", got)
			}
			e.wantIntact(t, wr.repo)
		})
	}
}

// A replaced pack whose replacement is not whole in the bucket keeps its
// files: the check runs before any delete.
func TestCleanTombstonesKeepsFilesWhenTheReplacementIsMissing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	old := e.rowPacks(t, wr.repo)
	merged := compact(t, wr.s, wr.repo, now)
	e.fullChecked(t, wr.repo)
	if err := e.objs.Delete(context.Background(), PackKey(wr.repo, merged.File, ".idx")); err != nil {
		t.Fatal(err)
	}
	res, err := CleanTombstones(context.Background(), e.refs, e.objs, wr.repo, cleanNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Packs) != 0 || len(res.Kept) != 2 {
		t.Fatalf("cleanup %+v, want both tombstones kept", res)
	}
	for _, f := range old {
		for _, k := range packKeys(wr.repo, f) {
			if !slices.Contains(e.bucketKeys(t, wr.repo), k) {
				t.Fatalf("%s deleted though its replacement is broken", k)
			}
		}
	}
}

// Tombstone cleanup refuses a bucket that is not this database's, before
// it drops a row or deletes a file.
func TestCleanTombstonesRefusesAnUnboundBucket(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	wr.del("refs/heads/a")
	compact(t, wr.s, wr.repo, now)
	before := e.bucketKeys(t, wr.repo)
	if err := e.objs.Delete(context.Background(), BindingKey); err != nil {
		t.Fatal(err)
	}
	if _, err := CleanTombstones(context.Background(), e.refs, e.objs, wr.repo, cleanNow); !errors.Is(err, ErrUnbound) {
		t.Fatalf("cleanup with no marker: %v, want ErrUnbound", err)
	}
	if got := e.bucketKeys(t, wr.repo); !slices.Equal(got, before) {
		t.Fatalf("bucket changed: %v", got)
	}
	if st, _ := e.refs.State(context.Background(), wr.repo); st.TombstoneHorizon != 0 {
		t.Fatalf("horizon moved to %d", st.TombstoneHorizon)
	}
}

// A replaced pack's files wait for a full integrity check that passed on
// a snapshot showing the swap; a check from before the swap, or one that
// failed since, does not count.
func TestCleanTombstonesWaitsForAFullCheck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	old := e.rowPacks(t, wr.repo)
	e.fullChecked(t, wr.repo) // before the swap
	compact(t, wr.s, wr.repo, now)
	ctx := context.Background()
	res, err := CleanTombstones(ctx, e.refs, e.objs, wr.repo, cleanNow)
	if err != nil || len(res.Packs) != 0 || len(res.Unchecked) != 2 {
		t.Fatalf("cleanup with no full check since the swap: %+v %v", res, err)
	}
	e.fullChecked(t, wr.repo)
	if err := e.refs.FailCheck(ctx, wr.repo); err != nil { // a failure since
		t.Fatal(err)
	}
	if res, err := CleanTombstones(ctx, e.refs, e.objs, wr.repo, cleanNow); err != nil || len(res.Packs) != 0 {
		t.Fatalf("cleanup after a failed check: %+v %v", res, err)
	}
	for _, f := range old {
		if !slices.Contains(e.bucketKeys(t, wr.repo), PackKey(wr.repo, f, ".pack")) {
			t.Fatalf("%s deleted before a full check covered it", f)
		}
	}
	if res := clean(t, e, wr.repo, cleanNow); len(res.Packs) != 2 {
		t.Fatalf("cleanup after a full check: %+v", res)
	}
}

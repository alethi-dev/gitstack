package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/oklog/ulid/v2"
)

// The operations under the cloud storage core
// (docs/design/2026-10-17-cloud-storage.md): repocache.Locker is
// repolock's backend, so a write takes the repo's lease and runs in its
// cache, and its ref changes reach the truth (Postgres and the bucket)
// through the commit step. The volume copy is what the repo was before.

// coreCommitFixture is newCommitFixture on a repo of its own (the truth's
// rows outlive the test's bucket), stored in a storage core that is
// repolock's backend for the test.
func coreCommitFixture(t *testing.T) (commitFixture, *repocachetest.Core) {
	t.Helper()
	f := newCommitFixtureFor(t, gitserver.RepoIDFor(ulid.Make().String(), "dev", "repo"))
	core := repocachetest.New(t, repocachetest.Options{})
	quietSizes(t)
	core.Store(t, f.repo.ID, f.bare)
	core.Use(t)
	return f, core
}

// freeOnPublish is the fixture's app, which on every BranchesMoved also
// takes the repo's write itself: the events must go out once the
// operation's write has ended, since the app's handlers write the repo
// back (the CI sweep), and a held write would keep them waiting.
type freeOnPublish struct {
	*commitCallbacks
	t    *testing.T
	repo gitserver.RepoID
}

func (c freeOnPublish) Publish(ctx context.Context, ev gitserver.Event) error {
	if _, ok := ev.(gitserver.BranchesMoved); ok {
		actx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		w, err := repolock.Acquire(actx, repolock.Repo{ID: c.repo.ID})
		if err != nil {
			c.t.Errorf("an event published while the operation held the repo's write: %v", err)
		} else {
			w.End(ctx)
		}
	}
	return c.commitCallbacks.Publish(ctx, ev)
}

// CommitFiles under the storage core builds its commit in the write's
// cache and moves the branch through the commit step: the branch, the
// manifest and the new review's patchset pin are in the truth with every
// object they reach, the quarantine is gone, and the volume holds none of
// it. A second commit on top extends the review as patchset 2.
func TestCommitFilesUnderTheStorageCore(t *testing.T) {
	f, core := coreCommitFixture(t)
	f.st.cb = freeOnPublish{commitCallbacks: f.cb, t: t, repo: f.repo}
	f.st.srv.opts.publisher = f.st.cb
	ctx := context.Background()

	req := f.req("fix-a", f.main, write("a", "a2\n"), write("new/n.txt", "n\n"), gitserver.FileEdit{Path: "dir/f", Delete: true})
	req.NewReview, req.Title = true, "fix: a"
	res, err := f.st.CommitFiles(ctx, req)
	if err != nil {
		t.Fatalf("CommitFiles: %v", err)
	}
	if !res.CreatedBranch || res.Review == nil || !res.Review.Created || res.Review.Patchset != 1 {
		t.Fatalf("result = %+v (review %+v)", res, res.Review)
	}
	truth := core.Truth(t, f.repo.ID)
	if truth["refs/heads/fix-a"] != res.Commit {
		t.Fatalf("the truth's fix-a = %q, want the commit %s", truth["refs/heads/fix-a"], res.Commit)
	}
	pin, err := refs.PatchsetRef(res.Review.ReviewID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if truth[pin] != res.Commit {
		t.Errorf("the truth's %s = %q, want %s", pin, truth[pin], res.Commit)
	}
	if truth["refs/gitstack/branches/fix-a/manifest"] == "" {
		t.Error("the truth has no manifest for fix-a")
	}
	core.Whole(t, f.repo.ID)
	if f.hasObject(t, res.Commit) || f.git(t, "for-each-ref", "refs/heads/fix-a") != "" {
		t.Error("the commit reached the volume")
	}
	if q := f.quarantines(t); len(q) != 0 {
		t.Errorf("quarantines on the volume: %v", q)
	}
	if evs := f.cb.pushEvents(); len(evs) != 3 {
		t.Fatalf("events = %#v; want ServerCommits, ReviewsChanged then BranchesMoved", evs)
	}
	rec, _, err := storetest.LoadReview(ctx, core.CacheDir(f.repo.ID), res.Review.ReviewID)
	if err != nil || rec.Title != "fix: a" || len(rec.Patchsets) != 1 || rec.Patchsets[0].TipSHA != res.Commit {
		t.Fatalf("review = %+v, %v", rec, err)
	}

	second, err := f.st.CommitFiles(ctx, f.req("fix-a", res.Commit, write("a", "a3\n")))
	if err != nil {
		t.Fatalf("second CommitFiles: %v", err)
	}
	if second.Review == nil || second.Review.ReviewID != res.Review.ReviewID || second.Review.Patchset != 2 {
		t.Fatalf("second = %+v (review %+v)", second, second.Review)
	}
	if got := core.Truth(t, f.repo.ID)["refs/heads/fix-a"]; got != second.Commit {
		t.Fatalf("the truth's fix-a = %s, want the second commit %s", got, second.Commit)
	}
	core.Whole(t, f.repo.ID)
}

// A commit on a base the cache does not hold is refused as an unknown
// base, read from the cache under the write, and leaves nothing behind
// in the cache's object store but what was there.
func TestCommitFilesUnderTheStorageCoreReadsTheCache(t *testing.T) {
	f, core := coreCommitFixture(t)
	// A commit only the volume has: a write the truth never took.
	onlyVolume := f.makeChild(t, f.main)
	_, err := f.st.CommitFiles(context.Background(), f.req("fix-b", onlyVolume, write("a", "b\n")))
	wantStackErr(t, err, 404, "unknown_base")
	if got := core.Truth(t, f.repo.ID)["refs/heads/fix-b"]; got != "" {
		t.Fatalf("the truth has fix-b at %s", got)
	}
}

// DeleteRepo under the storage core marks the repo deleted in the truth,
// with no write and so no sync (the repo's packs are gone from the bucket
// here, so a sync would fail): a write in flight commits nothing after
// it, a new write is refused as a repo that is gone, the cache here is
// dropped, and a second delete, as a retry after a failure further on
// runs it, succeeds rather than finding the repo missing. The volume copy
// is left as it was.
func TestDeleteRepoUnderTheStorageCore(t *testing.T) {
	f, core := coreCommitFixture(t)
	ctx := context.Background()
	// A cache here, warmed by a write that ended.
	w, err := core.Manager.BeginWrite(ctx, f.repo.ID, repocache.WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(core.Bucket, "repos", f.repo.ID)); err != nil {
		t.Fatal(err)
	}
	srv := f.st.srv
	if err := srv.DeleteRepo(ctx, f.repo); err != nil {
		t.Fatalf("DeleteRepo: %v", err)
	}
	st, err := core.Refs.State(ctx, f.repo.ID)
	if err != nil || !st.Deleted {
		t.Fatalf("the truth's state = %+v, %v; want deleted", st, err)
	}
	if _, err := repolock.Acquire(ctx, repolock.Repo{ID: f.repo.ID, Bare: f.bare}); !errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("a write after the delete: %v, want ErrRepoGone", err)
	}
	if _, err := os.Stat(core.CacheDir(f.repo.ID)); !os.IsNotExist(err) {
		t.Errorf("the cache is still here: %v", err)
	}
	if err := srv.DeleteRepo(ctx, f.repo); err != nil {
		t.Fatalf("a second DeleteRepo: %v", err)
	}
	if _, err := os.Stat(f.bare); err != nil {
		t.Errorf("the volume copy was touched: %v", err)
	}
}

// A write in flight when the repo is deleted commits nothing more.
func TestDeleteRepoUnderTheStorageCoreFencesAWriteInFlight(t *testing.T) {
	f, core := coreCommitFixture(t)
	ctx := context.Background()
	w, err := core.Manager.BeginWrite(ctx, f.repo.ID, repocache.WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.End(ctx)
	if err := f.st.srv.removeRepo(ctx, f.repo, f.bare); err != nil {
		t.Fatalf("removeRepo: %v", err)
	}
	out, err := gitcmd.Command(w.Context(ctx), gitcmd.Options{GitDir: w.Dir()}, "update-ref", "refs/heads/late", f.main).CombinedOutput()
	if err == nil {
		t.Fatalf("a write in flight moved a ref of a deleted repo:\n%s", out)
	}
	// Refused by the commit's fencing check, before anything committed.
	if refusal := w.Refusal(); !errors.Is(refusal, refstore.ErrRepoDeleted) || !errors.Is(refusal, refstore.ErrNotCommitted) {
		t.Errorf("refusal = %v, want the repo deleted, nothing committed", refusal)
	}
}

// A repo the truth never stored has nothing to delete: DeleteRepo
// succeeds, so a delete the app retries after a failure further on
// finishes.
func TestDeleteRepoUnderTheStorageCoreNeverStored(t *testing.T) {
	f := newCommitFixtureFor(t, gitserver.RepoIDFor(ulid.Make().String(), "dev", "repo"))
	core := repocachetest.New(t, repocachetest.Options{})
	quietSizes(t)
	core.Use(t)
	if err := f.st.srv.DeleteRepo(context.Background(), f.repo); err != nil {
		t.Fatalf("DeleteRepo: %v", err)
	}
}

// A repo the purge already removed is gone: DeleteRepo succeeds and
// leaves the volume copy, as for any repo the core kept.
func TestDeleteRepoUnderTheStorageCorePurged(t *testing.T) {
	f, core := coreCommitFixture(t)
	ctx := context.Background()
	if err := core.Refs.MarkDeleted(ctx, f.repo.ID); err != nil {
		t.Fatal(err)
	}
	if err := core.Refs.Purge(ctx, f.repo.ID, -time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := f.st.srv.DeleteRepo(ctx, f.repo); err != nil {
		t.Fatalf("DeleteRepo of a purged repo: %v", err)
	}
	if _, err := os.Stat(f.bare); err != nil {
		t.Errorf("the volume copy was touched: %v", err)
	}
}

// quietSizes, called right after repocachetest.New and before the
// Core's Use, keeps every repo size report off the test's storage core.
// A report measures through whichever repolock backend is installed when
// it runs (ownerRepoBytesOf), so one that an earlier test left due or
// running, a land's report after it answered or a touch's timer, would
// open its repo's cache in this test's cache root once Use installs the
// core, racing TempDir's cleanup of that root. quietSizes waits those out
// now, before the swap, and again at cleanup for the reports this test's
// own writes scheduled: registered after New's cleanups, that runs before
// them. Pending touches are dropped rather than measured. The core's
// tests never run in parallel, so no other test's reports are in flight
// while either runs.
func quietSizes(t *testing.T) {
	t.Helper()
	settleSizes()
	t.Cleanup(settleSizes)
}

// settleSizes drops every armed touch timer and waits for the reports
// already measuring.
func settleSizes() {
	repoSizes.mu.Lock()
	states := make([]*repoSize, 0, len(repoSizes.m))
	for _, st := range repoSizes.m {
		states = append(states, st)
	}
	repoSizes.mu.Unlock()
	for _, st := range states {
		st.mu.Lock()
		st.dirty = false
		st.stopTimer()
		st.mu.Unlock()
	}
	rewriteWork.waitIdle()
	sizeWork.waitIdle()
}

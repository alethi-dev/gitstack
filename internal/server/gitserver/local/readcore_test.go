package local

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// The reads under the cloud storage core (docs/design/2026-10-17-cloud-
// storage.md, Reads, as built): every read runs in the repo's cache,
// synced to the truth, never on the volume, which the flip leaves stale.

// coreReadFixture is coreCommitFixture with the app the CommitFiles tests
// use, so a write under the core publishes its events once it ended.
func coreReadFixture(t *testing.T) (commitFixture, *repocachetest.Core) {
	t.Helper()
	f, core := coreCommitFixture(t)
	f.st.cb = freeOnPublish{commitCallbacks: f.cb, t: t, repo: f.repo}
	f.st.srv.opts.publisher = f.st.cb
	return f, core
}

// readFile reads path at commit through OpenBlob.
func readFile(t *testing.T, s *Server, repo gitserver.RepoID, commit, path string) string {
	t.Helper()
	_, rc, err := s.OpenBlob(context.Background(), gitserver.BlobRequest{Repo: repo, Commit: commit, Path: path})
	if err != nil {
		t.Fatalf("OpenBlob %s:%s: %v", commit, path, err)
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// resolveBranch is ResolveRev of branch, "" when there is none.
func resolveBranch(t *testing.T, s *Server, repo gitserver.RepoID, branch string) string {
	t.Helper()
	got, err := s.ResolveRev(context.Background(), repo, branch)
	if errors.Is(err, gitserver.ErrUnknownRev) {
		return ""
	}
	if err != nil {
		t.Fatalf("ResolveRev %s: %v", branch, err)
	}
	return got.SHA
}

// Reads come from the truth, not the volume: a branch moved on the volume
// alone is not seen, a write the core committed is, objects and all, and
// the default branch is the truth's.
func TestReadsUnderTheStorageCoreReadTheTruth(t *testing.T) {
	f, core := coreReadFixture(t)
	srv, ctx := f.st.srv, context.Background()
	onlyVolume := f.makeChild(t, f.main)
	f.git(t, "update-ref", "refs/heads/main", onlyVolume)
	if got := resolveBranch(t, srv, f.repo, "main"); got != f.main {
		t.Fatalf("main = %s, want the truth's %s, not the volume's %s", got, f.main, onlyVolume)
	}

	res, err := f.st.CommitFiles(ctx, f.req("fix-a", f.main, write("a", "a2\n")))
	if err != nil {
		t.Fatalf("CommitFiles: %v", err)
	}
	if f.hasObject(t, res.Commit) {
		t.Fatal("the write reached the volume")
	}
	if got := resolveBranch(t, srv, f.repo, "fix-a"); got != res.Commit {
		t.Fatalf("fix-a = %q, want %s", got, res.Commit)
	}
	if got := readFile(t, srv, f.repo, res.Commit, "a"); got != "a2\n" {
		t.Errorf("a = %q", got)
	}
	refs, err := srv.Refs(ctx, f.repo)
	if err != nil || refs.DefaultBranch != "main" {
		t.Fatalf("Refs = %+v, %v; want main as the default branch", refs, err)
	}
	log, err := srv.Log(ctx, gitserver.LogRequest{Repo: f.repo, From: "fix-a", Limit: 2})
	if err != nil || len(log) != 2 || log[0].SHA != res.Commit || log[1].SHA != f.main {
		t.Fatalf("Log = %+v, %v", log, err)
	}
	if facts, err := srv.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: f.repo, BaseBranch: "main"}}); err != nil || facts[0].Err != nil {
		t.Fatalf("RepoFacts = %+v, %v", facts, err)
	}
	if _, err := os.Stat(core.CacheDir(f.repo.ID)); err != nil {
		t.Errorf("the reads left no cache: %v", err)
	}
}

// A second server, with a cache of its own on the same truth, reads a
// write the first one made.
func TestReadsUnderTheStorageCoreOnASecondServer(t *testing.T) {
	f, core := coreReadFixture(t)
	srv, ctx := f.st.srv, context.Background()
	second := repocachetest.New(t, repocachetest.Options{Bucket: core.Bucket})
	quietSizes(t)
	// Warm the second server's cache before the write, so the read after
	// it has to catch up.
	second.Use(t)
	if got := resolveBranch(t, srv, f.repo, "main"); got != f.main {
		t.Fatalf("main on the second server = %s", got)
	}
	core.Use(t)
	res, err := f.st.CommitFiles(ctx, f.req("fix-b", f.main, write("b.txt", "b\n")))
	if err != nil {
		t.Fatalf("CommitFiles on the first server: %v", err)
	}
	second.Use(t)
	if got := resolveBranch(t, srv, f.repo, "fix-b"); got != res.Commit {
		t.Fatalf("fix-b on the second server = %q, want %s", got, res.Commit)
	}
	if got := readFile(t, srv, f.repo, res.Commit, "b.txt"); got != "b\n" {
		t.Errorf("b.txt on the second server = %q", got)
	}
	if _, err := os.Stat(second.CacheDir(f.repo.ID)); err != nil {
		t.Errorf("the second server read from no cache of its own: %v", err)
	}
}

// A read while a write holds the repo neither waits for it nor sees
// anything the truth has not taken: it sees the refs the write committed
// so far.
func TestReadsUnderTheStorageCoreDuringAWrite(t *testing.T) {
	f, _ := coreReadFixture(t)
	srv, ctx := f.st.srv, context.Background()
	w, err := repolock.Acquire(ctx, repolock.Repo{ID: f.repo.ID, Bare: f.bare})
	if err != nil {
		t.Fatal(err)
	}
	defer w.End(ctx)
	if out, err := gitcmd.Command(w.Context(ctx), gitcmd.Options{GitDir: w.Dir()}, "update-ref", "refs/heads/during", f.main).CombinedOutput(); err != nil {
		t.Fatalf("update-ref under the write: %v\n%s", err, out)
	}
	done := make(chan string, 1)
	go func() {
		got, err := srv.ResolveRev(ctx, f.repo, "during")
		if err != nil {
			t.Error(err)
		}
		done <- got.SHA
	}()
	select {
	case got := <-done:
		if got != f.main {
			t.Errorf("during = %q, want %s", got, f.main)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a read waited for the write")
	}
}

// A cache that lost its packs while the server ran still passes its syncs
// for current; a read that then fails on it recovers, syncs the cache in
// full and reads again.
func TestReadsUnderTheStorageCoreRecoverLostPacks(t *testing.T) {
	f, core := coreReadFixture(t)
	srv := f.st.srv
	if got := readFile(t, srv, f.repo, f.main, "a"); got != "a\n" {
		t.Fatalf("a = %q", got)
	}
	packs, _ := filepath.Glob(filepath.Join(core.CacheDir(f.repo.ID), "objects", "pack", "pack-*"))
	if len(packs) == 0 {
		t.Fatal("the cache has no packs")
	}
	for _, p := range packs {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if got := readFile(t, srv, f.repo, f.main, "a"); got != "a\n" {
		t.Fatalf("a after the loss = %q", got)
	}
	if !strings.Contains(core.Log.String(), "syncing it in full") {
		t.Errorf("no recovery logged:\n%s", core.Log.String())
	}
}

// A deleted repo reads as not found, through the reads and the transport,
// though its volume folder is still there.
func TestReadsUnderTheStorageCoreOfADeletedRepo(t *testing.T) {
	f, _ := coreReadFixture(t)
	srv, ctx := f.st.srv, context.Background()
	if got := resolveBranch(t, srv, f.repo, "main"); got != f.main {
		t.Fatalf("main = %s", got)
	}
	if err := srv.DeleteRepo(ctx, f.repo); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.ResolveRev(ctx, f.repo, "main"); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("ResolveRev of a deleted repo = %v, want ErrRepoNotFound", err)
	}
	if _, _, err := srv.OpenBlob(ctx, gitserver.BlobRequest{Repo: f.repo, Commit: f.main, Path: "a"}); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("OpenBlob of a deleted repo = %v, want ErrRepoNotFound", err)
	}
	facts, err := srv.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: f.repo}})
	if err != nil || !errors.Is(facts[0].Err, gitserver.ErrRepoNotFound) {
		t.Errorf("RepoFacts of a deleted repo = %+v, %v", facts, err)
	}
	tr := &Transport{repos: srv}
	if err := tr.RepoExists(ctx, f.repo); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("RepoExists of a deleted repo = %v, want ErrRepoNotFound", err)
	}
	if _, err := os.Stat(f.bare); err != nil {
		t.Errorf("the volume folder is gone: %v", err)
	}
}

// commentOn appends one comment to reviewID through AppendOps.
func commentOn(s *Server, repo gitserver.RepoID, reviewID, commentID string) error {
	op, _ := json.Marshal(map[string]any{"op": "comment_created", "op_id": "op-" + commentID, "comment_id": commentID,
		"body": "a comment", "created_at": "2026-10-27T11:00:00Z", "author": committerULID})
	_, err := s.AppendOps(context.Background(), gitserver.AppendOpsRequest{Repo: repo, ReviewID: reviewID,
		ActorULID: committerULID, Ops: []json.RawMessage{op}, At: time.Now(), Message: "comment"})
	return err
}

// The lock-free review data writes under the storage core: a comment is
// written to Postgres and read back.
func TestLockFreeReviewWritesUnderTheStorageCore(t *testing.T) {
	newReview := func(t *testing.T) (commitFixture, string) {
		f, _ := coreReadFixture(t)
		req := f.req("fix-c", f.main, write("c.txt", "c\n"))
		req.NewReview, req.Title = true, "fix: c"
		res, err := f.st.CommitFiles(context.Background(), req)
		if err != nil {
			t.Fatalf("CommitFiles: %v", err)
		}
		return f, res.Review.ReviewID
	}
	reviewdbtest.KeyByID(t)
	f, reviewID := newReview(t)
	if err := commentOn(f.st.srv, f.repo, reviewID, "c1"); err != nil {
		t.Fatalf("AppendOps: %v", err)
	}
	if c, err := f.st.srv.Comment(context.Background(), f.repo, reviewID, "c1"); err != nil || c.ID != "c1" {
		t.Fatalf("Comment = %+v, %v", c, err)
	}
}

// SetDescription's branch check reads the view: a branch only the truth
// has is found, a missing branch is ErrBranchNotFound, and a deleted repo
// is not found rather than a missing branch.
func TestSetDescriptionUnderTheStorageCore(t *testing.T) {
	reviewdbtest.KeyByID(t)
	f, _ := coreReadFixture(t)
	srv, ctx := f.st.srv, context.Background()
	if _, err := f.st.CommitFiles(ctx, f.req("fix-d", f.main, write("d.txt", "d\n"))); err != nil {
		t.Fatalf("CommitFiles: %v", err)
	}
	if err := srv.SetDescription(ctx, f.repo, "fix-d", "a description", committerULID); err != nil {
		t.Fatalf("SetDescription of a branch only the truth has: %v", err)
	}
	if err := srv.SetDescription(ctx, f.repo, "nope", "x", committerULID); !errors.Is(err, gitserver.ErrBranchNotFound) {
		t.Errorf("SetDescription of a missing branch = %v, want ErrBranchNotFound", err)
	}
	if err := srv.DeleteRepo(ctx, f.repo); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetDescription(ctx, f.repo, "fix-d", "x", committerULID); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("SetDescription on a deleted repo = %v, want ErrRepoNotFound", err)
	}
}

// RepoExists under the core is the truth's answer, a read of the repo's
// row: on a server with no cache of the repo it fills none, and a repo the
// truth never stored is not found.
func TestRepoExistsUnderTheStorageCoreAsksTheTruth(t *testing.T) {
	f, core := coreReadFixture(t)
	ctx := context.Background()
	second := repocachetest.New(t, repocachetest.Options{Bucket: core.Bucket})
	quietSizes(t)
	second.Use(t)
	tr := &Transport{repos: f.st.srv}
	if err := tr.RepoExists(ctx, f.repo); err != nil {
		t.Fatalf("RepoExists = %v", err)
	}
	if _, err := os.Stat(second.CacheDir(f.repo.ID)); !os.IsNotExist(err) {
		t.Errorf("RepoExists filled a cache (%v); it reads the repo's row only", err)
	}
	missing := gitserver.RepoIDFor("01JZZZZZZZZZZZZZZZZZZZZZZZ", "acme", "missing")
	if err := tr.RepoExists(ctx, missing); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("RepoExists of a repo the truth never stored = %v, want ErrRepoNotFound", err)
	}
}

// RecoverLandsAtStartup under the core reads the repos' review data for
// a pending land journal and nothing else: a repo with none takes no
// lease and fills no cache on a server that has none of it, and one the
// truth never stored is skipped, not reported.
func TestRecoverLandsAtStartupUnderTheStorageCore(t *testing.T) {
	f, core := coreReadFixture(t)
	second := repocachetest.New(t, repocachetest.Options{Bucket: core.Bucket})
	quietSizes(t)
	second.Use(t)
	missing := gitserver.RepoIDFor("01JZZZZZZZZZZZZZZZZZZZZZZY", "acme", "missing")
	ctx := context.Background()
	before, err := core.Refs.RepoRow(ctx, f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	RecoverLandsAtStartup(ctx, f.st.srv.root, []gitserver.RepoID{f.repo, missing})
	after, err := core.Refs.RepoRow(ctx, f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LeaseEpoch != before.LeaseEpoch {
		t.Errorf("startup recovery took the lease (epoch %d to %d) with no journal pending", before.LeaseEpoch, after.LeaseEpoch)
	}
	if _, err := os.Stat(second.CacheDir(f.repo.ID)); !os.IsNotExist(err) {
		t.Errorf("startup recovery filled a cache (%v) for a repo with no journal pending", err)
	}
}

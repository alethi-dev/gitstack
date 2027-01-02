package storagecore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/rewrite/rewritetest"
	"github.com/alethi-dev/gitstack/internal/server/repos/mirrorgit"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

const (
	leaked  = "hunter2-secret"
	blanked = "xxxxxxxxxxxxxx"
)

type noApp struct{}

func (noApp) CommitRewrite(context.Context, refstore.Tx, gitserver.AppliedRewrite) error { return nil }
func (noApp) UpdateRewritten(context.Context, gitserver.RewrittenRepo) error             { return nil }
func (noApp) MirrorRules(context.Context, gitserver.RepoID, []string) (string, map[string]string, error) {
	return "", nil, nil
}
func (noApp) PushMirror(context.Context, gitserver.RepoID, []gitserver.MirrorMove) error { return nil }

// rewriteLeak replaces the leaked text in every commit of repo, as its
// owner would.
func (h *harness) rewriteLeak(repo gitserver.RepoID) {
	h.t.Helper()
	ctx := context.Background()
	srv := local.New(h.volume, local.WithRewriter(noApp{}))
	now := h.truth(repo)
	var names []string
	for name := range now {
		names = append(names, name)
	}
	bundle, commits := rewritetest.Upload(h.t, h.cacheDir(repo), names, func(s string) string { return strings.ReplaceAll(s, leaked, blanked) })
	f, err := os.Open(bundle)
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	rw, err := srv.CheckRewrite(ctx, gitserver.CheckRewriteRequest{Repo: repo, Bundle: f,
		CommitMap: strings.NewReader(rewritetest.CommitMap(commits)), Lease: now, ActorULID: pusherULID})
	if err != nil {
		h.t.Fatal(err)
	}
	if rw, err = srv.ApplyRewrite(ctx, gitserver.ApplyRewriteRequest{Repo: repo, ID: rw.ID, ActorULID: pusherULID}); err != nil || rw.State != gitserver.RewriteDone {
		h.t.Fatalf("apply: %+v, %v", rw, err)
	}
}

// Once an owner has removed a secret from a repo's history, no clone reads
// it and no push brings it back: not an old clone's, not one with the file
// on the new history, and not whatever else writes a ref.
func TestRemovedHistoryStaysOut(t *testing.T) {
	reviewdbtest.KeyByID(t)
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("leaky")
	h.create(repo)
	url := h.serve(repo)
	stale := newClient(t)
	secret := commitFile(t, stale, "config", leaked+"\n")
	mustClient(t, stale, "push", "--quiet", url, "main")
	mustClient(t, stale, "push", "--quiet", url, "HEAD:refs/heads/plain")
	blob := mustClient(t, stale, "rev-parse", "HEAD:config")
	h.rewriteLeak(repo)

	fresh := filepath.Join(t.TempDir(), "fresh")
	mustClient(t, t.TempDir(), "clone", "--quiet", url, fresh)
	if got := mustClient(t, fresh, "show", "HEAD:config"); got != blanked {
		t.Fatalf("a new clone reads %q", got)
	}
	if out, err := client(fresh, "fetch", url, secret); err == nil {
		t.Errorf("the server still gives the old commit:\n%s", out)
	}

	refused := func(what string, want []string, dir string, args ...string) {
		t.Helper()
		before := h.truth(repo)
		out, err := client(dir, append([]string{"push", url}, args...)...)
		if err == nil {
			t.Fatalf("%s: the push went through:\n%s", what, out)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: the client was told:\n%s\nwant %q", what, out, w)
			}
		}
		if now := h.truth(repo); len(now) != len(before) {
			t.Errorf("%s: refs went from %v to %v", what, before, now)
		}
	}
	commitFile(t, stale, "more", "more\n")
	refused("an old clone", []string{"gs-history-rewritten", "acme/leaky", "next: gs sync"}, stale, "HEAD:refs/heads/topic")
	refused("a tag from an old clone", []string{"gs-history-rewritten"}, stale, secret+":refs/tags/v1")

	mustClient(t, fresh, "checkout", "--quiet", "-b", "again")
	commitFile(t, fresh, "copy", leaked+"\n")
	refused("the file again", []string{"gs-file-removed", `"copy"`, "an owner can allow it"}, fresh, "HEAD:refs/heads/again")

	// What gets past the pushes and fetches is stopped at the ref, and this
	// server's cache of the repo goes with it.
	w, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	wctx, dir := w.Context(ctx), w.Dir()
	git := func(stdin string, args ...string) string {
		t.Helper()
		cmd := gitcmd.Command(wctx, gitcmd.Options{GitDir: dir, Env: []string{"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com",
			"GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com"}}, args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := git(leaked+"\n", "hash-object", "-w", "--stdin"); got != blob {
		t.Fatalf("the blob is %s, want %s", got, blob)
	}
	c := git("", "commit-tree", "-m", "back", git("100644 blob "+blob+"\tconfig\n", "mktree"))
	if err := refs.UpdateRef(wctx, dir, "refs/heads/back", c, ""); err == nil {
		t.Error("a ref moved to a removed file")
	}
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the cache that holds the removed file stays: %v", err)
	}

	mustClient(t, fresh, "checkout", "--quiet", "-B", "again", "origin/main")
	tip := commitFile(t, fresh, "fine", "fine\n")
	mustClient(t, fresh, "push", "--quiet", url, "HEAD:refs/heads/again")
	if got := h.truth(repo)["refs/heads/again"]; got != tip {
		t.Errorf("a clean push left again at %q", got)
	}

	// An owner lets the file back in.
	srv := local.New(h.volume, local.WithRewriter(noApp{}))
	var no *gitserver.RewriteRefusal
	for _, id := range []string{blob[:12], secret} {
		if err := srv.AllowRemovedFiles(ctx, repo, []string{id}, pusherULID); !errors.As(err, &no) || no.Code != gitserver.RewriteFileNotRemoved {
			t.Errorf("allow %s: %v", id, err)
		}
	}
	commitFile(t, fresh, "copy", leaked+"\n")
	refused("the file, not allowed yet", []string{"/acme/leaky/settings/removed-file?file=" + blob}, fresh, "HEAD:refs/heads/again")
	if err := srv.AllowRemovedFiles(ctx, repo, []string{blob}, pusherULID); err != nil {
		t.Fatal(err)
	}
	files, err := srv.RemovedFiles(ctx, repo, []string{blob, secret})
	if err != nil || len(files) != 1 || files[0].Path != "config" || files[0].AllowedBy != pusherULID {
		t.Errorf("the file once allowed: %+v, %v", files, err)
	} else if rw, err := srv.GetRewrite(ctx, repo, files[0].RewriteID); err != nil || !slices.Equal(rw.Allowed, files) {
		t.Errorf("its rewrite lists %+v, %v", rw.Allowed, err)
	}
	mustClient(t, fresh, "push", "--quiet", url, "HEAD:refs/heads/again")
	h.whole(repo)
}

// GitHub keeps what a rewrite removed until it is pushed there. No fetch
// brings it into the repo, whichever way it asks, and other work on GitHub
// still comes in.
func TestFetchesFromGitHubLeaveRemovedHistoryOut(t *testing.T) {
	reviewdbtest.KeyByID(t)
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("mirrored")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	first := mustClient(t, work, "rev-parse", "HEAD")
	secret := commitFile(t, work, "config", leaked+"\n")
	mustClient(t, work, "push", "--quiet", url, "main")
	github := filepath.Join(t.TempDir(), "github.git")
	mustClient(t, work, "clone", "--quiet", "--bare", work, github)
	mustClient(t, work, "tag", "old", secret)
	mustClient(t, work, "checkout", "--quiet", "-b", "feature", first)
	feature := commitFile(t, work, "feature", "feature\n")
	mustClient(t, work, "push", "--quiet", github, "old", "feature", "feature:refs/pull/7/head", "main:refs/pull/8/head")
	h.rewriteLeak(repo)

	w, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	wctx, dir := w.Context(ctx), w.Dir()
	has := func(sha string) bool {
		return gitcmd.Command(ctx, gitcmd.Options{GitDir: dir}, "cat-file", "-e", sha).Run() == nil
	}
	refused := func(what string, err error) {
		t.Helper()
		var removed *store.RemovedError
		if !errors.As(err, &removed) || len(removed.Commits) != 1 || removed.Commits[0] != secret {
			t.Errorf("%s: %v, want the removed commit refused", what, err)
		}
		if has(secret) {
			t.Fatalf("%s: the removed commit is in the repo", what)
		}
	}
	_, err = mirrorgit.PullFromGitHub(wctx, dir, github, mirrorgit.PullOptions{})
	refused("a pull of every branch", err)
	_, err = mirrorgit.PullFromGitHub(wctx, dir, github, mirrorgit.PullOptions{Branches: []string{"main"}})
	refused("a pull of main", err)
	_, err = mirrorgit.PullTags(wctx, dir, github, mirrorgit.TagPullOptions{})
	refused("a pull of the tags", err)
	refused("a fetch by id", mirrorgit.FetchCommit(wctx, dir, github, secret))
	_, err = mirrorgit.FetchBranch(wctx, dir, github, "main")
	refused("a land's fetch", err)
	refused("a pull request's fetch", mirrorgit.Fetch(wctx, dir, github, "+refs/pull/8/head:refs/heads/gitstack/pr/8"))

	if got, err := mirrorgit.FetchBranch(wctx, dir, github, "feature"); err != nil || got != feature || !has(feature) {
		t.Errorf("a branch without the secret: %q, %v", got, err)
	}
	rep, err := mirrorgit.PullFromGitHub(wctx, dir, github, mirrorgit.PullOptions{Branches: []string{"feature"}})
	if err != nil || len(rep.Actions) != 1 || rep.Actions[0].Action != mirrorgit.PullCreated {
		t.Errorf("a pull of that branch: %+v, %v", rep, err)
	}
	if err := mirrorgit.Fetch(wctx, dir, github, "+refs/pull/7/head:refs/heads/pr7"); err != nil {
		t.Errorf("a pull request without it: %v", err)
	}
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	if now := h.truth(repo); now["refs/heads/feature"] != feature || now["refs/heads/pr7"] != feature {
		t.Errorf("the refs: %v", now)
	}
	h.whole(repo)
}

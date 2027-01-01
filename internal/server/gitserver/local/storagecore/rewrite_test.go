package storagecore_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/rewrite/rewritetest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

const (
	leaked  = "hunter2-secret"
	blanked = "xxxxxxxxxxxxxx"
)

type noApp struct{}

func (noApp) CommitRewrite(context.Context, refstore.Tx, gitserver.AppliedRewrite) error { return nil }
func (noApp) UpdateRewritten(context.Context, gitserver.RewrittenRepo) error             { return nil }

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
	h.whole(repo)
}

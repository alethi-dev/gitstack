package storagecore_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// The commit step's stub (one curl call) under real git: a push of a ref
// whose name holds quotes reaches the truth under that name, since the
// ref lines go as the raw body; and a ref written from a linked worktree
// of the cache, whose $GIT_DIR is the worktree's admin dir, is taken for
// the leased repo's, since the server reads that dir's commondir.
func TestTheHookStubUnderGit(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("stubbed")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	tip := mustClient(t, work, "rev-parse", "HEAD")

	quoted := `refs/heads/it's-"quoted"`
	mustClient(t, work, "push", "--quiet", url, "HEAD:main")
	mustClient(t, work, "push", "--quiet", url, "HEAD:"+quoted)
	if got := h.truth(repo)[quoted]; got != tip {
		t.Fatalf("the truth's %s = %q, want %s", quoted, got, tip)
	}

	w, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	wctx := w.Context(ctx)
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := gitcmd.Command(wctx, gitcmd.Options{GitDir: w.Dir()}, "worktree", "add", "--detach", wt, tip).CombinedOutput(); err != nil {
		t.Fatalf("worktree add: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(w.Dir(), "worktrees", "wt", "commondir")); err != nil {
		t.Fatalf("the worktree has no commondir: %v", err)
	}
	if out, err := gitcmd.Command(wctx, gitcmd.Options{Dir: wt}, "update-ref", "refs/heads/from-worktree", tip).CombinedOutput(); err != nil {
		t.Fatalf("update-ref in the worktree: %v\n%s", err, strings.TrimSpace(string(out)))
	}
	_ = gitcmd.Command(context.Background(), gitcmd.Options{GitDir: w.Dir()}, "worktree", "remove", "--force", wt).Run()
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.truth(repo)["refs/heads/from-worktree"]; got != tip {
		t.Fatalf("the truth's refs/heads/from-worktree = %q, want %s", got, tip)
	}
	h.whole(repo)
}

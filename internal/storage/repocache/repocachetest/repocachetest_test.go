package repocachetest_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/oklog/ulid/v2"
)

func TestMain(m *testing.M) {
	pgtest.Main(m)
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir=" + dir}, args...)...)
	cmd.Env = append(gitcmd.BaseEnv(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@gitstack.invalid",
		"GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@gitstack.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A stored volume repo is written through repolock under the core: the
// write runs in the cache, not the volume, and its ref change reaches the
// truth through the commit step.
func TestCoreRunsRepolockOnTheLease(t *testing.T) {
	core := repocachetest.New(t, repocachetest.Options{})
	id := ulid.Make().String()
	bare := filepath.Join(t.TempDir(), id+".git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	tree := git(t, bare, "mktree")
	c0 := git(t, bare, "commit-tree", tree, "-m", "base")
	git(t, bare, "update-ref", "refs/heads/main", c0)
	core.Store(t, id, bare)
	core.Use(t)

	ctx := context.Background()
	w, err := repolock.Acquire(ctx, repolock.Repo{ID: id, Bare: bare})
	if err != nil {
		t.Fatal(err)
	}
	if w.Dir() == bare {
		t.Fatal("the write runs on the volume")
	}
	c1 := git(t, w.Dir(), "commit-tree", tree, "-p", c0, "-m", "next")
	if out, err := gitcmd.Command(w.Context(ctx), gitcmd.Options{GitDir: w.Dir()}, "update-ref", "refs/heads/main", c1, c0).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	if got := core.Truth(t, id)["refs/heads/main"]; got != c1 {
		t.Fatalf("main in the truth = %s, want %s", got, c1)
	}
	if got := git(t, bare, "rev-parse", "refs/heads/main"); got != c0 {
		t.Fatalf("the volume's main moved to %s", got)
	}
	core.Whole(t, id)
}

// MovedRefs, pre-receive's compare-and-swap, against the truth's rows: a
// create of a ref the truth has, an update of a ref the truth deleted
// (its tombstone), and an update from a value the truth moved past are
// moved; a create over a tombstone and an update from the truth's value
// are not. The cache is left as the write synced it.
func TestMovedRefsAgainstTheTruth(t *testing.T) {
	core := repocachetest.New(t, repocachetest.Options{})
	id := ulid.Make().String()
	bare := filepath.Join(t.TempDir(), id+".git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	tree := git(t, bare, "mktree")
	c0 := git(t, bare, "commit-tree", tree, "-m", "base")
	c1 := git(t, bare, "commit-tree", tree, "-p", c0, "-m", "next")
	git(t, bare, "update-ref", "refs/heads/main", c1)
	git(t, bare, "update-ref", "refs/heads/gone", c0)
	core.Store(t, id, bare)
	core.Use(t)

	ctx := context.Background()
	w, err := core.Manager.BeginWrite(ctx, id, repocache.WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.End(ctx)
	if out, err := gitcmd.Command(w.Context(ctx), gitcmd.Options{GitDir: w.Dir()}, "update-ref", "-d", "refs/heads/gone", c0).CombinedOutput(); err != nil {
		t.Fatalf("delete gone: %v\n%s", err, out)
	}
	if _, ok := core.Truth(t, id)["refs/heads/gone"]; ok {
		t.Fatal("gone is still live in the truth")
	}
	moved, err := w.MovedRefs(ctx, map[string]string{
		"refs/heads/main":  "", // a create of a ref the truth has
		"refs/heads/gone":  c0, // an update of a deleted ref
		"refs/heads/other": "", // a create of a ref the truth never had
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 2 || moved["refs/heads/main"] != c1 || moved["refs/heads/gone"] != "" {
		t.Fatalf("moved = %v; want main at %s and gone absent", moved, c1)
	}
	if _, ok := moved["refs/heads/gone"]; !ok {
		t.Fatal("an update of a deleted ref passed")
	}
	moved, err = w.MovedRefs(ctx, map[string]string{"refs/heads/gone": "", "refs/heads/main": c1})
	if err != nil || len(moved) != 0 {
		t.Fatalf("a create over a tombstone and an update from the truth's value: moved %v, %v; want none", moved, err)
	}
	moved, err = w.MovedRefs(ctx, map[string]string{"refs/heads/main": c0})
	if err != nil || moved["refs/heads/main"] != c1 {
		t.Fatalf("an update from a value the truth moved past: moved %v, %v", moved, err)
	}
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	if res, err := core.Manager.Sync(ctx, id); err != nil || res.Full {
		t.Fatalf("the next sync = %+v, %v; want an incremental one (the cache was not marked stale)", res, err)
	}
	core.Whole(t, id)
}

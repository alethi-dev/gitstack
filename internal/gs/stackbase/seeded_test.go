package stackbase

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// seededClone is a clone on branch feature of a bare remote whose main is
// absent (seeded false) or holds only an empty commit (seeded true), with
// one commit on feature that does not build on main.
func seededClone(t *testing.T, seeded bool) string {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "alice")
	t.Setenv("GIT_AUTHOR_EMAIL", "alice@gitstack.test")
	t.Setenv("GIT_COMMITTER_NAME", "alice")
	t.Setenv("GIT_COMMITTER_EMAIL", "alice@gitstack.test")
	remote := filepath.Join(t.TempDir(), "r.git")
	run(t, "", "init", "-q", "--bare", "--initial-branch=main", remote)
	wd := newRepo(t)
	run(t, wd, "remote", "add", "origin", remote)
	if seeded {
		tree := run(t, wd, "mktree")
		seed := run(t, wd, "commit-tree", "-m", "initial commit", tree)
		run(t, wd, "push", "-q", "origin", seed+":refs/heads/main")
		run(t, wd, "fetch", "-q", "origin")
	}
	run(t, wd, "switch", "-q", "--orphan", "feature")
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, wd, "add", "a.txt")
	run(t, wd, "commit", "-q", "-m", "a")
	return wd
}

func TestCheckSeededEmptyDefaultBranch(t *testing.T) {
	wd := seededClone(t, false)
	err := CheckSeeded(context.Background(), wd, "origin")
	if err == nil {
		t.Fatal("CheckSeeded = nil, want the empty-main error")
	}
	want := "main has no commits yet, so there is nothing to stack reviews on\n  next: gs repo seed"
	if !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("err = %q, want prefix %q", err.Error(), want)
	}
}

func TestCheckSeededBranchOffSeed(t *testing.T) {
	wd := seededClone(t, true)
	err := CheckSeeded(context.Background(), wd, "origin")
	want := "feature does not start from main's first commit\n  next: gs repo seed   (moves feature onto main)"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestCheckSeededUnbornBranchOffSeed(t *testing.T) {
	wd := seededClone(t, true)
	run(t, wd, "switch", "-q", "--orphan", "other")
	err := CheckSeeded(context.Background(), wd, "origin")
	want := "other has no commits yet\n  next: gs repo seed   (starts other from main's first commit)"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestCheckSeededBuiltOnSeed(t *testing.T) {
	wd := seededClone(t, true)
	run(t, wd, "rebase", "-q", "--onto", "origin/main", "--root")
	if err := CheckSeeded(context.Background(), wd, "origin"); err != nil {
		t.Fatalf("CheckSeeded = %v, want nil", err)
	}
}

func TestCheckSeededNoRemote(t *testing.T) {
	wd := newRepo(t)
	if err := CheckSeeded(context.Background(), wd, "origin"); err != nil {
		t.Fatalf("CheckSeeded = %v, want nil when the remote cannot answer", err)
	}
}

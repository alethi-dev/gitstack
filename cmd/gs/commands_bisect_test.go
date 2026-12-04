package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
)

func TestStartsBisect(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"start"}, true},
		{[]string{"bad", "HEAD"}, true},
		{[]string{"run", "make", "test"}, true},
		{[]string{"log"}, false},
		{[]string{"reset"}, false},
		{[]string{"help"}, false},
	} {
		if got := startsBisect(tc.args); got != tc.want {
			t.Errorf("startsBisect(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func bisectRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "c0"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

// A bisect starts from a clean tree with no gs operation paused, and once
// it runs, navigation refuses with the bisect's way out.
func TestBisectGates(t *testing.T) {
	ctx := context.Background()
	dir := bisectRepo(t)
	if err := bisectStartable(ctx, dir); err != nil {
		t.Fatalf("clean tree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := bisectStartable(ctx, dir); err != nil {
		t.Fatalf("untracked files must not block a bisect: %v", err)
	}
	if out, err := exec.Command("git", "-C", dir, "add", "untracked.txt").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if err := bisectStartable(ctx, dir); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("staged change: err = %v; want an uncommitted-changes refusal", err)
	}
	if out, err := exec.Command("git", "-C", dir, "rm", "-q", "--cached", "untracked.txt").CombinedOutput(); err != nil {
		t.Fatalf("git rm: %v\n%s", err, out)
	}

	if err := gsstate.Write(dir, &gsstate.State{Kind: gsstate.KindRebaseInProgress, Operation: gsstate.OpRevert, Revert: &gsstate.RevertSnapshot{}}); err != nil {
		t.Fatal(err)
	}
	gd, _ := gsstate.ResolveGitDir(dir)
	if err := os.WriteFile(filepath.Join(gd, "REVERT_HEAD"), []byte("abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := bisectStartable(ctx, dir); err == nil || !strings.Contains(err.Error(), "gs revert --continue") {
		t.Fatalf("paused revert: err = %v; want its continue hint", err)
	}
	_ = os.Remove(filepath.Join(gd, "REVERT_HEAD"))
	_ = gsstate.Delete(dir)

	if err := repostate.BisectRefusal(dir); err != nil {
		t.Fatalf("no bisect: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gd, "BISECT_START"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	err := newCommand().Run(ctx, []string{"gs", "top"})
	if err == nil || !strings.Contains(err.Error(), "gs bisect reset") {
		t.Fatalf("gs top while bisecting: err = %v; want the bisect reset hint", err)
	}
}

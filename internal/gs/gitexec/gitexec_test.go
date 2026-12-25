package gitexec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
)

// newClone returns a clone with one commit on main and a post-checkout hook
// that leaves a file named hook-ran.
func newClone(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "-b", "main", wd).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	gitDir := filepath.Join(wd, ".git")
	gittest.WriteCommits(t, gitDir, gittest.Commit{Ref: "refs/heads/main", Message: "first"})
	hooks := filepath.Join(gitDir, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\ntouch hook-ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return wd
}

func TestOutput(t *testing.T) {
	wd := newClone(t)
	if got, err := Output(t.Context(), wd, "log", "-1", "--format=%s"); err != nil || got != "first" {
		t.Fatalf("Output = %q, %v; want first", got, err)
	}
	_, err := Output(t.Context(), wd, "rev-parse", "--verify", "nope")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || err.Error() != "exit status 128" || len(exit.Stderr) == 0 {
		t.Fatalf("err = %v; want a bare exit status that carries stderr", err)
	}
}

func TestRunNoHooks(t *testing.T) {
	wd := newClone(t)
	if err := RunNoHooks(t.Context(), wd, "checkout", "-q", "-b", "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wd, "hook-ran")); !os.IsNotExist(err) {
		t.Fatalf("post-checkout hook ran (stat: %v)", err)
	}
	err := RunNoHooks(t.Context(), wd, "checkout", "nope")
	if err == nil || !strings.HasPrefix(err.Error(), "git checkout: exit status 1\nerror: pathspec 'nope'") {
		t.Fatalf("err = %v; want the command, the status and git's output", err)
	}
}

func TestRefExists(t *testing.T) {
	wd := newClone(t)
	if !RefExists(t.Context(), wd, "refs/heads/main") {
		t.Error("refs/heads/main should exist")
	}
	if RefExists(t.Context(), wd, "refs/heads/nope") {
		t.Error("refs/heads/nope should not exist")
	}
}

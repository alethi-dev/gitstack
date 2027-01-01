package gitexec

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

func TestCommitID(t *testing.T) {
	wd := newClone(t)
	want := gittest.Git(t, wd, "rev-parse", "HEAD")
	for _, rev := range []string{"HEAD", "main", "refs/heads/main", want} {
		if got, err := CommitID(t.Context(), wd, rev); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %s", rev, got, err, want)
		}
	}
	for _, rev := range []string{"none", "--all", ""} {
		if got, err := CommitID(t.Context(), wd, rev); err == nil {
			t.Errorf("%q = %q, want an error", rev, got)
		}
	}
}

// Tests run on a git that takes what an older one refuses, so this reads the
// source instead (CommitID).
func TestNoEndOfOptionsForResetAndCheckout(t *testing.T) {
	refused := regexp.MustCompile(`"(reset|checkout|switch)",.*"--end-of-options"`)
	for _, root := range []string{"..", "../../../cmd/gs"} {
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if line := refused.Find(body); line != nil {
				t.Errorf("%s: an older git, such as 2.39, refuses %s; pass it a CommitID", path, line)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

package gittest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Git runs git in dir, a worktree or a bare repository, and returns its
// stdout without surrounding whitespace. An empty dir runs it in the test's
// own folder. A git that fails ends the test with everything it printed.
func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v\n%s%s", strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

// WriteFile writes body to path under dir, making the folders it needs.
func WriteFile(t testing.TB, dir, path, body string) {
	t.Helper()
	full := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// CommitFile writes body to path in the worktree wd, commits that file on
// the current branch and returns the new commit's id.
func CommitFile(t testing.TB, wd, path, body, msg string) string {
	t.Helper()
	WriteFile(t, wd, path, body)
	Git(t, wd, "add", path)
	Git(t, wd, "commit", "-q", "-m", msg)
	return Git(t, wd, "rev-parse", "HEAD")
}

// UnresolvableRoot returns a folder inside a repository whose root git cannot
// report: for the rest of t, the only git on PATH answers `git status` with
// an untracked .gitstack/ file and fails every other command. PATH is
// process-wide, so t must not be parallel (t.Setenv enforces that).
func UnresolvableRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	wd := filepath.Join(root, "nested")
	if err := os.Mkdir(wd, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in\n  *\" status \"*) echo '?? .gitstack/test'; exit 0;;\nesac\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return wd
}

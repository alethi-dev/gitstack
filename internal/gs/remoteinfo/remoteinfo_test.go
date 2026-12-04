package remoteinfo

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunShowsRemoteBranchAndUpstream(t *testing.T) {
	wd := setupRemoteWorktree(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	writeFile(t, wd, "feature.txt", "feature\n")
	runGit(t, wd, "add", "feature.txt")
	runGit(t, wd, "commit", "-q", "-m", "feature change")
	runGit(t, wd, "push", "-q", "-u", "origin", "feature")

	var out bytes.Buffer
	if err := Run(context.Background(), Options{Workdir: wd, Out: &out}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"remote:       origin",
		"repo:         alice/site",
		"branch:       feature",
		"upstream:     origin/feature",
		"remote branch: origin/feature",
		"(matches local HEAD)",
		"remote HEAD:  origin/main",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("remote output missing %q:\n%s", want, got)
		}
	}
}

func TestRunShowsMissingRemoteBranch(t *testing.T) {
	wd := setupRemoteWorktree(t)
	runGit(t, wd, "checkout", "-q", "-b", "local-only")

	var out bytes.Buffer
	if err := Run(context.Background(), Options{Workdir: wd, Out: &out}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "remote branch: missing on origin") {
		t.Fatalf("remote output missing branch warning:\n%s", got)
	}
	if !strings.Contains(got, "next: gs push") {
		t.Fatalf("remote output missing push hint:\n%s", got)
	}
}

func setupRemoteWorktree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bare := filepath.Join(root, "repos", "alice", "site.git")
	wd := filepath.Join(root, "work")
	mustRun(t, "", "git", "init", "--bare", "-q", "-b", "main", bare)
	mustRun(t, "", "git", "init", "-q", "-b", "main", wd)
	runGit(t, wd, "config", "user.email", "alice@gitstack.test")
	runGit(t, wd, "config", "user.name", "alice")
	writeFile(t, wd, "README.md", "hello\n")
	runGit(t, wd, "add", "README.md")
	runGit(t, wd, "commit", "-q", "-m", "initial")
	runGit(t, wd, "remote", "add", "origin", bare)
	runGit(t, wd, "push", "-q", "-u", "origin", "main")
	return wd
}

func runGit(t *testing.T, wd string, args ...string) {
	t.Helper()
	mustRun(t, wd, "git", args...)
}

func mustRun(t *testing.T, wd, bin string, args ...string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	if wd != "" {
		cmd.Dir = wd
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", bin, strings.Join(args, " "), err, out)
	}
}

func writeFile(t *testing.T, wd, name, body string) {
	t.Helper()
	path := filepath.Join(wd, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

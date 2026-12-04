package socket

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// unrelatedBranches names the branches a push moves to history that
// shares nothing with the base branch (or, for the base, its old tip).
func TestUnrelatedBranches(t *testing.T) {
	dir := t.TempDir()
	bare := filepath.Join(dir, "repo.git")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		// CI has no git identity configured; commit-tree needs one.
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	tree := run("mktree")
	base := run("commit-tree", tree, "-m", "base")
	run("update-ref", "refs/heads/main", base)
	child := run("commit-tree", tree, "-p", base, "-m", "child")
	orphan := run("commit-tree", tree, "-m", "another root")

	req := Request{RepoPath: bare, Updates: []Update{
		{Ref: "refs/heads/related", Old: zeroSHA, New: child},
		{Ref: "refs/heads/unrelated", Old: zeroSHA, New: orphan},
		{Ref: "refs/heads/main", Old: base, New: orphan},
		{Ref: "refs/heads/gone", Old: child, New: zeroSHA},
		{Ref: "refs/tags/v1", Old: zeroSHA, New: orphan},
	}}
	got := unrelatedBranches(context.Background(), req, "main")
	if strings.Join(got, ",") != "unrelated,main" {
		t.Fatalf("unrelatedBranches = %v; want unrelated, main", got)
	}
}

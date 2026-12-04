package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// buildEmptyBaseRepo creates a bare repo with a `main` branch and a feature
// tip forked from it. It models a bottom-of-stack review whose patchset stores
// BaseSHA="" (the socket.baseSHAFor sentinel): the effective base is
// merge-base(featureTip, main). Returns the bare path and the feature tip SHA.
func buildEmptyBaseRepo(t *testing.T) (bare, featureTip string) {
	t.Helper()
	dir := t.TempDir()
	bare = filepath.Join(dir, "repo.git")
	work := filepath.Join(dir, "work")

	mustGit := func(wd string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = wd
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	capGit := func(wd string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = wd
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return string(out[:len(out)-1]) // strip trailing newline
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustGit("", "init", "--bare", bare)
	mustGit("", "init", work)
	for _, kv := range [][2]string{{"user.email", "fx@example"}, {"user.name", "Fixture"}, {"commit.gpgsign", "false"}} {
		mustGit(work, "config", kv[0], kv[1])
	}

	// Base commit → becomes `main`.
	write("existing.go", "package m\n\nfunc A() {}\n")
	mustGit(work, "add", ".")
	mustGit(work, "commit", "-m", "base")
	mustGit(work, "push", bare, "HEAD:refs/heads/main")

	// Feature commit on top of main: one added file, one modified.
	write("added.go", "package m\n\nfunc B() int { return 2 }\n")
	write("existing.go", "package m\n\nfunc A() int { return 1 }\n")
	mustGit(work, "add", "-A")
	mustGit(work, "commit", "-m", "feature")
	featureTip = capGit(work, "rev-parse", "HEAD")
	mustGit(work, "push", bare, "HEAD:refs/heads/feat")
	return bare, featureTip
}

// TestComputeFileDiff_EmptyBaseResolvesMergeBase verifies a bottom-of-stack
// patchset (BaseSHA="") resolves its effective base to merge-base(tip, base
// branch) rather than running `git diff "" <tip>` (which fatals with exit 128).
func TestComputeFileDiff_EmptyBaseResolvesMergeBase(t *testing.T) {
	t.Parallel()
	bare, tip := buildEmptyBaseRepo(t)

	fd, err := ComputeFileDiff(context.Background(), testLocal(t, bare), testRepo(t, bare), "", tip, "", "main", "added.go")
	if err != nil {
		t.Fatalf("ComputeFileDiff with empty base: %v", err)
	}
	if fd.Status != "added" {
		t.Fatalf("added.go status = %q, want added", fd.Status)
	}
}

// TestComputeFileList_EmptyBaseResolvesMergeBase verifies the file-list path
// resolves the empty-base sentinel the same way.
func TestComputeFileList_EmptyBaseResolvesMergeBase(t *testing.T) {
	t.Parallel()
	bare, tip := buildEmptyBaseRepo(t)

	rows, err := computeFileList(context.Background(), testLocal(t, bare), testRepo(t, bare), "", tip, "main", map[string]int{})
	if err != nil {
		t.Fatalf("computeFileList with empty base: %v", err)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.Path] = r.Status
	}
	if got["added.go"] != "A" {
		t.Fatalf("added.go status = %q, want A; rows=%+v", got["added.go"], rows)
	}
	if got["existing.go"] != "M" {
		t.Fatalf("existing.go status = %q, want M; rows=%+v", got["existing.go"], rows)
	}
}

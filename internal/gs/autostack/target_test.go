package autostack

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initRepoWithFile makes a repo with one committed file and returns (dir, headSHA).
func initRepoWithFile(t *testing.T, name, content string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	writeFileT(t, dir, name, content)
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "init")
	return dir, strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
}

func TestTargetApplyPatchAdvancesT(t *testing.T) {
	ctx := context.Background()
	dir, head := initRepoWithFile(t, "a.txt", "one\n")
	tg, cleanup, err := newTarget(ctx, dir, head)
	if err != nil {
		t.Fatalf("newTarget: %v", err)
	}
	defer cleanup()

	patch := "--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-one\n+two\n"
	if err := tg.applyPatch(ctx, patch); err != nil {
		t.Fatalf("applyPatch: %v", err)
	}
	dirty, err := tg.dirty(ctx)
	if err != nil || !dirty {
		t.Fatalf("expected dirty after apply (err=%v dirty=%v)", err, dirty)
	}
	newT, err := tg.commit(ctx, "fix")
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	if newT == head {
		t.Fatalf("T did not advance")
	}
	// The new target tree must contain the fixed content.
	got := strings.TrimSpace(mustGit(t, dir, "show", newT+":a.txt"))
	if got != "two" {
		t.Fatalf("target content = %q, want two", got)
	}
}

func TestTargetApplyBadPatchErrors(t *testing.T) {
	ctx := context.Background()
	dir, head := initRepoWithFile(t, "a.txt", "one\n")
	tg, cleanup, _ := newTarget(ctx, dir, head)
	defer cleanup()
	if err := tg.applyPatch(ctx, "not a patch at all"); err == nil {
		t.Fatalf("expected error applying garbage patch")
	}
}

func TestTargetRunFormatThenCommit(t *testing.T) {
	ctx := context.Background()
	dir, head := initRepoWithFile(t, "a.txt", "lower\n")
	tg, cleanup, _ := newTarget(ctx, dir, head)
	defer cleanup()
	// A "formatter" that uppercases a.txt in the worktree.
	script := filepath.Join(t.TempDir(), "fmt.sh")
	if err := writeExec(script, "#!/bin/sh\nprintf UPPER > a.txt\n"); err != nil {
		t.Fatal(err)
	}
	if err := tg.runFormat(ctx, []string{"sh", script}); err != nil {
		t.Fatalf("runFormat: %v", err)
	}
	dirty, _ := tg.dirty(ctx)
	if !dirty {
		t.Fatalf("expected dirty after format")
	}
	newT, _ := tg.commit(ctx, "format")
	if got := strings.TrimSpace(mustGit(t, dir, "show", newT+":a.txt")); got != "UPPER" {
		t.Fatalf("formatted content = %q", got)
	}
}

// mustGit runs git -C dir args... and returns the trimmed output, fataling on error.
func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeExec(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o755)
}

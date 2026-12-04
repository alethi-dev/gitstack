//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestReturnAfterCheckoutReattaches verifies `gs top` flips HEAD from the
// detached review tip back to the branch it left.
func TestReturnAfterCheckoutReattaches(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	mustGS(t, clone, "checkout", "R1")
	if got := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "--abbrev-ref", "HEAD")); got != "HEAD" {
		t.Fatalf("expected detached HEAD after checkout R1; got branch %q", got)
	}

	if out, err := runGS(clone, "top"); err != nil {
		t.Fatalf("return: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "--abbrev-ref", "HEAD")); got != "feat" {
		t.Errorf("expected to be on 'feat' after return; got %q", got)
	}
}

// TestReturnWithoutPriorCheckoutErrors verifies that running `gs top` when
// no last-branch is recorded prints a friendly hint instead of a raw error.
func TestReturnWithoutPriorCheckoutErrors(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out, err := runGS(clone, "top")
	if err == nil {
		t.Fatalf("expected error; got success\n%s", out)
	}
	if !strings.Contains(out, "no recorded branch") {
		t.Errorf("expected 'no recorded branch' hint; got:\n%s", out)
	}
}

// TestReturnRefusesDirtyWorktree verifies that `gs top` aborts when the
// detached worktree has uncommitted changes to tracked files, preserving the
// edits instead of silently nuking them.
func TestReturnRefusesDirtyWorktree(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	mustGS(t, clone, "checkout", "R1")
	// Mutate r1.txt (a tracked file at this revision) without staging.
	writeFile(t, clone, "r1.txt", "dirty\n")

	out, err := runGS(clone, "top")
	if err == nil {
		t.Fatalf("expected return to refuse dirty worktree; got success\n%s", out)
	}
	if !strings.Contains(out, "--discard") {
		t.Errorf("expected hint about --discard; got:\n%s", out)
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "--abbrev-ref", "HEAD")); got == "feat" {
		t.Errorf("return should not have re-attached; on branch %q", got)
	}
}

// TestReturnDiscardWipesDirty verifies `gs top --discard` resets tracked
// changes and re-attaches HEAD to the recorded branch.
func TestReturnDiscardWipesDirty(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "r1.txt", "dirty\n")

	if out, err := runGS(clone, "top", "--discard"); err != nil {
		t.Fatalf("return --discard: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "--abbrev-ref", "HEAD")); got != "feat" {
		t.Errorf("expected to be on 'feat' after return --discard; got %q", got)
	}
	// r1.txt should be back to its committed content.
	if got := strings.TrimSpace(mustGitIn(t, clone, "show", "HEAD:r1.txt")); got != "r1" {
		t.Errorf("expected r1.txt restored to 'r1'; HEAD content = %q", got)
	}
}

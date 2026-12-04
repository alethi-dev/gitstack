//go:build integration

package integration_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestPreflightGate_PushRefusesDuringRebase verifies the gate refuses
// destructive commands while .git/rebase-merge exists, and proceeds once
// the in-flight state is cleared.
func TestPreflightGate_PushRefusesDuringRebase(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)

	// Mark the clone as mid-rebase by creating the directory git itself uses
	// to track an in-progress rebase. repostate.Detect treats this as
	// InFlight.
	rebaseDir := filepath.Join(clone, ".git", "rebase-merge")
	if err := os.MkdirAll(rebaseDir, 0o755); err != nil {
		t.Fatal(err)
	}

	out, err := runGS(clone, "push")
	if err == nil {
		t.Fatalf("expected gs push to fail while mid-rebase; got success:\n%s", out)
	}
	if !strings.Contains(out, "rebase in progress") {
		t.Errorf("expected 'rebase in progress' in output; got:\n%s", out)
	}
	if !strings.Contains(out, "next: gs commit --continue") {
		t.Errorf("expected 'next: gs commit --continue' in output; got:\n%s", out)
	}

	// gs commit and gs amend should refuse for the same reason. gs status
	// should print the same banner but not error.
	for _, args := range [][]string{
		{"commit", "-m", "x"},
		{"amend", "-m", "x"},
	} {
		out, err := runGS(clone, args...)
		if err == nil {
			t.Errorf("expected gs %s to fail mid-rebase; got success:\n%s", strings.Join(args, " "), out)
		}
		if !strings.Contains(out, "next: gs commit --continue") {
			t.Errorf("gs %s: missing recovery hint; got:\n%s", strings.Join(args, " "), out)
		}
	}

	statusOut, err := runGS(clone, "status")
	if err != nil {
		t.Fatalf("gs status mid-rebase should not error: %v\n%s", err, statusOut)
	}
	if !strings.Contains(statusOut, "! rebase in progress") {
		t.Errorf("expected status banner; got:\n%s", statusOut)
	}

	// Clear the in-flight state and verify gs push no longer trips the gate.
	if err := os.RemoveAll(rebaseDir); err != nil {
		t.Fatal(err)
	}
	out, err = runGS(clone, "push")
	if err != nil {
		// Without a stack we still expect a non-gate failure (the bare clone
		// has nothing to push). The point is the gate is no longer firing.
		if strings.Contains(out, "next: gs commit --continue") {
			t.Errorf("gate still firing after clearing rebase state:\n%s", out)
		}
	}
}

// TestPreflightGate_PushDetectsManifestDrift forces the local
// refs/gitstack/branches/<branch>/manifest to point at a stale blob,
// simulating "someone else pushed since I last synced". The gate must refuse
// the push with 'next: gs sync' before git push runs.
func TestPreflightGate_PushDetectsManifestDrift(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	branch := build3ReviewStack(t, clone)

	// Build a stale blob: marshal a manifest that's structurally valid but
	// different from what was just pushed. Hash it as a git blob in the
	// clone, then point the local manifest ref at that blob. That mimics
	// "the local thinks the server is at SHA X" when the server is actually
	// at the SHA from the recent push.
	m, err := manifest.Load(clone)
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	m.Resolves = []string{"C-stale"} // changes the blob without breaking Validate
	stale, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	staleSHA := writeGitBlob(t, clone, stale)
	mustGitIn(t, clone, "update-ref",
		"refs/gitstack/branches/"+branch+"/manifest", staleSHA)

	out, err := runGS(clone, "push")
	if err == nil {
		t.Fatalf("expected gs push to refuse on drift; got success:\n%s", out)
	}
	if !strings.Contains(out, "local manifest diverged from server") {
		t.Errorf("expected drift message; got:\n%s", out)
	}
	if !strings.Contains(out, "next: gs sync") {
		t.Errorf("expected 'next: gs sync'; got:\n%s", out)
	}

	// gs sync recovers by realigning the local view of the server.
	mustGS(t, clone, "sync")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("gs push after sync should succeed: %v\n%s", err, out)
	}
}

func TestPreflightGate_PushRefusesUncommittedUserChanges(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)

	writeFile(t, clone, "README.md", "# demo\n\n1\n")
	mustGS(t, clone, "checkout", "test_branch")

	out, err := runGS(clone, "push")
	if err == nil {
		t.Fatalf("expected gs push to refuse dirty worktree; got success:\n%s", out)
	}
	if !strings.Contains(out, "uncommitted changes are not pushed") {
		t.Fatalf("push output missing dirty-worktree explanation:\n%s", out)
	}
	if !strings.Contains(out, "next: gs add <files>") {
		t.Fatalf("push output missing add/commit hint:\n%s", out)
	}
	if !strings.Contains(out, "--allow-dirty") {
		t.Fatalf("push output missing --allow-dirty hint:\n%s", out)
	}
}

// --allow-dirty lifts only the dirty-tree refusal: the carve and the
// push go through, the server gets exactly the committed tip, and the edit
// and untracked file stay behind in the working tree.
func TestPreflightGate_AllowDirtyPushesCommitsOnly(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-dirty")
	commitNewFile(t, clone, "feat.txt", "work\n", "feat: work")
	writeFile(t, clone, ".gitstack-base", "local edit\n")
	writeFile(t, clone, "scratch.txt", "untracked\n")

	if out, err := runGS(clone, "review", "create", "-t", "feat: work"); err == nil {
		t.Fatalf("expected review create to refuse the dirty tree; got success:\n%s", out)
	}
	mustGS(t, clone, "review", "create", "-t", "feat: work", "--allow-dirty")

	commitNewFile(t, clone, "more.txt", "more\n", "feat: more")
	if out, err := runGS(clone, "push"); err == nil {
		t.Fatalf("expected gs push to refuse the dirty tree; got success:\n%s", out)
	}
	mustGS(t, clone, "push", "--allow-dirty")

	head := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "HEAD"))
	remote := strings.Fields(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/feat-dirty"))
	if len(remote) == 0 || remote[0] != head {
		t.Fatalf("remote feat-dirty = %v; want HEAD %s", remote, head)
	}
	if out := mustGitIn(t, clone, "ls-tree", "--name-only", "HEAD"); strings.Contains(out, "scratch.txt") {
		t.Fatalf("pushed tree carries the untracked file:\n%s", out)
	}
	status := mustGitIn(t, clone, "status", "--porcelain")
	if !strings.Contains(status, " M .gitstack-base") || !strings.Contains(status, "?? scratch.txt") {
		t.Fatalf("uncommitted changes did not stay local:\n%s", status)
	}
}

func writeGitBlob(t *testing.T, dir string, body []byte) string {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "hash-object", "-w", "--stdin")
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	return strings.TrimSpace(string(out))
}

package push

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(cmd.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes path=content and commits it, returning the new HEAD sha.
func commit(t *testing.T, dir, path, content string) string {
	t.Helper()
	if err := writeFile(dir, path, content); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", path)
	git(t, dir, "commit", "-q", "-m", path)
	return git(t, dir, "rev-parse", "HEAD")
}

func writeFile(dir, path, content string) error {
	return os.WriteFile(filepath.Join(dir, path), []byte(content), 0o644)
}

// TestAdoptCleanRestack simulates a stack rebased out-of-band (raw git rebase
// onto a moved main). adoptCleanRestack must remap the manifest rows onto the
// rebased history, set BranchTip=HEAD, and arm pending-force.
func TestAdoptCleanRestack(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	oldMain := commit(t, dir, "m.txt", "m\n")
	// Build a 2-review stack on oldMain.
	git(t, dir, "checkout", "-q", "-b", "feat")
	r1tip := commit(t, dir, "a.txt", "a\n")
	r2tip := commit(t, dir, "b.txt", "b\n")
	// main advances (non-conflicting) and is fetched to refs/remotes/origin/main.
	git(t, dir, "checkout", "-q", "main")
	newMain := commit(t, dir, "c.txt", "c\n")
	git(t, dir, "update-ref", "refs/remotes/origin/main", newMain)
	git(t, dir, "checkout", "-q", "feat")

	m := &manifest.Manifest{
		Branch: "feat", BranchTip: r2tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r1tip}, {ReviewID: "R2", TipSHA: r2tip}},
	}

	// Author runs the raw rebase the server's recovery told them to.
	git(t, dir, "rebase", "--onto", newMain, oldMain, "feat")
	head := git(t, dir, "rev-parse", "HEAD")
	if head == r2tip {
		t.Fatal("rebase did not move HEAD")
	}

	adopted, err := adoptCleanRestack(context.Background(), dir, "feat", m)
	if err != nil {
		t.Fatalf("adoptCleanRestack: %v", err)
	}
	if !adopted {
		t.Fatal("want adopted=true for a clean out-of-band restack")
	}
	if m.BranchTip != head {
		t.Fatalf("BranchTip=%s, want HEAD %s", m.BranchTip, head)
	}
	if m.Reviews[1].TipSHA != head {
		t.Fatalf("R2 tip=%s, want HEAD %s", m.Reviews[1].TipSHA, head)
	}
	wantR1 := git(t, dir, "rev-parse", head+"~1")
	if m.Reviews[0].TipSHA != wantR1 {
		t.Fatalf("R1 tip=%s, want HEAD~1 %s", m.Reviews[0].TipSHA, wantR1)
	}
	// The remapped bottom tip carries both main's new commit and R1's change
	// (git output is newline-trimmed by the helper).
	if got := git(t, dir, "cat-file", "-p", wantR1+":c.txt"); got != "c" {
		t.Fatalf("remapped R1 missing main's commit: c.txt=%q", got)
	}
	if got := git(t, dir, "cat-file", "-p", wantR1+":a.txt"); got != "a" {
		t.Fatalf("remapped R1 missing its own change: a.txt=%q", got)
	}
	pf, _ := manifest.LoadPendingForce(dir)
	if pf == nil || !contains(pf.Branches, "feat") {
		t.Fatalf("pending-force not armed for feat: %+v", pf)
	}
}

// TestAdoptCleanRestackNoOpWhenTracking returns false (no side effects) when the
// manifest already tracks HEAD — the normal case, where the push must not force.
func TestAdoptCleanRestackNoOpWhenTracking(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	commit(t, dir, "m.txt", "m\n")
	git(t, dir, "checkout", "-q", "-b", "feat")
	tip := commit(t, dir, "a.txt", "a\n")
	m := &manifest.Manifest{Branch: "feat", BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}}
	adopted, err := adoptCleanRestack(context.Background(), dir, "feat", m)
	if err != nil {
		t.Fatal(err)
	}
	if adopted {
		t.Fatal("want adopted=false when manifest already tracks HEAD")
	}
	if pf, _ := manifest.LoadPendingForce(dir); pf != nil && contains(pf.Branches, "feat") {
		t.Fatal("pending-force armed on a no-op")
	}
}

// TestAdoptCleanRestackRefusesDivergent returns false when HEAD carries a commit
// with no patch-equivalent to the recorded tip (an amend/divergence), so the
// push does not silently force over real divergence.
func TestAdoptCleanRestackRefusesDivergent(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	oldMain := commit(t, dir, "m.txt", "m\n")
	git(t, dir, "checkout", "-q", "-b", "feat")
	r1tip := commit(t, dir, "a.txt", "a\n")
	git(t, dir, "update-ref", "refs/remotes/origin/main", oldMain)
	m := &manifest.Manifest{Branch: "feat", BranchTip: r1tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r1tip}}}
	// Amend the commit to different content: HEAD's commit is not patch-equivalent
	// to the recorded tip.
	if err := writeFile(dir, "a.txt", "DIFFERENT\n"); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "a.txt")
	git(t, dir, "commit", "-q", "--amend", "-m", "amended")

	adopted, err := adoptCleanRestack(context.Background(), dir, "feat", m)
	if err != nil {
		t.Fatal(err)
	}
	if adopted {
		t.Fatal("want adopted=false for a divergent (amended) HEAD")
	}
}

// TestAdoptCleanRestackRefusesAddedCommit exercises the commit-count guard: an
// extra commit added on top of the rebased stack makes newCount != oldCount, so
// adopt must refuse (the positional remap would otherwise point at wrong SHAs).
func TestAdoptCleanRestackRefusesAddedCommit(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	oldMain := commit(t, dir, "m.txt", "m\n")
	git(t, dir, "checkout", "-q", "-b", "feat")
	r1tip := commit(t, dir, "a.txt", "a\n")
	r2tip := commit(t, dir, "b.txt", "b\n")
	git(t, dir, "checkout", "-q", "main")
	newMain := commit(t, dir, "c.txt", "c\n")
	git(t, dir, "update-ref", "refs/remotes/origin/main", newMain)
	git(t, dir, "checkout", "-q", "feat")
	m := &manifest.Manifest{Branch: "feat", BranchTip: r2tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r1tip}, {ReviewID: "R2", TipSHA: r2tip}}}
	git(t, dir, "rebase", "--onto", newMain, oldMain, "feat")
	// An extra commit on top: every recorded commit is still patch-present (cherry
	// clean), but the stack height against origin/main no longer matches oldCount.
	commit(t, dir, "d.txt", "d\n")

	adopted, err := adoptCleanRestack(context.Background(), dir, "feat", m)
	if err != nil {
		t.Fatal(err)
	}
	if adopted {
		t.Fatal("want adopted=false when the rebased stack changed commit count")
	}
	if pf, _ := manifest.LoadPendingForce(dir); pf != nil && contains(pf.Branches, "feat") {
		t.Fatal("pending-force armed despite count mismatch")
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

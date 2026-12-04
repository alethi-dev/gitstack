//go:build integration

package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAmendMidStackRemapsTips is a regression test for the bug where amending
// a mid-stack review left intermediate reviews' TipSHAs stale in the local
// manifest, causing the next gs push to be rejected with "review tip not
// reachable from branch_tip".
func TestAmendMidStackRemapsTips(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	r2OldTip := reviewTip(t, clone, "R2")
	r3OldTip := reviewTip(t, clone, "R3")

	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "r1.txt", "r1 modified\n")
	mustGS(t, clone, "add", "r1.txt")
	mustGS(t, clone, "amend", "-m", "r1 modified")

	r2NewTip := reviewTip(t, clone, "R2")
	r3NewTip := reviewTip(t, clone, "R3")
	if r2NewTip == r2OldTip {
		t.Errorf("R2 tip wasn't remapped: still %s", r2OldTip)
	}
	if r3NewTip == r3OldTip {
		t.Errorf("R3 tip wasn't remapped: still %s", r3OldTip)
	}
	branchTip := revParse(t, clone, "refs/heads/feat")
	if r3NewTip != branchTip {
		t.Errorf("R3 tip %s != branch tip %s", r3NewTip, branchTip)
	}

	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("gs push after mid-stack amend failed:\n%s", out)
	}
	if !strings.Contains(out, "R1 patchset 2 (revised") {
		t.Errorf("expected R1 revised patchset; got:\n%s", out)
	}
}

// TestAmendAtTopOfStackOnlyMovesTopReview verifies that amending the topmost
// review leaves lower reviews' TipSHAs untouched and bumps only the top.
func TestAmendAtTopOfStackOnlyMovesTopReview(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	r1OldTip := reviewTip(t, clone, "R1")
	r2OldTip := reviewTip(t, clone, "R2")
	r3OldTip := reviewTip(t, clone, "R3")

	writeFile(t, clone, "r3.txt", "r3 modified\n")
	mustGS(t, clone, "add", "r3.txt")
	mustGS(t, clone, "amend", "-m", "r3 modified")

	if reviewTip(t, clone, "R1") != r1OldTip {
		t.Errorf("R1 tip moved unexpectedly")
	}
	if reviewTip(t, clone, "R2") != r2OldTip {
		t.Errorf("R2 tip moved unexpectedly")
	}
	if reviewTip(t, clone, "R3") == r3OldTip {
		t.Errorf("R3 tip should have moved")
	}
}

// TestAmendMidStackConflictThenContinue forces a real content conflict
// (R1 and an amend both touch shared.txt), resolves it manually, runs
// gs amend --continue, and confirms the manifest is consistent and push
// succeeds.
func TestAmendMidStackConflictThenContinue(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build2ReviewStackSharedFile(t, clone)

	mustGS(t, clone, "checkout", "R1")
	// Replace shared.txt with new content; R2's edit of shared.txt (v1 → v2)
	// will conflict when replayed onto the amended R1.
	writeFile(t, clone, "shared.txt", "v1-amended\n")
	mustGS(t, clone, "add", "shared.txt")
	out, err := runGS(clone, "amend", "-m", "R1 amended")
	if err == nil {
		t.Fatalf("expected rebase conflict; got success\n%s", out)
	}
	if !strings.Contains(out, "rebase paused on conflict") {
		t.Fatalf("expected 'rebase conflict' in error; got:\n%s", out)
	}

	// Resolve: pick R2's version (v2), drop the conflict markers, stage.
	writeFile(t, clone, "shared.txt", "v2\n")
	mustGS(t, clone, "add", "shared.txt")
	if out, err := runGS(clone, "amend", "--continue"); err != nil {
		t.Fatalf("amend --continue: %v\n%s", err, out)
	}

	r2Tip := reviewTip(t, clone, "R2")
	branchTip := revParse(t, clone, "refs/heads/feat")
	if r2Tip != branchTip {
		t.Errorf("R2 tip %s != branch tip %s after continue", r2Tip, branchTip)
	}
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push after continue: %v\n%s", err, out)
	}
}

func TestAmendContinueRequiresStagedConflictResolution(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build2ReviewStackSharedFile(t, clone)

	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "shared.txt", "v1-amended\n")
	mustGS(t, clone, "add", "shared.txt")
	out, err := runGS(clone, "amend", "-m", "R1 amended")
	if err == nil {
		t.Fatalf("expected rebase conflict; got success\n%s", out)
	}

	// Resolve the file but leave it unstaged, matching the easy-to-miss user
	// path after editing conflict markers by hand.
	writeFile(t, clone, "shared.txt", "v2\n")
	out, err = runGS(clone, "amend", "--continue")
	if err == nil {
		t.Fatalf("expected unstaged conflict resolution error; got success\n%s", out)
	}
	for _, want := range []string{"conflict resolution is not staged", "shared.txt", "gs add <files> && gs amend --continue"} {
		if !strings.Contains(out, want) {
			t.Fatalf("amend --continue output missing %q:\n%s", want, out)
		}
	}

	mustGS(t, clone, "add", "shared.txt")
	if out, err := runGS(clone, "amend", "--continue"); err != nil {
		t.Fatalf("amend --continue after staging: %v\n%s", err, out)
	}
}

// TestAmendMidStackAbortRestoresState verifies that `gs amend --abort` after a
// mid-stack rebase conflict restores the pre-amend branch tip, leaves the
// manifest unchanged, and lets a subsequent push be a no-op.
func TestAmendMidStackAbortRestoresState(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build2ReviewStackSharedFile(t, clone)

	preBranchTip := revParse(t, clone, "refs/heads/feat")
	preR1Tip := reviewTip(t, clone, "R1")
	preR2Tip := reviewTip(t, clone, "R2")

	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "shared.txt", "v1-amended\n")
	mustGS(t, clone, "add", "shared.txt")
	out, err := runGS(clone, "amend", "-m", "R1 amended")
	if err == nil {
		t.Fatalf("expected rebase conflict; got success\n%s", out)
	}
	if !strings.Contains(out, "rebase paused on conflict") {
		t.Fatalf("expected 'rebase conflict' in error; got:\n%s", out)
	}

	if out, err := runGS(clone, "amend", "--abort"); err != nil {
		t.Fatalf("amend --abort: %v\n%s", err, out)
	}

	if got := revParse(t, clone, "refs/heads/feat"); got != preBranchTip {
		t.Errorf("branch tip = %s; want %s (unchanged after abort)", got, preBranchTip)
	}
	if got := reviewTip(t, clone, "R1"); got != preR1Tip {
		t.Errorf("R1 tip = %s; want %s (restored)", got, preR1Tip)
	}
	if got := reviewTip(t, clone, "R2"); got != preR2Tip {
		t.Errorf("R2 tip = %s; want %s (restored)", got, preR2Tip)
	}

	out, err = runGS(clone, "push")
	if err != nil {
		t.Fatalf("post-abort push: %v\n%s", err, out)
	}
	if strings.Contains(out, "patchset") {
		t.Errorf("post-abort push should emit no patchsets; got:\n%s", out)
	}
}

// TestAmendMidStackConflictOnR3AfterR2Clean verifies that an amend whose
// descendant chain has a clean rebase on R2 and a conflict only on R3 stops
// AT R3 (R2's commit is already on the new chain), resolves correctly via
// --continue, and remaps every tip.
//
// Stack shape:
//
//	R1 → shared.txt = v1
//	R2 → other.txt  = "other"            (independent file, replays clean)
//	R3 → shared.txt = v3                 (conflicts with amended R1)
func TestAmendMidStackConflictOnR3AfterR2Clean(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "shared.txt", "v1\n", "R1 adds shared")
	commitNewFile(t, clone, "other.txt", "other\n", "R2 adds other")
	commitNewFile(t, clone, "shared.txt", "v3\n", "R3 mutates shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~3..HEAD~2", "R1")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "R2")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R3")
	mustGS(t, clone, "push")

	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "shared.txt", "v1-amended\n")
	mustGS(t, clone, "add", "shared.txt")
	out, err := runGS(clone, "amend", "-m", "R1 amended")
	if err == nil {
		t.Fatalf("expected rebase conflict on R3; got success\n%s", out)
	}
	if !strings.Contains(out, "rebase paused on conflict") {
		t.Fatalf("expected 'rebase conflict'; got:\n%s", out)
	}

	// R2's slice (other.txt = "other") has already replayed cleanly before the
	// conflict on R3 — that's the whole point of this test.
	if got, err := os.ReadFile(filepath.Join(clone, "other.txt")); err != nil {
		t.Fatalf("other.txt missing after R2 replay: %v", err)
	} else if string(got) != "other\n" {
		t.Errorf("other.txt = %q after R2 replay; want %q", got, "other\n")
	}

	writeFile(t, clone, "shared.txt", "v3\n")
	mustGS(t, clone, "add", "shared.txt")
	if out, err := runGS(clone, "amend", "--continue"); err != nil {
		t.Fatalf("amend --continue: %v\n%s", err, out)
	}

	branchTip := revParse(t, clone, "refs/heads/feat")
	if got := reviewTip(t, clone, "R3"); got != branchTip {
		t.Errorf("R3 tip %s != branch tip %s after continue", got, branchTip)
	}
	if reviewTip(t, clone, "R2") == reviewTip(t, clone, "R3") {
		t.Errorf("R2 and R3 tips collapsed onto the same commit")
	}
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push after continue: %v\n%s", err, out)
	} else if !strings.Contains(out, "R1 patchset 2 (revised") {
		t.Errorf("expected R1 revised; got:\n%s", out)
	}
}

// TestAmendNoEditReusesPriorMessage verifies `gs amend --no-edit` rewrites
// the tip without changing the commit message.
func TestAmendNoEditReusesPriorMessage(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	priorMsg := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%s"))
	priorTip := revParse(t, clone, "HEAD")

	writeFile(t, clone, "noedit.txt", "noedit\n")
	mustGS(t, clone, "add", "noedit.txt")
	mustGS(t, clone, "amend", "--no-edit")

	if revParse(t, clone, "HEAD") == priorTip {
		t.Errorf("amend --no-edit didn't rewrite HEAD; still %s", priorTip)
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%s")); got != priorMsg {
		t.Errorf("amend --no-edit changed message: %q (want %q)", got, priorMsg)
	}
}

// TestAmendNoChangesNoMessageIsNoOpOrFails pins the behavior of `gs amend`
// with nothing staged and no -m / --no-edit: either it's a no-op (HEAD
// unchanged) or it errors. Either is fine; what we want to prevent is silent
// destructive behavior.
func TestAmendNoChangesNoMessageIsNoOpOrFails(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	preTip := revParse(t, clone, "HEAD")
	out, err := runGS(clone, "amend")
	postTip := revParse(t, clone, "HEAD")

	switch {
	case err != nil:
		// Errored — fine, but confirm worktree wasn't mangled.
		if postTip != preTip {
			t.Errorf("amend errored but HEAD moved: %s -> %s\n%s", preTip, postTip, out)
		}
	case postTip != preTip:
		t.Errorf("amend with no changes silently moved HEAD: %s -> %s\n%s", preTip, postTip, out)
	}
}

// TestContinueWithoutRebaseInProgressFailsGracefully verifies that running
// `gs amend --continue` outside a conflict prints a friendly error rather
// than the raw gsstate file-not-found.
func TestContinueWithoutRebaseInProgressFailsGracefully(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out, err := runGS(clone, "amend", "--continue")
	if err == nil {
		t.Fatalf("expected error; got success\n%s", out)
	}
	if !strings.Contains(out, "nothing to continue") {
		t.Errorf("expected 'nothing to continue'; got:\n%s", out)
	}
	if strings.Contains(out, "no such file or directory") {
		t.Errorf("error leaked raw gsstate path:\n%s", out)
	}
}

// TestAmendThatEmptiesTopReviewKeepsTips is issue #314 through the CLI and
// the server: moving all of the top review's change into the review below
// keeps the top review as an empty commit, so neither review takes the
// other's commit; the push publishes the right slices, and abandoning the
// emptied review retires it.
func TestAmendThatEmptiesTopReviewKeepsTips(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build2ReviewStackSharedFile(t, clone)
	base := revParse(t, clone, "refs/remotes/origin/main")

	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "shared.txt", "v2\n") // R2's whole change
	mustGS(t, clone, "add", "shared.txt")
	out := mustGS(t, clone, "amend", "--no-edit")
	if !strings.Contains(out, "R2 now changes nothing") || !strings.Contains(out, "gs review abandon R2") {
		t.Errorf("amend output does not name the emptied review:\n%s", out)
	}
	assertOwnTips(t, clone, base)

	mustGS(t, clone, "top")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push after the emptying amend: %v\n%s", err, out)
	} else if !strings.Contains(out, "R1 patchset 2 (revised") {
		t.Errorf("push did not revise R1:\n%s", out)
	}
	mustGS(t, clone, "review", "abandon", "R2", "--reason", "moved into R1")
	m := loadManifest(t, clone)
	if len(m.Reviews) != 1 || m.Reviews[0].ReviewID != "R1" {
		t.Fatalf("manifest after abandon = %+v; want R1 alone", m.Reviews)
	}
	if got := revParse(t, clone, "refs/heads/feat"); got != m.Reviews[0].TipSHA {
		t.Errorf("feat at %s after abandon; want R1's tip %s", got, m.Reviews[0].TipSHA)
	}
}

// TestAmendConflictResolvedToNothingKeepsTips is the issue's exact path:
// the replay of the top review conflicts, and the author resolves it to the
// amended review's version, so the top commit has nothing left. git drops
// such a commit on --continue; gs must keep it.
func TestAmendConflictResolvedToNothingKeepsTips(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build2ReviewStackSharedFile(t, clone)
	base := revParse(t, clone, "refs/remotes/origin/main")

	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "shared.txt", "v3\n")
	mustGS(t, clone, "add", "shared.txt")
	if out, err := runGS(clone, "amend", "--no-edit"); err == nil {
		t.Fatalf("expected a replay conflict; got success\n%s", out)
	}
	writeFile(t, clone, "shared.txt", "v3\n") // keep R1's version: R2 is left with nothing
	mustGS(t, clone, "add", "shared.txt")
	out := mustGS(t, clone, "amend", "--continue")
	if !strings.Contains(out, "R2 now changes nothing") {
		t.Errorf("amend --continue output does not name the emptied review:\n%s", out)
	}
	assertOwnTips(t, clone, base)
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push after continue: %v\n%s", err, out)
	}
}

// assertOwnTips checks the two-review manifest after an edit that emptied
// R2: R1 covers its own commit (not the base), R2 has a tip of its own that
// changes nothing, and the top tip is the branch tip.
func assertOwnTips(t *testing.T, clone, base string) {
	t.Helper()
	r1, r2 := reviewTip(t, clone, "R1"), reviewTip(t, clone, "R2")
	if r1 == base {
		t.Fatalf("R1's tip is the base %s: the tips shifted down", base)
	}
	if r1 == r2 {
		t.Fatalf("R1 and R2 share tip %s", r1)
	}
	if got := revParse(t, clone, r2+"^"); got != r1 {
		t.Errorf("R2's tip %s does not sit on R1's tip %s", r2, r1)
	}
	if revParse(t, clone, r1+"^{tree}") != revParse(t, clone, r2+"^{tree}") {
		t.Errorf("R2 still changes something")
	}
	if got := revParse(t, clone, "refs/heads/feat"); got != r2 {
		t.Errorf("feat at %s; want R2's tip %s", got, r2)
	}
}

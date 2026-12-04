//go:build integration

package integration_test

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestCommitAtTopExtendsTopReview verifies that gs commit at the top of the
// stack moves only the topmost review's TipSHA forward.
func TestCommitAtTopExtendsTopReview(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	r1OldTip := reviewTip(t, clone, "R1")
	r2OldTip := reviewTip(t, clone, "R2")
	r3OldTip := reviewTip(t, clone, "R3")

	commitNewFile(t, clone, "r3-extra.txt", "more\n", "extend R3")

	if reviewTip(t, clone, "R1") != r1OldTip {
		t.Errorf("R1 tip moved")
	}
	if reviewTip(t, clone, "R2") != r2OldTip {
		t.Errorf("R2 tip moved")
	}
	if reviewTip(t, clone, "R3") == r3OldTip {
		t.Errorf("R3 tip should have advanced")
	}

	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if !strings.Contains(out, "R3 patchset 2 (extended") {
		t.Errorf("expected R3 extended; got:\n%s", out)
	}
	for _, prefix := range []string{"R1 ", "R2 "} {
		if strings.Contains(out, prefix+"patchset") {
			t.Errorf("expected %s to be silent; got:\n%s", prefix, out)
		}
	}
}

// TestNewReviewChainCarvesNewTopReview verifies that
// `gs commit --review -t T` creates a new top review whose slice is
// the just-made commit, and the previous top review's tip is unchanged. It
// also pins the issue #119 behavior change: the carve runs its own post-carve
// push (parity with bare `gs review create`), allocating patchset 1 right away
// rather than leaving a manual `gs push`.
func TestNewReviewChainCarvesNewTopReview(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	r3OldTip := reviewTip(t, clone, "R3")

	writeFile(t, clone, "r4.txt", "r4\n")
	mustGS(t, clone, "add", "r4.txt")
	out := mustGS(t, clone, "commit", "-m", "r4", "--review", "-t", "R4 carved")

	if !strings.Contains(out, "created R4") {
		t.Errorf("expected 'created R4' in output; got:\n%s", out)
	}
	// The post-carve push happens inside `gs commit --review` now, so patchset 1
	// is allocated in this one command and the push hint is suppressed.
	if !strings.Contains(out, "R4 patchset 1 (initial") {
		t.Errorf("expected R4 initial patchset from commit --review; got:\n%s", out)
	}
	if strings.Contains(out, "next: gs push") {
		t.Errorf("auto-pushed commit --review should not print the push hint; got:\n%s", out)
	}
	m := loadManifest(t, clone)
	if len(m.Reviews) != 4 {
		t.Fatalf("expected 4 reviews, got %d\n%s", len(m.Reviews), manifestJSON(m))
	}
	if got := m.Reviews[len(m.Reviews)-1].ReviewID; got != "R4" {
		t.Errorf("topmost review = %s; want R4", got)
	}
	if reviewTip(t, clone, "R3") != r3OldTip {
		t.Errorf("R3 tip moved (--review should have left it alone)")
	}

	// The carve already pushed, so a follow-up push is a no-op — it must not
	// re-allocate an R4 patchset.
	pushOut, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, pushOut)
	}
	if strings.Contains(pushOut, "R4 patchset") {
		t.Errorf("follow-up push should not allocate another R4 patchset; got:\n%s", pushOut)
	}
}

// TestNewReviewDefaultsTitle verifies --review uses the commit subject when
// -t/--title is omitted.
func TestNewReviewDefaultsTitle(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	writeFile(t, clone, "untitled.txt", "x\n")
	mustGS(t, clone, "add", "untitled.txt")
	out := mustGS(t, clone, "commit", "-m", "no title", "--review")
	if !strings.Contains(out, "created R4") {
		t.Fatalf("expected created R4; got:\n%s", out)
	}
	if got := reviewTitle(t, repo, "R4"); got != "no title" {
		t.Errorf("review title = %q; want commit subject", got)
	}
}

// TestMidStackInsertExtendsOperatedReview verifies that a `gs commit` while
// detached at R2's tip extends R2 (not R3) and rebases R3 on top.
func TestMidStackInsertExtendsOperatedReview(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	r1OldTip := reviewTip(t, clone, "R1")
	r2OldTip := reviewTip(t, clone, "R2")

	mustGS(t, clone, "checkout", "R2")
	writeFile(t, clone, "r2-extra.txt", "r2 extra\n")
	mustGS(t, clone, "add", "r2-extra.txt")
	mustGS(t, clone, "commit", "-m", "insert into R2")

	if reviewTip(t, clone, "R1") != r1OldTip {
		t.Errorf("R1 tip moved unexpectedly on mid-stack insert")
	}
	if reviewTip(t, clone, "R2") == r2OldTip {
		t.Errorf("R2 tip should have advanced (operated review)")
	}

	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if !strings.Contains(out, "R2 patchset 2 (extended") {
		t.Errorf("expected R2 extended; got:\n%s", out)
	}
	if !strings.Contains(out, "R3 patchset 2 (rebased") {
		t.Errorf("expected R3 rebased after R2 insert; got:\n%s", out)
	}
}

// TestMidStackInsertParentsAtR2OldTip pins the ancestry invariant for
// mid-stack insertion: after `gs checkout R2` + `gs commit`, the new R2 tip's
// parent is R2's old tip (i.e., the commit is appended to R2's slice — not
// stacked on top of R3 and back-rebased).
func TestMidStackInsertParentsAtR2OldTip(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	r2OldTip := reviewTip(t, clone, "R2")

	mustGS(t, clone, "checkout", "R2")
	writeFile(t, clone, "r2-extra.txt", "r2 extra\n")
	mustGS(t, clone, "add", "r2-extra.txt")
	mustGS(t, clone, "commit", "-m", "insert into R2")

	r2NewTip := reviewTip(t, clone, "R2")
	parent := revParse(t, clone, r2NewTip+"^")
	if parent != r2OldTip {
		t.Errorf("new R2 tip parent = %s; want R2 old tip %s", parent, r2OldTip)
	}
}

// TestNewReviewFromMidStackErrors verifies the friendly error path for
// `gs commit --review` invoked while detached at a non-top review: the
// command must reject rather than silently mis-carve. Pins the check at
// cmd/gs/main.go:309.
func TestNewReviewFromMidStackErrors(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	mustGS(t, clone, "checkout", "R2")
	writeFile(t, clone, "mid-new.txt", "mid\n")
	mustGS(t, clone, "add", "mid-new.txt")
	out, err := runGS(clone, "commit", "-m", "mid-new", "--review", "-t", "MidNew")
	if err == nil {
		t.Fatalf("expected error; got success\n%s", out)
	}
	if !strings.Contains(out, "only works at the top of the stack") {
		t.Errorf("expected 'only works at the top of the stack'; got:\n%s", out)
	}
}

// TestAmendThenCommitFoldsIntoSingleRevisedPatchset verifies that a revise
// (amend) and an extend (additional commit) on the same review, batched into
// one push, produce exactly one patchset line classified as "revised" — the
// extend is folded into the force-push instead of allocated as a separate
// patchset.
func TestAmendThenCommitFoldsIntoSingleRevisedPatchset(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R1")
	mustGS(t, clone, "push")

	writeFile(t, clone, "a.txt", "a-amended\n")
	mustGS(t, clone, "add", "a.txt")
	mustGS(t, clone, "amend", "-m", "A amended")

	commitNewFile(t, clone, "b.txt", "b\n", "B")

	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if !strings.Contains(out, "R1 patchset 2 (revised") {
		t.Errorf("expected R1 revised; got:\n%s", out)
	}
	r1Lines := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "R1 patchset") {
			r1Lines++
		}
	}
	if r1Lines != 1 {
		t.Errorf("expected exactly 1 R1 patchset line; got %d:\n%s", r1Lines, out)
	}
}

// TestCommitWithoutMessageFails verifies gs commit with no -m flag prints a
// clear error rather than silently no-op'ing.
func TestCommitWithoutMessageFails(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	writeFile(t, clone, "drift.txt", "drift\n")
	mustGS(t, clone, "add", "drift.txt")
	out, err := runGS(clone, "commit")
	if err == nil {
		t.Fatalf("expected error; got success\n%s", out)
	}
	if !strings.Contains(out, "message required") {
		t.Errorf("expected 'message required' in error; got:\n%s", out)
	}
}

// TestNewReviewOnEmptyStackCarvesFirstReview exercises the preTip=HEAD branch
// in commitAction (main.go:278) — `gs commit --review` on a branch that
// has been pushed but has no reviews yet. The just-made commit becomes R1.
func TestNewReviewOnEmptyStackCarvesFirstReview(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	// Seed branch with an initial commit so origin knows about it.
	commitNewFile(t, clone, "seed.txt", "seed\n", "seed")
	mustGS(t, clone, "push")

	// No reviews yet. --review on the next commit must carve R1.
	writeFile(t, clone, "first.txt", "first\n")
	mustGS(t, clone, "add", "first.txt")
	out := mustGS(t, clone, "commit", "-m", "first", "--review", "-t", "R1 first")
	if !strings.Contains(out, "created R1") {
		t.Errorf("expected 'created R1'; got:\n%s", out)
	}
	m := loadManifest(t, clone)
	if len(m.Reviews) != 1 {
		t.Fatalf("expected 1 review, got %d\n%s", len(m.Reviews), manifestJSON(m))
	}
	if m.Reviews[0].ReviewID != "R1" {
		t.Errorf("first review id = %s; want R1", m.Reviews[0].ReviewID)
	}
}

// TestNewReviewOnNeverPushedBranchPushesThenCarves covers issues #109 and #119:
// `gs commit --review` on a branch that has never been pushed must push the
// branch first, carve, then run the post-carve push — exactly like bare
// `gs review create` — instead of making the commit and then failing the carve
// with branch_not_found or leaving a manual `gs push` to allocate patchset 1.
func TestNewReviewOnNeverPushedBranchPushesThenCarves(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	// Seed the branch locally. Deliberately no gs push: origin has no
	// refs/heads/feat, so the server can't know the branch yet.
	commitNewFile(t, clone, "seed.txt", "seed\n", "seed")

	writeFile(t, clone, "first.txt", "first\n")
	mustGS(t, clone, "add", "first.txt")
	out := mustGS(t, clone, "commit", "-m", "first", "--review", "-t", "R1 first")
	if !strings.Contains(out, "pushed branch feat") {
		t.Errorf("expected the branch to be auto-pushed before the carve; got:\n%s", out)
	}
	if !strings.Contains(out, "created R1") {
		t.Errorf("expected 'created R1'; got:\n%s", out)
	}
	// The post-carve push (issue #119) allocates patchset 1 in the same command,
	// so there is no lingering push hint.
	if !strings.Contains(out, "R1 patchset 1") {
		t.Errorf("expected the post-carve push to allocate R1 patchset 1; got:\n%s", out)
	}
	if strings.Contains(out, "next: gs push") {
		t.Errorf("a fully auto-pushed carve should not print the push hint; got:\n%s", out)
	}
	m := loadManifest(t, clone)
	if len(m.Reviews) != 1 {
		t.Fatalf("expected 1 review, got %d\n%s", len(m.Reviews), manifestJSON(m))
	}
	if m.Reviews[0].ReviewID != "R1" {
		t.Errorf("first review id = %s; want R1", m.Reviews[0].ReviewID)
	}
}

// TestNewReviewWithDirtyTreeStillCarves pins that neither the never-pushed
// pre-push (issue #109) nor the post-carve push (issue #119) regresses the
// partial-staging workflow: on a branch origin already knows, `gs commit
// --review` with other files still dirty must carve without pushing. The push
// gate refuses dirty trees, so the post-carve push is deferred and the
// manual-push hint stands — no patchset is allocated until the tree is clean.
func TestNewReviewWithDirtyTreeStillCarves(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "seed.txt", "seed\n", "seed")
	mustGS(t, clone, "push")

	// Stage one file, leave another untracked — partial staging.
	writeFile(t, clone, "staged.txt", "staged\n")
	writeFile(t, clone, "wip.txt", "not ready\n")
	mustGS(t, clone, "add", "staged.txt")
	out := mustGS(t, clone, "commit", "-m", "staged only", "--review", "-t", "R1 staged")
	if !strings.Contains(out, "created R1") {
		t.Errorf("expected 'created R1'; got:\n%s", out)
	}
	// The dirty tree defers the post-carve push: no patchset allocated, hint kept.
	if strings.Contains(out, "patchset 1") {
		t.Errorf("dirty tree should defer the post-carve push, not allocate a patchset; got:\n%s", out)
	}
	if !strings.Contains(out, "next: gs push") {
		t.Errorf("expected the manual-push hint on a deferred carve; got:\n%s", out)
	}

	// Once the rest is committed and the tree is clean, the manual push the user
	// was pointed at allocates patchset 1 — the carve was deferred, not lost.
	mustGS(t, clone, "add", "wip.txt")
	mustGS(t, clone, "commit", "-m", "wip ready")
	pushOut := mustGS(t, clone, "push")
	if !strings.Contains(pushOut, "R1 patchset 1") {
		t.Errorf("manual push should allocate patchset 1 after the deferral; got:\n%s", pushOut)
	}
}

// TestCommitContinueWithoutConflictFails verifies the friendly error path for
// `gs commit --continue` outside a rebase. Companion to the amend version.
func TestCommitContinueWithoutConflictFails(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out, err := runGS(clone, "commit", "--continue")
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

// TestCommitAbortWithoutInFlightFailsGracefully verifies `gs commit --abort`
// outside an in-flight op prints a friendly "nothing to abort" message
// rather than leaking the raw gsstate path. Companion to the amend
// --continue variant.
func TestCommitAbortWithoutInFlightFailsGracefully(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out, err := runGS(clone, "commit", "--abort")
	if err == nil {
		t.Fatalf("expected error; got success\n%s", out)
	}
	if !strings.Contains(out, "nothing to abort") {
		t.Errorf("expected 'nothing to abort'; got:\n%s", out)
	}
	if strings.Contains(out, "no such file or directory") {
		t.Errorf("error leaked raw gsstate path:\n%s", out)
	}
}

// TestCommitOnDifferentBranchReclaimsPushedForeignManifest: the manifest slot
// still holds feat's stack after a raw branch change. The server already has
// that stack, so `gs commit` on the new branch reclaims the slot with a note
// (it used to refuse and point at deleting the file by hand), never leaks
// commitop's low-level `rev-parse <sha>~3` failure, and switching back
// rehydrates feat's three reviews from the server.
func TestCommitOnDifferentBranchReclaimsPushedForeignManifest(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone) // leaves .gitstack/branch-reviews.json keyed to 'feat', pushed

	mustGitIn(t, clone, "checkout", "-q", "main")
	mustGitIn(t, clone, "checkout", "-q", "-b", "other")
	writeFile(t, clone, "z.txt", "z\n")
	mustGitIn(t, clone, "add", "z.txt")

	out, err := runGS(clone, "commit", "-m", "Z")
	if err != nil {
		t.Fatalf("commit on a new branch should reclaim a pushed foreign manifest; got:\n%s", out)
	}
	if !strings.Contains(out, "cleared leftover manifest for branch feat") {
		t.Errorf("expected a reclaim note naming feat; got:\n%s", out)
	}
	if strings.Contains(out, "remap tips") || strings.Contains(out, "rev-parse") {
		t.Errorf("output leaked low-level rev-parse failure:\n%s", out)
	}

	mustGS(t, clone, "switch", "feat")
	m, err := manifest.Load(clone)
	if err != nil || m == nil || m.Branch != "feat" || len(m.Reviews) != 3 {
		t.Fatalf("switching back should rehydrate feat's 3 reviews; got %+v (err=%v)", m, err)
	}
}

// TestResolvesWithBogusCommentIDFails verifies that --resolves with an unknown
// thread prefix fails before it is recorded in the local sidecar.
func TestResolvesWithBogusCommentIDFails(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	writeFile(t, clone, "fix.txt", "fix\n")
	mustGS(t, clone, "add", "fix.txt")
	out, err := runGS(clone, "commit", "-m", "fix bogus", "--resolves", "C99999999999999999999999999")
	if err == nil {
		t.Fatalf("expected bogus --resolves to fail; got success\n%s", out)
	}
	if !strings.Contains(out, "unknown thread prefix") {
		t.Fatalf("expected unknown prefix error; got:\n%s", out)
	}
}

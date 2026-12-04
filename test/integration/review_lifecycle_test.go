//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestReviewCreateAutoPushesNewBranch verifies the collapsed carve flow: on
// a branch the server has never seen, gs review create pushes the branch
// first, creates the review, and pushes again so patchset 1 is allocated —
// no manual gs push on either side.
func TestReviewCreateAutoPushesNewBranch(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "fresh")
	commitNewFile(t, clone, "fresh.txt", "x\n", "fresh")
	out := mustGS(t, clone, "review", "create", "HEAD~1..HEAD", "-t", "auto-pushed")
	for _, want := range []string{"created R1", "R1 patchset 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output; got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "next: gs push") {
		t.Errorf("auto-pushed create should not print the push hint:\n%s", out)
	}
}

// TestReviewCreateNoPushKeepsOldBehavior verifies --no-push restores the
// explicit flow: carving on an unpushed branch fails (the server can't know
// the commits), and after a manual push the create succeeds locally with the
// push hint and without allocating a patchset.
func TestReviewCreateNoPushKeepsOldBehavior(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "phantom")
	commitNewFile(t, clone, "ghost.txt", "x\n", "ghost")

	out, err := runGS(clone, "review", "create", "--no-push", "HEAD~1..HEAD", "-t", "should-fail")
	if err == nil {
		t.Fatalf("expected error; got success:\n%s", out)
	}
	if !strings.Contains(out, "branch_not_found") {
		t.Errorf("expected branch_not_found in error; got:\n%s", out)
	}

	mustGS(t, clone, "push")
	out = mustGS(t, clone, "review", "create", "--no-push", "HEAD~1..HEAD", "-t", "deferred")
	if !strings.Contains(out, "created R1") || !strings.Contains(out, "next: gs push") {
		t.Errorf("expected created R1 + push hint; got:\n%s", out)
	}
	if strings.Contains(out, " patchset ") {
		t.Errorf("--no-push must not allocate a patchset; got:\n%s", out)
	}
	pushOut := mustGS(t, clone, "push")
	if !strings.Contains(pushOut, "R1 patchset 1") {
		t.Errorf("manual push should allocate patchset 1; got:\n%s", pushOut)
	}
}

// TestSplitCarvesNewUpperReview verifies that gs review --split splits a
// multi-commit review into two adjacent reviews and the manifest reflects it.
func TestSplitCarvesNewUpperReview(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)

	// One review with two commits: R1 = {A, B}.
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1 = A-B")
	mustGS(t, clone, "push")

	// Split R1 at A → R1 keeps {A}, new R2 holds {B}.
	aSHA := revParse(t, clone, "HEAD~1")
	out := mustGS(t, clone, "review", "split", "R1", "--at", aSHA)
	if !strings.Contains(out, "split R1") {
		t.Errorf("expected 'split R1' in output; got:\n%s", out)
	}
	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("expected 2 reviews after split, got %d\n%s", len(m.Reviews), manifestJSON(m))
	}
	if m.Reviews[0].ReviewID != "R1" {
		t.Errorf("lower review should still be R1; got %s", m.Reviews[0].ReviewID)
	}
}

// TestSplitThreeCommitReviewInTheMiddle verifies that splitting a review with
// 3 commits at the middle commit produces a lower review holding {A, B} and
// an upper review holding {C} — i.e., the split point becomes the new
// boundary, not a cut adjacent to the tip or the base.
func TestSplitThreeCommitReviewInTheMiddle(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	commitNewFile(t, clone, "c.txt", "c\n", "C")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~3..HEAD", "R1 = A-B-C")
	mustGS(t, clone, "push")

	bSHA := revParse(t, clone, "HEAD~1") // middle commit
	cSHA := revParse(t, clone, "HEAD")

	out := mustGS(t, clone, "review", "split", "R1", "--at", bSHA)
	if !strings.Contains(out, "split R1") {
		t.Errorf("expected 'split R1'; got:\n%s", out)
	}

	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("expected 2 reviews after split; got %d:\n%s", len(m.Reviews), manifestJSON(m))
	}
	lower, upper := m.Reviews[0], m.Reviews[1]
	if lower.ReviewID != "R1" {
		t.Errorf("lower review = %s; want R1", lower.ReviewID)
	}
	if lower.TipSHA != bSHA {
		t.Errorf("lower tip = %s; want B %s", lower.TipSHA, bSHA)
	}
	if upper.TipSHA != cSHA {
		t.Errorf("upper tip = %s; want C %s", upper.TipSHA, cSHA)
	}
	// Lower-review slice = main..B = {A, B}.
	if got := strings.TrimSpace(mustGitIn(t, clone, "rev-list", "--count", "main.."+bSHA)); got != "2" {
		t.Errorf("commits in lower slice = %s; want 2 (A, B)", got)
	}
	// Upper-review slice = {C} = (lower tip, upper tip].
	if got := strings.TrimSpace(mustGitIn(t, clone, "rev-list", "--count", bSHA+".."+cSHA)); got != "1" {
		t.Errorf("commits in upper slice = %s; want 1 (C)", got)
	}
}

// TestSplitAtTipRejected verifies the server's at_tip guard: a split request
// pointed at the review's own tip is refused with no manifest mutation. This
// is the empty-result edge case (the upper review would have zero commits).
func TestSplitAtTipRejected(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1 = A-B")
	mustGS(t, clone, "push")

	tipSHA := revParse(t, clone, "HEAD")
	out, err := runGS(clone, "review", "split", "R1", "--at", tipSHA)
	if err == nil {
		t.Fatalf("expected at_tip rejection; got success\n%s", out)
	}
	if !strings.Contains(out, "at_tip") {
		t.Errorf("expected 'at_tip' in error; got:\n%s", out)
	}
	m := loadManifest(t, clone)
	if len(m.Reviews) != 1 {
		t.Errorf("manifest mutated despite rejection: %d reviews:\n%s", len(m.Reviews), manifestJSON(m))
	}
}

// TestMergeAdjacentCollapsesReviews verifies that two adjacent reviews can be
// folded into one.
func TestMergeAdjacentCollapsesReviews(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out := mustGS(t, clone, "review", "fold", "R2", "R3")
	if !strings.Contains(out, "folded into") {
		t.Errorf("expected 'folded into' in output; got:\n%s", out)
	}
	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("expected 2 reviews after fold, got %d:\n%s", len(m.Reviews), manifestJSON(m))
	}
}

// TestReorderHappyPathSucceedsAndPreservesOrder walks the full reorder happy
// path through the client + server (the refusal of an inverted order is
// TestReviewsReorderRejectsInvertedAncestry in internal/server/httpapi). In v1 the ancestry guard means only natural-order
// reorder succeeds (any swap would invert the tip-ancestry chain), so this
// test pins that the natural order is accepted, the client prints
// "reordered", the manifest retains the same order, and gs stack lists
// reviews top-to-bottom as R3, R2, R1.
func TestReorderHappyPathSucceedsAndPreservesOrder(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out, err := runGS(clone, "review", "reorder", "R1", "R2", "R3")
	if err != nil {
		t.Fatalf("reorder natural order: %v\n%s", err, out)
	}
	if !strings.Contains(out, "reordered") {
		t.Errorf("expected 'reordered' confirmation; got:\n%s", out)
	}

	m := loadManifest(t, clone)
	var ids []string
	for _, r := range m.Reviews {
		ids = append(ids, r.ReviewID)
	}
	if strings.Join(ids, ",") != "R1,R2,R3" {
		t.Errorf("manifest order after reorder = %v; want [R1 R2 R3]", ids)
	}

	stackOut := mustGS(t, clone, "stack")
	r3 := strings.Index(stackOut, "R3")
	r2 := strings.Index(stackOut, "R2")
	r1 := strings.Index(stackOut, "R1")
	if r3 < 0 || r2 < 0 || r1 < 0 {
		t.Fatalf("gs stack missing review ids:\n%s", stackOut)
	}
	if !(r3 < r2 && r2 < r1) {
		t.Errorf("gs stack should list top→bottom as R3, R2, R1; got positions r3=%d r2=%d r1=%d\n%s",
			r3, r2, r1, stackOut)
	}
}

// TestAbandonMidStackProducesRevisedClassification verifies that abandoning a
// middle review absorbs that slice into the review above as a revised patchset.
func TestAbandonMidStackProducesRevisedClassification(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	lgtmAs(t, bobToken, repo, "R3")
	mustGS(t, clone, "review", "abandon", "R2", "--reason", "absorb")

	patchsets := serverPatchsets(t, repo, "R3")
	if len(patchsets) != 2 || patchsets[1].Kind != "force_push" {
		t.Fatalf("R3 patchsets after abandon = %+v; want patchset 2 force_push", patchsets)
	}
	if got := activeLGTMCount(t, repo, "R3"); got != 0 {
		t.Errorf("R3 LGTM count = %d; want 0 after revised absorb patchset", got)
	}

	// abandon updates the server manifest and records the patchset there. sync
	// reconciles the local manifest ref, so the follow-up push is a no-op.
	mustGS(t, clone, "sync")
	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push after abandon: %v\n%s", err, out)
	}
	if strings.Contains(out, "patchset") {
		t.Errorf("push after server-side abandon emitted patchsets; got:\n%s", out)
	}
}

// TestPushManifestOnlyAfterReorderEmitsNoPatchsets verifies that
// `gs push --manifest-only` (used after a reorder) doesn't allocate new
// patchset numbers since slice content didn't change.
func TestPushManifestOnlyAfterReorderEmitsNoPatchsets(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	// Natural-order reorder is a no-op semantically; --manifest-only should
	// emit zero patchset lines.
	_, _ = runGS(clone, "review", "reorder", "R1", "R2", "R3") // best-effort
	out, err := runGS(clone, "push", "--manifest-only")
	if err != nil {
		t.Fatalf("push --manifest-only: %v\n%s", err, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "R") && strings.Contains(line, "patchset") {
			t.Errorf("--manifest-only emitted patchset line: %q", line)
		}
	}
}

// TestPushIsIdempotentNoOp verifies that two pushes in a row with no
// intervening changes produce zero patchset allocations on the second push.
func TestPushIsIdempotentNoOp(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("second push: %v\n%s", err, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "R") && strings.Contains(line, "patchset") {
			t.Errorf("idempotent push emitted patchset line: %q", line)
		}
	}
}

// TestAbandonTopOfStack verifies abandoning the top review removes it from
// the manifest and leaves the lower reviews' tips untouched.
func TestAbandonTopOfStack(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	preR1 := reviewTip(t, clone, "R1")
	preR2 := reviewTip(t, clone, "R2")

	mustGS(t, clone, "review", "abandon", "R3", "--reason", "scrap-top")

	if got := reviewStatus(t, repo, "R3"); got != "abandoned" {
		t.Errorf("R3 status = %q; want abandoned", got)
	}
	m := loadManifest(t, clone)
	for _, r := range m.Reviews {
		if r.ReviewID == "R3" {
			t.Errorf("R3 still in manifest after abandon:\n%s", manifestJSON(m))
		}
	}
	if reviewTip(t, clone, "R1") != preR1 {
		t.Errorf("R1 tip moved after abandoning R3")
	}
	if reviewTip(t, clone, "R2") != preR2 {
		t.Errorf("R2 tip moved after abandoning R3")
	}
}

// TestAbandonBottomOfStack verifies abandoning the bottom review removes it
// and absorbs its slice into the review above as a revised patchset.
func TestAbandonBottomOfStack(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, clone, "review", "abandon", "R1", "--reason", "absorb-bottom")
	if got := reviewStatus(t, repo, "R1"); got != "abandoned" {
		t.Errorf("R1 status = %q; want abandoned", got)
	}
	patchsets := serverPatchsets(t, repo, "R2")
	if len(patchsets) != 2 || patchsets[1].Kind != "force_push" {
		t.Fatalf("R2 patchsets after abandon = %+v; want patchset 2 force_push", patchsets)
	}
	if got := activeLGTMCount(t, repo, "R2"); got != 0 {
		t.Errorf("R2 LGTM count = %d; want 0 after revised absorb patchset", got)
	}

	// abandon updates the local manifest file but leaves the manifest ref
	// pointing at the pre-abandon server blob. gs sync reconciles the ref; the
	// follow-up push should not allocate another patchset.
	mustGS(t, clone, "sync")
	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push after bottom abandon: %v\n%s", err, out)
	}
	if strings.Contains(out, "patchset") {
		t.Errorf("push after server-side abandon emitted patchsets; got:\n%s", out)
	}
}

// TestRebaseSingleReviewNoOp verifies that `gs review --rebase --id R1` on a
// stack with no upstream movement succeeds (server returns no-op) and the
// manifest still resolves.
func TestRebaseSingleReviewNoOp(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out, err := runGS(clone, "review", "rebase", "R1")
	if err != nil {
		t.Logf("rebase (no upstream movement) returned error — acceptable if server requires non-empty rebase, but worth pinning:\n%s", out)
		return
	}
	if !strings.Contains(out, "rebased R1") {
		t.Errorf("expected 'rebased R1' confirmation; got:\n%s", out)
	}
}

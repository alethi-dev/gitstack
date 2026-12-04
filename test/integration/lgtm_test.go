//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestLGTMSurvivesTopOfStackAppend verifies that a top-of-stack commit
// (extended classification) doesn't reset LGTMs on lower reviews whose
// content is unchanged.
func TestLGTMSurvivesTopOfStackAppend(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")

	commitNewFile(t, clone, "more.txt", "more\n", "more on top")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}

	if got := activeLGTMCount(t, repo, "R1"); got != 1 {
		t.Errorf("R1 LGTM count = %d; want 1 (top-of-stack append should not reset)", got)
	}
	if got := activeLGTMCount(t, repo, "R2"); got != 1 {
		t.Errorf("R2 LGTM count = %d; want 1", got)
	}
}

// TestLGTMResetByRevisedPatchset verifies that a content-changing patchset
// (revised) on a review resets its LGTMs.
func TestLGTMResetByRevisedPatchset(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	lgtmAs(t, bobToken, repo, "R2")
	if got := activeLGTMCount(t, repo, "R2"); got != 1 {
		t.Fatalf("setup: R2 LGTM count = %d; want 1", got)
	}

	// Amend R2 → revised patchset → LGTM should reset.
	mustGS(t, clone, "checkout", "R2")
	writeFile(t, clone, "r2.txt", "r2 mutated\n")
	mustGS(t, clone, "add", "r2.txt")
	mustGS(t, clone, "amend", "-m", "R2 mutated")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}

	if got := activeLGTMCount(t, repo, "R2"); got != 0 {
		t.Errorf("R2 LGTM count = %d; want 0 (revised patchset should reset)", got)
	}
}

// TestLGTMWithdrawClearsActiveCount verifies that the author of an LGTM can
// withdraw it.
func TestLGTMWithdrawClearsActiveCount(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	lgtmAs(t, bobToken, repo, "R1")
	if got := activeLGTMCount(t, repo, "R1"); got != 1 {
		t.Fatalf("setup: R1 LGTM count = %d; want 1", got)
	}

	apiPost(t, bobToken, repoBase(repo)+"/lgtms/withdraw",
		map[string]any{"review_id": "R1"}, nil)

	if got := activeLGTMCount(t, repo, "R1"); got != 0 {
		t.Errorf("R1 LGTM count = %d; want 0 after withdraw", got)
	}
}

// TestLGTMWithdrawForeignFails verifies a third party (neither author nor
// LGTM-er) can't withdraw someone else's LGTM. carol is pre-minted in
// TestMain so the server has her on startup.
func TestLGTMWithdrawForeignFails(t *testing.T) {
	t.Parallel()
	repo, _ := buildSingleReviewBranch(t, "feat-foreign", "foreign-withdraw")

	lgtmAs(t, bobToken, repo, "R1")
	if got := activeLGTMCount(t, repo, "R1"); got != 1 {
		t.Fatalf("setup: R1 LGTM count = %d; want 1", got)
	}

	// carol tries to withdraw bob's LGTM.
	status, body := apiCallRaw(t, "POST", carolToken, repoBase(repo)+"/lgtms/withdraw",
		map[string]any{"review_id": "R1"})
	if status < 400 {
		t.Errorf("expected 4xx for foreign withdraw; got %d %s", status, body)
	}
	if got := activeLGTMCount(t, repo, "R1"); got != 1 {
		t.Errorf("R1 LGTM count = %d after foreign withdraw attempt; want 1 (unchanged)", got)
	}
}

// TestSelfLGTMDoesNotCountForSubmit verifies that an author LGTM'ing their own
// review can record the LGTM but submit still fails with no_lgtm.
func TestSelfLGTMDoesNotCountForSubmit(t *testing.T) {
	t.Parallel()
	repo, clone := buildSingleReviewBranchAs(t, "bob", "feat-self", "self-lgtm")

	// Bob (the non-owner author) tries to LGTM his own review.
	status, body := apiCallRaw(t, "POST", bobToken, repoBase(repo)+"/reviews/R1/submit",
		map[string]any{"verdict": "lgtm"})
	if status >= 400 {
		t.Fatalf("self-LGTM POST returned %d %s — server should accept; semantics enforced at submit", status, body)
	}

	out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash")
	if !strings.Contains(out, "no_lgtm") {
		t.Errorf("expected no_lgtm despite self-LGTM; got:\n%s", out)
	}
}

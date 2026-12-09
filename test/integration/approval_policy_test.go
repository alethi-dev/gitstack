//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestSubmitUnderMinLGTMsSaysWhatIsMissing drives the acceptance path through
// the gs CLI: with lgtms(2) in .gitstack/policy.star, a writer's submit with
// one LGTM is refused, and both gs submit and gs stack say what is missing. A
// second LGTM lands it.
func TestSubmitUnderMinLGTMsSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.star": starOf("lgtms(2)"),
	})
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-two-lgtms")
	commitNewFileAs(t, "bob", clone, "a.txt", "a\n", "A")
	mustGSAs(t, "bob", clone, "push")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "two lgtms")
	mustGSAs(t, "bob", clone, "push")

	lgtmAs(t, carolToken, repo, "R1")

	out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash")
	// The refused land still marks R1 ready, so its reviewers hear of it.
	for _, want := range []string{"R1: needs 1 more LGTM (1 of 2)", "no_lgtm", "next: ask a writer or owner to run gs review approve R1",
		"R1 and the reviews below it are now ready for review"} {
		if !strings.Contains(out, want) {
			t.Errorf("gs submit output lacks %q:\n%s", want, out)
		}
	}
	if stack := mustGSAs(t, "bob", clone, "stack"); !strings.Contains(stack, "needs 1 more LGTM (1 of 2)") || strings.Contains(stack, "approved") || strings.Contains(stack, "draft") {
		t.Errorf("gs stack does not say what is missing:\n%s", stack)
	}

	lgtmAs(t, aliceToken, repo, "R1")
	mustGSAs(t, "bob", clone, "submit", "R1", "--squash")
}

// TestSoleOwnerLandsPolicyChange: under OWNERS_BYPASS = False the repo's
// only owner lands their own change to policy.star once a writer approves
// it, with no other owner's LGTM, which no one could give. gs stack tells
// them so; the writer's LGTM the policy asks for still holds.
func TestSoleOwnerLandsPolicyChange(t *testing.T) {
	t.Parallel()
	strict := "OWNERS_BYPASS = False\n\n" + starOf("lgtms(1)")
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": strict})
	mustGitIn(t, clone, "checkout", "-q", "-b", "policy-note")
	writeFile(t, clone, ".gitstack/policy.star", strict+"# one owner\n")
	mustGS(t, clone, "add", ".gitstack/policy.star")
	mustGS(t, clone, "commit", "-m", "policy: note")
	reviewCreate(t, clone, "HEAD~1..HEAD", "policy: note")

	out := mustSubmitFail(t, clone, "R1")
	if !strings.Contains(out, "no_lgtm") || strings.Contains(out, "owners_approval_required") {
		t.Errorf("submit with no LGTM should ask only for the policy's LGTM:\n%s", out)
	}
	lgtmAs(t, carolToken, repo, "R1")
	const hint = "next: gs submit R1  (as the only owner, lands without another owner's LGTM)"
	if stack := mustGS(t, clone, "stack"); !strings.Contains(stack, hint) {
		t.Errorf("gs stack lacks %q:\n%s", hint, stack)
	}
	if stack := mustGSAs(t, "carol", clone, "stack"); strings.Contains(stack, "as the only owner") {
		t.Errorf("a writer's gs stack offers the only owner's land:\n%s", stack)
	}
	mustGS(t, clone, "submit", "R1")
	if got := reviewStatus(t, repo, "R1"); got != "landed" {
		t.Fatalf("R1 status = %q; want landed", got)
	}
}

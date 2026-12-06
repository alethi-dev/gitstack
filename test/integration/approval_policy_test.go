//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestSubmitUnderMinLGTMsSaysWhatIsMissing drives the issue #296
// acceptance path through the gs CLI: with min_lgtms = 2 in
// .gitstack/policy.toml, a writer's submit with one LGTM is refused, and
// both gs submit and gs stack say what is missing. A second LGTM lands it.
func TestSubmitUnderMinLGTMsSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.toml": "[approvals]\nmin_lgtms = 2\n",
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
	for _, want := range []string{"R1: needs 1 more LGTM from a writer or owner (has 1 of 2)", "no_lgtm", "next: ask a writer or owner to run gs review approve R1",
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

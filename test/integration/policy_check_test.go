//go:build integration

package integration_test

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// TestPolicyCheck runs gs policy check on a real clone: the working tree's
// policy.star (uncommitted) runs against each review of the stack and the
// uncovered commit above it, --json prints one document, and a script that
// fails on a review exits 1.
func TestPolicyCheck(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	buildNReviewStack(t, clone, 2)
	// A raw commit stays above the top review (gs commit would extend it).
	writeFile(t, clone, "wip.txt", "wip\n")
	mustGitIn(t, clone, "add", "wip.txt")
	mustGitIn(t, clone, "commit", "-q", "-m", "wip")
	writeFile(t, clone, ".gitstack/policy.star", `
def review(r):
    if r.touches("wip.txt"):
        return [block("not yet")]
    return [lgtms(1, by = HUMANS) if r.agent else lgtms(1)]
`)

	out := mustGS(t, clone, "--plain", "policy", "check", "--agent")
	for _, want := range []string{"R1", "R2", "(uncovered)  wip\n  blocks not yet\n", "  needs  lgtms(1, by = HUMANS)\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	stdout, stderr, err := runGSStreams(homeDir, clone, "policy", "check", "--json")
	if err != nil {
		t.Fatalf("--json: %v\n%s", err, stderr)
	}
	var doc struct {
		Policy  bool `json:"policy"`
		Reviews []struct {
			ReviewID     string `json:"review_id"`
			Requirements []struct {
				Text string `json:"text"`
			} `json:"requirements"`
		} `json:"reviews"`
	}
	decodeOne(t, stdout, &doc)
	if !doc.Policy || len(doc.Reviews) != 3 || doc.Reviews[0].ReviewID == "" || doc.Reviews[2].ReviewID != "" ||
		doc.Reviews[0].Requirements[0].Text != "lgtms(1)" || doc.Reviews[2].Requirements[0].Text != `block("not yet")` {
		t.Fatalf("--json: %s", stdout)
	}

	writeFile(t, clone, ".gitstack/policy.star", "def review(r):\n    return [r.nope]\n")
	out, err = runGS(clone, "policy", "check")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(out, "error  .gitstack/policy.star:2:14: review has no .nope field or method") {
		t.Fatalf("broken script: err %v\n%s", err, out)
	}
}

//go:build integration

package integration_test

import (
	"testing"
)

// Marking a review ready asks the Buildkite builder for the stack's batch
// checks on the ready line's tip, below the stack's head too; Run checks
// then finds them asked for already, and the review lands once the build
// passes.
func TestBuildkiteReadyBuildsTheLinesTip(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, buildkitePolicy)
	connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	commitNewFile(t, clone, "b.txt", "b\n", "add b")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "add a")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add b")
	mustGS(t, clone, "push")

	var caps struct {
		Capabilities struct {
			CanRunChecks bool `json:"can_run_checks"`
		} `json:"capabilities"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &caps)
	if !caps.Capabilities.CanRunChecks {
		t.Fatal("R1, below the stack's head, does not offer Run checks")
	}
	tip := serverReviewTip(t, repo, "R1")
	mustGS(t, clone, "stack", "ready", "R1")
	number := newestBuild(t, tip)
	if b := fakeBuild(t, number); b["commit"] != tip {
		t.Fatalf("build = %v", b)
	}
	var run struct {
		TipSHA         string `json:"tip_sha"`
		AlreadyStarted bool   `json:"already_started"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R1/checks/run", map[string]any{}, &run)
	if run.TipSHA != tip || !run.AlreadyStarted {
		t.Fatalf("run checks = %+v; want already started on %s", run, tip)
	}
	// The lower review lands on its own once its build passes.
	setBuild(t, number, "passed")
	if status, r := landAPI(t, repo, "R1"); status != 200 {
		t.Fatalf("land R1 = %d %+v", status, r)
	}
}

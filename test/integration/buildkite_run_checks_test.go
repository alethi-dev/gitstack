//go:build integration

package integration_test

import (
	"testing"
)

// Run checks on the review page (POST .../checks/run) asks the Buildkite
// integration to build the review's tip, at any review of the stack, and
// the review offers it only while the required check has not reported.
func TestBuildkiteRunChecksBuildsTheTip(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, buildkitePolicy)
	connectBuildkite(t, repo)
	build2ReviewStack := func() {
		mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
		commitNewFile(t, clone, "a.txt", "a\n", "add a")
		commitNewFile(t, clone, "b.txt", "b\n", "add b")
		mustGS(t, clone, "push")
		reviewCreate(t, clone, "HEAD~2..HEAD~1", "add a")
		reviewCreate(t, clone, "HEAD~1..HEAD", "add b")
		mustGS(t, clone, "push")
	}
	build2ReviewStack()

	type caps struct {
		Capabilities struct {
			CanRunChecks bool `json:"can_run_checks"`
		} `json:"capabilities"`
	}
	var before caps
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &before)
	if !before.Capabilities.CanRunChecks {
		t.Fatal("R1, below the stack's head, does not offer Run checks")
	}
	var run struct {
		TipSHA string           `json:"tip_sha"`
		Builds []map[string]any `json:"builds"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R1/checks/run", map[string]any{}, &run)
	if run.TipSHA != serverReviewTip(t, repo, "R1") || len(run.Builds) != 1 || run.Builds[0]["name"] != "ci" {
		t.Fatalf("run checks = %+v", run)
	}
	var after caps
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &after)
	if after.Capabilities.CanRunChecks {
		t.Fatal("R1 still offers Run checks while its build runs")
	}
	// The lower review lands on its own once its build passes.
	setBuild(t, startedBuildFromList(t, run.Builds), "passed")
	if status, r := landAPI(t, repo, "R1"); status != 200 {
		t.Fatalf("land R1 = %d %+v", status, r)
	}
}

func startedBuildFromList(t *testing.T, builds []map[string]any) string {
	t.Helper()
	return startedBuild(t, landRefusal{Error: struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	}{Details: map[string]any{"builds": []any{builds[0]}}}})
}

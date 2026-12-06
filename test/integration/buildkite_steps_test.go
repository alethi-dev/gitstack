//go:build integration

package integration_test

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// A required step check (lint, a keyed step of the sandbox/ci pipeline,
// which a request names by its step key) gates the land on its own. A failed step refuses the land
// without a retry; Rerun sends the check's request again, and the land
// goes through once the new build's step passes.
func TestBuildkiteStepChecksGateTheLand(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(`check("lint")`)})
	connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")

	build := newestBuild(t, landAsksForChecks(t, repo, "R1"))
	setJob := func(key, state string) {
		t.Helper()
		fakeForm(t, "/job", url.Values{"org": {"sandbox"}, "pipeline": {"ci"}, "number": {build}, "key": {key}, "state": {state}})
	}
	// test still runs, but lint is all the policy asks for.
	setJob("lint", "failed")
	if status, r := landAPI(t, repo, "R1"); status != 409 || r.Error.Code != "checks_failed" {
		t.Fatalf("land on a failed step = %d %+v", status, r)
	}
	if jobs := retriedJobs(t, build); jobs != 0 {
		t.Fatalf("the land retried %d jobs by itself", jobs)
	}

	// gs review ci asks for nothing new: lint's request has its answer.
	// Rerun sends lint's request again, a new build of the same commit.
	if status, out := apiCallRaw(t, "POST", aliceToken, repoBase(repo)+"/reviews/R1/ci", map[string]any{}); status != 200 || !strings.Contains(out, `"already_requested":true`) {
		t.Fatalf("gs review ci = %d %s", status, out)
	}
	if status, out := apiCallRaw(t, "POST", aliceToken, repoBase(repo)+"/reviews/R1/checks/lint/rerun", map[string]any{}); status >= 300 {
		t.Fatalf("rerun lint = %d %s", status, out)
	}
	tip := serverReviewTip(t, repo, "R1")
	rebuilt := build
	waitForCondition(t, 45*time.Second, "the rerun's build", func() bool {
		rebuilt = newestBuild(t, tip)
		return rebuilt != build
	})
	if status, r := landAPI(t, repo, "R1"); status != 409 || r.Error.Code != "checks_pending" {
		t.Fatalf("land while the rerun runs = %d %+v", status, r)
	}
	fakeForm(t, "/job", url.Values{"org": {"sandbox"}, "pipeline": {"ci"}, "number": {rebuilt}, "key": {"lint"}, "state": {"passed"}})
	waitForCondition(t, 30*time.Second, "the rerun's pass gates the land", func() bool {
		status, _ := landAPI(t, repo, "R1")
		return status == 200
	})
}

// retriedJobs counts the jobs of build that were retried.
func retriedJobs(t *testing.T, build string) int {
	t.Helper()
	jobs, _ := fakeBuild(t, build)["jobs"].([]any)
	n := 0
	for _, j := range jobs {
		if m, _ := j.(map[string]any); m["retried"] == true {
			n++
		}
	}
	return n
}

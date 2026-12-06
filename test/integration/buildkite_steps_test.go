//go:build integration

package integration_test

import (
	"encoding/json"
	"net/url"
	"testing"
)

// A required step check (lint, a keyed step of the sandbox/ci pipeline,
// which a request names by its step key) gates the land on its own. A failed step refuses the land
// without a retry; gs review ci retries the failed job, and the land goes
// through once the retry passes.
func TestBuildkiteStepChecksGateTheLand(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(`check("lint")`)})
	connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")

	status, r := landAPI(t, repo, "R1")
	if status != 409 || r.Error.Code != "checks_started" {
		t.Fatalf("first land = %d %+v", status, r)
	}
	build := startedBuild(t, r)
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

	// gs review ci retries the failed step.
	status, out := apiCallRaw(t, "POST", aliceToken, repoBase(repo)+"/reviews/R1/ci", map[string]any{})
	var ci struct {
		Builds []struct {
			Name    string `json:"name"`
			Retried bool   `json:"retried"`
		} `json:"builds"`
	}
	_ = json.Unmarshal([]byte(out), &ci)
	if status >= 300 || len(ci.Builds) != 1 || !ci.Builds[0].Retried {
		t.Fatalf("gs review ci = %d %s", status, out)
	}
	if jobs := retriedJobs(t, build); jobs != 1 {
		t.Fatalf("retried jobs = %d, want lint's", jobs)
	}
	if status, r := landAPI(t, repo, "R1"); status != 409 || r.Error.Code != "checks_pending" {
		t.Fatalf("land while the retry runs = %d %+v", status, r)
	}
	setJob("lint", "passed")
	if status, r := landAPI(t, repo, "R1"); status != 200 {
		t.Fatalf("land after the retry passed = %d %+v", status, r)
	}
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

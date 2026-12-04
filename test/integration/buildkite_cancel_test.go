//go:build integration

package integration_test

import (
	"testing"
)

// Cancel checks (POST .../checks/cancel) stops the Buildkite build GitStack
// started for a review's tip: the answer lists it, the build ends
// canceled, the review stops offering the cancel, and Run checks builds
// the tip again.
func TestBuildkiteCancelChecks(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, buildkitePolicy)
	connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")

	type caps struct {
		Capabilities struct {
			CanCancelChecks bool `json:"can_cancel_checks"`
			CanRunChecks    bool `json:"can_run_checks"`
		} `json:"capabilities"`
	}
	var run struct {
		TipSHA string           `json:"tip_sha"`
		Builds []map[string]any `json:"builds"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R1/checks/run", map[string]any{}, &run)
	number := startedBuildFromList(t, run.Builds)
	var before caps
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &before)
	if !before.Capabilities.CanCancelChecks {
		t.Fatal("R1 does not offer Cancel while its build runs")
	}

	var cancel struct {
		TipSHA    string           `json:"tip_sha"`
		Cancelled []map[string]any `json:"cancelled"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R1/checks/cancel", map[string]any{}, &cancel)
	if cancel.TipSHA != run.TipSHA || len(cancel.Cancelled) != 1 {
		t.Fatalf("cancel = %+v", cancel)
	}
	if c := cancel.Cancelled[0]; c["kind"] != "buildkite" || c["external_id"] != number || c["name"] != "ci" || c["status"] != "running" {
		t.Fatalf("cancelled = %v", c)
	}
	if state := fakeBuild(t, number)["state"]; state != "canceled" {
		t.Fatalf("build %s is %v after the cancel, want canceled", number, state)
	}
	var after caps
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &after)
	if after.Capabilities.CanCancelChecks || !after.Capabilities.CanRunChecks {
		t.Fatalf("after the cancel: %+v; want Run checks offered, not Cancel", after.Capabilities)
	}
	// Nothing left to stop: an empty answer.
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R1/checks/cancel", map[string]any{}, &cancel)
	if len(cancel.Cancelled) != 0 {
		t.Fatalf("second cancel = %+v, want nothing stopped", cancel)
	}
	// Run checks builds the tip again.
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R1/checks/run", map[string]any{}, &run)
	if len(run.Builds) != 1 {
		t.Fatalf("run checks after the cancel = %+v", run)
	}
	if state := fakeBuild(t, startedBuildFromList(t, run.Builds))["state"]; state != "running" && state != "scheduled" {
		t.Fatalf("the build after Run checks is %v", state)
	}
}

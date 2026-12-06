//go:build integration

package integration_test

import (
	"testing"
	"time"
)

// Cancel checks (POST .../checks/cancel) stops the Buildkite build GitStack
// asked for on a ready review's tip: the answer lists it, the build ends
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
		TipSHA         string `json:"tip_sha"`
		AlreadyStarted bool   `json:"already_started"`
	}
	tip := serverReviewTip(t, repo, "R1")
	mustGS(t, clone, "stack", "ready")
	number := newestBuild(t, tip)
	waitCancelOffered(t, repo, number)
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
	if cancel.TipSHA != tip || len(cancel.Cancelled) != 1 {
		t.Fatalf("cancel = %+v", cancel)
	}
	if c := cancel.Cancelled[0]; c["kind"] != "buildkite" || c["external_id"] != number || c["name"] != "buildkite" || c["status"] != "running" {
		t.Fatalf("cancelled = %v", c)
	}
	// The delivery job sends the cancel moments after it is asked for.
	for deadline := time.Now().Add(30 * time.Second); fakeBuild(t, number)["state"] != "canceled"; time.Sleep(250 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("build %s is %v after the cancel, want canceled", number, fakeBuild(t, number)["state"])
		}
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
	if run.AlreadyStarted {
		t.Fatalf("run checks after the cancel = %+v", run)
	}
	again := waitNewBuild(t, tip, number)
	if state := fakeBuild(t, again)["state"]; state != "running" && state != "scheduled" {
		t.Fatalf("the build after Run checks is %v", state)
	}
}

// waitCancelOffered waits until R1 offers Cancel checks, and a moment more
// for the delivery that started build number to record it as its run.
func waitCancelOffered(t *testing.T, repo, number string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var caps struct {
			Capabilities struct {
				CanCancelChecks bool `json:"can_cancel_checks"`
			} `json:"capabilities"`
		}
		apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &caps)
		if caps.Capabilities.CanCancelChecks {
			time.Sleep(time.Second)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Cancel never offered for build %s", number)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// waitNewBuild waits for a build of sha newer than number.
func waitNewBuild(t *testing.T, sha, number string) string {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		if n := newestBuild(t, sha); n != number {
			return n
		}
		if time.Now().After(deadline) {
			t.Fatalf("no build of %s after %s", sha, number)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

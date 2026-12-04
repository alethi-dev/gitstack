//go:build integration

package integration_test

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite"
)

// A Buildkite step that fails only while setting up (it exits with
// buildkite.SetupExitCode) counts as no result on main: the watcher
// re-runs it, and when setup keeps failing it only comments, never
// reverts.
func TestBuildkiteSetupFailureNeverReverts(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, buildkitePolicy)
	connectBuildkite(t, repo)

	land := func(file, review string) string {
		t.Helper()
		mustGitIn(t, clone, "fetch", "-q", "origin")
		mustGitIn(t, clone, "checkout", "-q", "-B", "feat-"+file, "origin/main")
		commitNewFile(t, clone, file, file+"\n", "add "+file)
		mustGS(t, clone, "push")
		reviewCreate(t, clone, "HEAD~1..HEAD", "add "+file)
		mustGS(t, clone, "push")
		status, r := landAPI(t, repo, review)
		if status != 409 || r.Error.Code != "checks_started" {
			t.Fatalf("land %s = %d %+v", review, status, r)
		}
		setBuild(t, startedBuild(t, r), "passed")
		if status, r := landAPI(t, repo, review); status != 200 {
			t.Fatalf("land %s after the build = %d %+v\n%s", review, status, r, serverProcess.tail())
		}
		mustGitIn(t, clone, "fetch", "-q", "origin")
		return revParse(t, clone, "origin/main")
	}
	setJob := func(build, key, state string, exit int) {
		t.Helper()
		fakeForm(t, "/job", url.Values{"org": {"sandbox"}, "pipeline": {"ci"}, "number": {build}, "key": {key},
			"state": {state}, "exit_status": {strconv.Itoa(exit)}})
	}

	good := land("good.txt", "R1")
	setBuild(t, strconv.FormatInt(waitForBuild(t, good, "main").Number, 10), "passed")
	top := land("tools.txt", "R2")
	build := strconv.FormatInt(waitForBuild(t, top, "main").Number, 10)
	setJob(build, "test", "passed", 0)
	// The first failure and the three re-runs all fail installing tools.
	for attempt := 0; attempt < 4; attempt++ {
		setJob(build, "lint", "failed", buildkite.SetupExitCode)
		if attempt == 3 {
			break
		}
		want := attempt + 1
		waitForCondition(t, 30*time.Second, "re-run "+strconv.Itoa(want), func() bool { return retriedJobs(t, build) == want })
	}
	waitForCondition(t, 45*time.Second, "the setup comment", func() bool {
		return strings.Contains(apiGet(t, aliceToken, repoBase(repo)+"/reviews/R2", nil, nil), "CI failed while setting up")
	})
	if tip := strings.TrimSpace(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/main")); !strings.HasPrefix(tip, top) {
		t.Fatalf("main moved after a setup failure: %s", tip)
	}
}

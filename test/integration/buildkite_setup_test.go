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

// A Buildkite step push(p) asked for with on_fail = "revert" that fails
// only while setting up (it exits with buildkite.SetupExitCode) counts as
// no result on main: the watcher asks for it again, and when setup keeps
// failing it only comments, never reverts.
func TestBuildkiteSetupFailureNeverReverts(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, pushRevertStar("lint"))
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
		reviewBuildPasses(t, clone, review, status, r)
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
	setBuild(t, pushBuild(t, good, 1), "passed")
	top := land("tools.txt", "R2")
	// The first failure and the three asked again all fail installing
	// tools, each in a new build.
	for attempt := 0; attempt < 4; attempt++ {
		build := pushBuild(t, top, attempt+1)
		setJob(build, "test", "passed", 0)
		setJob(build, "lint", "failed", buildkite.SetupExitCode)
	}
	waitForCondition(t, 45*time.Second, "the setup comment", func() bool {
		return strings.Contains(apiGet(t, aliceToken, repoBase(repo)+"/reviews/R2", nil, nil), "CI failed while setting up")
	})
	if tip := strings.TrimSpace(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/main")); !strings.HasPrefix(tip, top) {
		t.Fatalf("main moved after a setup failure: %s", tip)
	}
}

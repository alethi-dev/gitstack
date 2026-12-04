//go:build integration

package integration_test

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// A land that turns a Buildkite main build red: the watcher retries the
// failed job once, and when the retry fails too, reverts the land.
func TestBuildkiteRedMainIsRetriedThenReverted(t *testing.T) {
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

	good := land("good.txt", "R1")
	setBuild(t, strconv.FormatInt(waitForBuild(t, good, "main").Number, 10), "passed")
	bad := land("bad.txt", "R2")
	mainBuild := strconv.FormatInt(waitForBuild(t, bad, "main").Number, 10)
	setBuild(t, mainBuild, "failed")

	// The watcher retries the failed job in the same build.
	waitForCondition(t, 30*time.Second, "the failed job retried", func() bool {
		jobs, _ := fakeBuild(t, mainBuild)["jobs"].([]any)
		for _, j := range jobs {
			if m, _ := j.(map[string]any); m["retried"] == true {
				return true
			}
		}
		return false
	})
	if tip := strings.TrimSpace(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/main")); !strings.HasPrefix(tip, bad) {
		t.Fatalf("main moved before the failure was confirmed: %s", tip)
	}

	// The retry fails too, and the land before it passed: revert.
	setBuild(t, mainBuild, "failed")
	waitForCondition(t, 45*time.Second, "the revert landed", func() bool {
		tip := strings.TrimSpace(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/main"))
		return tip != "" && !strings.HasPrefix(tip, bad)
	})
	mustGitIn(t, clone, "fetch", "-q", "origin")
	if subject := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%s", "origin/main")); !strings.HasPrefix(subject, "Revert") {
		t.Fatalf("main's new tip is %q; want the revert", subject)
	}
}

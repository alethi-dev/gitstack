//go:build integration

package integration_test

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A land cancels the main builds of older main tips that still run, and
// never one auto-revert needs: the build it is retrying (a land while it
// retries), and the build of its revert. The commit whose build was
// cancelled reads no result, and the watcher's search builds it again when
// it needs it.
func TestBuildkiteSupersededMainBuilds(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, buildkitePolicy)
	connectBuildkite(t, repo)
	createdRe := regexp.MustCompile(`created (R[0-9]+)`)

	// land lands a review adding file, once its review build passes, and
	// returns main's new tip and the number of its main build.
	land := func(file string) (string, string) {
		t.Helper()
		mustGitIn(t, clone, "fetch", "-q", "origin")
		mustGitIn(t, clone, "checkout", "-q", "-B", "feat-"+file, "origin/main")
		commitNewFile(t, clone, file, file+"\n", "add "+file)
		mustGS(t, clone, "push")
		m := createdRe.FindStringSubmatch(mustGS(t, clone, "review", "create", "HEAD~1..HEAD", "-t", "add "+file))
		if m == nil {
			t.Fatalf("no review created for %s", file)
		}
		mustGS(t, clone, "push")
		status, r := landAPI(t, repo, m[1])
		if status != 409 || r.Error.Code != "checks_started" {
			t.Fatalf("land %s = %d %+v", m[1], status, r)
		}
		setBuild(t, startedBuild(t, r), "passed")
		if status, r := landAPI(t, repo, m[1]); status != 200 {
			t.Fatalf("land %s after the build = %d %+v\n%s", m[1], status, r, serverProcess.tail())
		}
		mustGitIn(t, clone, "fetch", "-q", "origin")
		tip := revParse(t, clone, "origin/main")
		return tip, strconv.FormatInt(waitForBuild(t, tip, "main").Number, 10)
	}
	state := func(number string) string {
		s, _ := fakeBuild(t, number)["state"].(string)
		return s
	}
	waitState := func(number, want string) {
		t.Helper()
		waitForCondition(t, 30*time.Second, "build "+number+" "+want, func() bool { return state(number) == want })
	}
	// stays checks that build number is not cancelled over a few seconds.
	stays := func(number, why string) {
		t.Helper()
		for i := 0; i < 6; i++ {
			if s := state(number); s == "canceled" {
				t.Fatalf("build %s was cancelled; it is %s", number, why)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	retried := func(number string) func() bool {
		return func() bool {
			jobs, _ := fakeBuild(t, number)["jobs"].([]any)
			for _, j := range jobs {
				if m, _ := j.(map[string]any); m["retried"] == true {
					return true
				}
			}
			return false
		}
	}

	// A newer land cancels the older main build still running.
	good, goodBuild := land("good.txt")
	bad, badBuild := land("bad.txt")
	waitState(goodBuild, "canceled")

	// bad's build fails; the watcher retries its failed job. A land while
	// it retries leaves that build running.
	setBuild(t, badBuild, "failed")
	waitForCondition(t, 30*time.Second, "the failed job retried", retried(badBuild))
	_, thirdBuild := land("third.txt")
	stays(badBuild, "the build auto-revert is retrying")
	if s := state(badBuild); s != "running" {
		t.Fatalf("the retried build is %s, want running", s)
	}

	// The retry fails too. The commit below bad has no result (its build
	// was cancelled), so the search builds it again; it passes, and bad is
	// reverted.
	setBuild(t, badBuild, "failed")
	var rebuilt string
	waitForCondition(t, 45*time.Second, "the base built again", func() bool {
		for _, b := range listBuilds(t, good) {
			if n := strconv.FormatInt(b.Number, 10); n != goodBuild && b.MetaData["gitstack_event"] == "main" {
				rebuilt = n
				return true
			}
		}
		return false
	})
	setBuild(t, rebuilt, "passed")
	waitForCondition(t, 45*time.Second, "the revert landed", func() bool {
		mustGitIn(t, clone, "fetch", "-q", "origin")
		subject := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%s", "origin/main"))
		return strings.HasPrefix(subject, "Revert")
	})
	revert := revParse(t, clone, "origin/main")
	if revert == bad {
		t.Fatal("main did not move")
	}
	revertBuild := strconv.FormatInt(waitForBuild(t, revert, "main").Number, 10)
	// The revert's main build supersedes third's.
	waitState(thirdBuild, "canceled")

	// A land after the revert leaves the revert's build running.
	land("fourth.txt")
	stays(revertBuild, "the build of auto-revert's revert")
}

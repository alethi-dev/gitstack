//go:build integration

package integration_test

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// A land cancels the push(p) builds of older main tips that still run,
// and never one auto-revert needs: the build it asked for again (a land
// while it waits on it), and the build of its revert. The commit whose
// build was cancelled reads no result, and the watcher's search asks for
// it again when it needs it.
func TestBuildkiteSupersededMainBuilds(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, pushRevertStar("ci"))
	connectBuildkite(t, repo)
	createdRe := regexp.MustCompile(`created (R[0-9]+)`)

	// land lands a review adding file, once its review build passes, and
	// returns main's new tip and the number of its push(p) build.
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
		reviewBuildPasses(t, clone, m[1], status, r)
		if status, r := landAPI(t, repo, m[1]); status != 200 {
			t.Fatalf("land %s after the build = %d %+v\n%s", m[1], status, r, serverProcess.tail())
		}
		mustGitIn(t, clone, "fetch", "-q", "origin")
		tip := revParse(t, clone, "origin/main")
		return tip, pushBuild(t, tip, 1)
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
	// A newer land cancels the older main build still running.
	good, goodBuild := land("good.txt")
	bad, badBuild := land("bad.txt")
	waitState(goodBuild, "canceled")

	// bad's build fails; the watcher asks for it again. A land while it
	// waits leaves that build running.
	setBuild(t, badBuild, "failed")
	badAgain := pushBuild(t, bad, 2)
	_, thirdBuild := land("third.txt")
	stays(badAgain, "the build auto-revert asked for again")
	if s := state(badAgain); s != "scheduled" && s != "running" {
		t.Fatalf("the build asked for again is %s, want it still going", s)
	}

	// It fails too. The commit below bad has no result (its build was
	// cancelled), so the search asks for it again; it passes, and bad is
	// reverted.
	setBuild(t, badAgain, "failed")
	rebuilt := pushBuild(t, good, 2)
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
	revertBuild := pushBuild(t, revert, 1)
	// The revert's push(p) build supersedes third's.
	waitState(thirdBuild, "canceled")

	// A land after the revert leaves the revert's build running.
	land("fourth.txt")
	stays(revertBuild, "the build of auto-revert's revert")
}

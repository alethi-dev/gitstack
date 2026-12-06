//go:build integration

package integration_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pushRevertStar is a policy.star whose push(p) asks the repo's one
// builder for check on main with on_fail = "revert"; reviews are held to
// ci, from the repo's only builder.
func pushRevertStar(check string) map[string]string {
	return map[string]string{".gitstack/policy.star": starOf(`check("ci")`) +
		"\ndef push(p):\n    if p.kind == \"base\":\n        return [check(\"" + check + "\", on_fail = \"revert\")]\n    return []\n"}
}

// pushBuild waits until the stand-in has n builds of sha that push(p)
// requested on main (the land's own, then one per time auto-revert asked
// again) and answers the newest one's number.
func pushBuild(t *testing.T, sha string, n int) string {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		var nums []int64
		for _, b := range listBuilds(t, sha) {
			if b.MetaData["gitstack_request"] != "" && b.MetaData["gitstack_ref"] == "refs/heads/main" {
				nums = append(nums, b.Number)
			}
		}
		if len(nums) >= n {
			return strconv.FormatInt(slices.Max(nums), 10)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d push builds of %s, want %d\n%s", len(nums), sha, n, serverProcess.tail())
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// reviewBuildPasses passes the build of review's tip (the clone's HEAD)
// after a land the checks refused: the build the land started
// (checks_started), or the one the ready line already asked for
// (checks_pending).
func reviewBuildPasses(t *testing.T, clone, review string, status int, r landRefusal) {
	t.Helper()
	switch {
	case status == 409 && r.Error.Code == "checks_started":
		setBuild(t, startedBuild(t, r), "passed")
	case status == 409 && r.Error.Code == "checks_pending":
		setBuild(t, newestBuild(t, revParse(t, clone, "HEAD")), "passed")
	default:
		t.Fatalf("land %s = %d %+v", review, status, r)
	}
}

// A land that turns its push(p) build red: the watcher asks for the check
// again once (a new build), and when that fails too, reverts the land.
func TestBuildkiteRedMainIsRetriedThenReverted(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, pushRevertStar("ci"))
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

	good := land("good.txt", "R1")
	setBuild(t, pushBuild(t, good, 1), "passed")
	bad := land("bad.txt", "R2")
	setBuild(t, pushBuild(t, bad, 1), "failed")

	// The watcher asks for ci again: a second build of the land.
	again := pushBuild(t, bad, 2)
	if tip := strings.TrimSpace(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/main")); !strings.HasPrefix(tip, bad) {
		t.Fatalf("main moved before the failure was confirmed: %s", tip)
	}

	// That fails too, and the land before it passed: revert.
	setBuild(t, again, "failed")
	waitForCondition(t, 45*time.Second, "the revert landed", func() bool {
		tip := strings.TrimSpace(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/main"))
		return tip != "" && !strings.HasPrefix(tip, bad)
	})
	mustGitIn(t, clone, "fetch", "-q", "origin")
	if subject := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%s", "origin/main")); !strings.HasPrefix(subject, "Revert") {
		t.Fatalf("main's new tip is %q; want the revert", subject)
	}
}

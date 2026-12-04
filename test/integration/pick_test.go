//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestPickMidStackThenPush: gs pick at a lower review inserts the commit
// into that review with its original author, restacks the reviews above,
// and the push that follows extends the review and rebases the ones above.
func TestPickMidStackThenPush(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	mustGitIn(t, clone, "checkout", "-q", "-b", "other", "main")
	writeFile(t, clone, "fix.txt", "fix\n")
	mustGitIn(t, clone, "add", "fix.txt")
	mustGitIn(t, clone, "-c", "user.name=Fix Author", "-c", "user.email=fix@example.com", "commit", "-q", "-m", "fix: from another branch")
	fix := revParse(t, clone, "HEAD")
	mustGitIn(t, clone, "checkout", "-q", "feat")

	mustGS(t, clone, "checkout", "R1")
	out := mustGS(t, clone, "pick", "-x", fix)
	if !strings.Contains(out, "picked "+fix[:7]) {
		t.Fatalf("gs pick output:\n%s", out)
	}
	r1 := reviewTip(t, clone, "R1")
	if got := revParse(t, clone, "HEAD"); got != r1 {
		t.Fatalf("HEAD %s; want R1's new tip %s", got, r1)
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%an|%B", r1)); got != "Fix Author|fix: from another branch\n\n(cherry picked from commit "+fix+")" {
		t.Fatalf("picked commit = %q", got)
	}
	if got := revParse(t, clone, reviewTip(t, clone, "R2")+"~1"); got != r1 {
		t.Fatalf("R2 not restacked onto the pick")
	}
	if got := reviewTip(t, clone, "R3"); got != revParse(t, clone, "refs/heads/feat") {
		t.Fatalf("R3 tip %s != branch tip", got)
	}
	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("gs push after gs pick:\n%s", out)
	}
	if !strings.Contains(out, "R1 patchset 2 (extended") {
		t.Errorf("want R1 extended; got:\n%s", out)
	}

}

//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// remoteBranchTip reads the server's refs/heads/<branch> through the clone's
// origin.
func remoteBranchTip(t *testing.T, clone, branch string) string {
	t.Helper()
	out := strings.Fields(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/"+branch))
	if len(out) == 0 {
		t.Fatalf("origin has no refs/heads/%s", branch)
	}
	return out[0]
}

// TestPushAfterPartialLandRecordsNoPatchset pins the partial-land
// recovery-push symptom: after `gs submit r1` restacks R2 and R3 onto the new
// main, the author's next plain `gs push` must record nothing. The server
// used to keep its pre-land manifest, so that push classified R2 (the new
// bottom) against its pre-land tip and base, recorded a "revised" patchset
// with the same tip as its land restack, and withdrew R2's LGTM.
func TestPushAfterPartialLandRecordsNoPatchset(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildNReviewStack(t, clone, 3)
	for _, id := range []string{"R1", "R2", "R3"} {
		lgtmAs(t, bobToken, repo, id)
	}

	if out, err := runGS(clone, "submit", "R1", "--squash"); err != nil {
		t.Fatalf("submit R1: %v\n%s", err, out)
	}
	before := map[string]int{}
	for _, id := range []string{"R2", "R3"} {
		before[id] = len(serverPatchsets(t, repo, id))
	}
	if n := activeLGTMCount(t, repo, "R2"); n != 1 {
		t.Fatalf("R2 active LGTMs after the land = %d; want 1 (the land restack keeps it)", n)
	}

	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push after partial land: %v\n%s", err, out)
	}
	for _, id := range []string{"R2", "R3"} {
		if got := serverPatchsets(t, repo, id); len(got) != before[id] {
			t.Errorf("%s patchsets %d -> %d after a no-change push (latest %+v)\n%s",
				id, before[id], len(got), got[len(got)-1], out)
		}
	}
	if n := activeLGTMCount(t, repo, "R2"); n != 1 {
		t.Errorf("R2 active LGTMs after the push = %d; want 1", n)
	}
}

// TestAbandonTopAfterPartialLandCLI pins the partial-land abandon symptom end
// to end: straight after `gs submit r1`, abandoning the new top succeeds (it
// was refused branch_ref_diverged, with advice that could not fix it) and the
// server branch drops to R2's land-restacked tip.
func TestAbandonTopAfterPartialLandCLI(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	branch := buildNReviewStack(t, clone, 3)
	lgtmAs(t, bobToken, repo, "R1")

	if out, err := runGS(clone, "submit", "R1", "--squash"); err != nil {
		t.Fatalf("submit R1: %v\n%s", err, out)
	}
	r2 := serverPatchsets(t, repo, "R2")
	if out, err := runGS(clone, "review", "abandon", "R3", "--reason", "scrap top"); err != nil {
		t.Fatalf("abandon R3 after partial land: %v\n%s", err, out)
	}
	if got := reviewStatus(t, repo, "R3"); got != "abandoned" {
		t.Errorf("R3 status = %q; want abandoned", got)
	}
	if got := serverPatchsets(t, repo, "R2"); len(got) != len(r2) {
		t.Errorf("R2 patchsets %d -> %d after abandoning the top", len(r2), len(got))
	}
	want := serverReviewTip(t, repo, "R2")
	if got := remoteBranchTip(t, clone, branch); got != want {
		t.Errorf("server %s = %s; want R2's land-restacked tip %s", branch, got, want)
	}
}

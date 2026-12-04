//go:build integration

package integration_test

import (
	"testing"
	"time"
)

// automergeState is the branch manifest's automerge_state.
type automergeState struct {
	Enabled      bool              `json:"enabled"`
	ExpectedTips map[string]string `json:"expected_tips"`
	Disarmed     *struct {
		Code        string `json:"code"`
		ReviewID    string `json:"review_id"`
		ExpectedTip string `json:"expected_tip"`
		Tip         string `json:"tip"`
		Cause       string `json:"cause"`
	} `json:"disarmed"`
}

func branchAutomerge(t *testing.T, repo, branch string) (bool, automergeState) {
	t.Helper()
	var out struct {
		Automerge      bool           `json:"automerge"`
		AutomergeState automergeState `json:"automerge_state"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/branches/"+branch+"/manifest", nil, &out)
	return out.Automerge, out.AutomergeState
}

// serverTips reads each review's latest tip from the server.
func serverTips(t *testing.T, repo string, ids ...string) map[string]string {
	t.Helper()
	tips := map[string]string{}
	for _, id := range ids {
		var out struct {
			Patchsets []struct {
				TipSHA string `json:"tip_sha"`
			} `json:"patchsets"`
		}
		apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+id, nil, &out)
		tips[id] = out.Patchsets[len(out.Patchsets)-1].TipSHA
	}
	return tips
}

// twoReviewStack pushes a two-review stack on feat in a repo whose policy
// needs one LGTM, so automerge waits until bob approves.
func twoReviewStack(t *testing.T) (repo, clone string) {
	t.Helper()
	repo, clone = newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.toml": "[approvals]\nmin_lgtms = 1\n",
	})
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	mustGS(t, clone, "review", "create", "HEAD~2..HEAD~1", "-t", "A")
	mustGS(t, clone, "review", "create", "-t", "B")
	return repo, clone
}

// Automerge pinned to the tips the user saw lands the stack at those tips
// once it is approved.
func TestPinnedAutomergeLandsAtNamedTips(t *testing.T) {
	t.Parallel()
	repo, _ := twoReviewStack(t)
	tips := serverTips(t, repo, "R1", "R2")
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R2/automerge",
		map[string]any{"enabled": true, "expected_tips": tips}, nil)
	on, st := branchAutomerge(t, repo, "feat")
	if !on || !st.Enabled || st.ExpectedTips["R1"] != tips["R1"] || st.ExpectedTips["R2"] != tips["R2"] || st.Disarmed != nil {
		t.Fatalf("manifest automerge = %t %+v; want on, pinned to %v", on, st, tips)
	}

	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")
	waitForCondition(t, 20*time.Second, "automerge to land the stack", func() bool {
		return reviewStatus(t, repo, "R2") == "landed"
	})
	var r2 struct {
		LandedCommitSHA string `json:"landed_commit_sha"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R2", nil, &r2)
	if got := serverTips(t, repo, "R2")["R2"]; got != tips["R2"] || r2.LandedCommitSHA == "" {
		t.Fatalf("R2 landed from %s (landed commit %q); want the pinned %s", got, r2.LandedCommitSHA, tips["R2"])
	}
}

// A push that moves a pinned tip turns automerge off and says why; so does
// one that adds a review after it was pinned again. Neither stack lands.
func TestPinnedAutomergeDisarmsOnPush(t *testing.T) {
	t.Parallel()
	repo, clone := twoReviewStack(t)
	tips := serverTips(t, repo, "R1", "R2")
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R2/automerge",
		map[string]any{"enabled": true, "expected_tips": tips}, nil)

	writeFile(t, clone, "b.txt", "b, changed after the pin\n")
	mustGS(t, clone, "add", "b.txt")
	mustGS(t, clone, "amend", "--no-edit")
	mustGS(t, clone, "push")
	moved := serverTips(t, repo, "R2")["R2"]
	if moved == tips["R2"] {
		t.Fatal("the amend did not move R2")
	}
	on, st := branchAutomerge(t, repo, "feat")
	if on || st.Enabled || st.Disarmed == nil || st.Disarmed.Code != "tip_moved" || st.Disarmed.ReviewID != "R2" ||
		st.Disarmed.ExpectedTip != tips["R2"] || st.Disarmed.Tip != moved || st.Disarmed.Cause != "push" {
		t.Fatalf("after the push: automerge %t %+v (%+v); want off, R2 tip_moved by a push", on, st, st.Disarmed)
	}
	var detail struct {
		Automerge *automergeState `json:"automerge"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &detail)
	if detail.Automerge == nil || detail.Automerge.Enabled || detail.Automerge.Disarmed == nil || detail.Automerge.Disarmed.ReviewID != "R2" {
		t.Fatalf("review detail automerge = %+v", detail.Automerge)
	}

	// Pinned again at the new tips, then a review joins the stack.
	tips = serverTips(t, repo, "R1", "R2")
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R2/automerge",
		map[string]any{"enabled": true, "expected_tips": tips}, nil)
	writeFile(t, clone, "c.txt", "c\n")
	mustGS(t, clone, "add", "c.txt")
	mustGS(t, clone, "commit", "-m", "C", "--review", "-t", "C")
	on, st = branchAutomerge(t, repo, "feat")
	if on || st.Disarmed == nil || st.Disarmed.Code != "review_added" || st.Disarmed.ReviewID != "R3" {
		t.Fatalf("after R3 joined: automerge %t %+v (%+v); want off, review_added R3", on, st, st.Disarmed)
	}
	// Approved now, but off: nothing lands.
	for _, id := range []string{"R1", "R2", "R3"} {
		lgtmAs(t, bobToken, repo, id)
	}
	time.Sleep(2 * time.Second)
	if got := reviewStatus(t, repo, "R1"); got != "open" {
		t.Fatalf("R1 is %s; a disarmed automerge must not land it", got)
	}
}

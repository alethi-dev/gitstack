package httpapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// seedLandStack builds main at base plus an open two-review stack on feat
// (R1 at c1, R2 at c2) with the branch on c2.
func seedLandStack(t *testing.T, bare string) (base, c1, c2 string) {
	t.Helper()
	base = commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	c1 = commitFile(t, bare, base, "a.txt", "a\n")
	c2 = commitFile(t, bare, c1, "b.txt", "b\n")
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, c1),
		openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, c1, c2),
	} {
		if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
			t.Fatal(err)
		}
	}
	mustUpdateRef(t, bare, "refs/heads/feat", c2)
	return base, c1, c2
}

func latestTip(t *testing.T, bare, id string) string {
	t.Helper()
	r, _, err := storetest.LoadReview(context.Background(), bare, id)
	if err != nil {
		t.Fatal(err)
	}
	return r.Patchsets[len(r.Patchsets)-1].TipSHA
}

// TestPartialLandMovesBranchToRestackedTop pins the partial-land fix: landing
// the bottom review rebases the one above it onto the new main, and the
// branch (plus its GitHub mirror) must follow, or CI never runs on the
// rebased top and its review reads "checks not reported".
func TestPartialLandMovesBranchToRestackedTop(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, _, c2 := seedLandStack(t, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("land status %d", res.StatusCode)
	}
	newTop := latestTip(t, bare, "R2")
	if newTop == c2 {
		t.Fatal("R2 was not restacked")
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != newTop {
		t.Errorf("feat = %s; want the restacked R2 tip %s", got, newTop)
	}
	waitMirrorRef(t, target, "refs/heads/feat", newTop)
}

// TestLandHealsBranchLeftByOlderLand: a stack an older server left on its
// pre-land commit (records on the rebased tip, branch on the old one) is
// moved onto the rebased tip before the next land plans.
func TestLandHealsBranchLeftByOlderLand(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, c1, _ := seedLandStack(t, bare)
	// The shape an older land left: R2 alone and open, its latest patchset the
	// land's rebase onto main, the branch still on the pre-land tip c1.
	rebased := commitFile(t, bare, base, "a.txt", "rebased\n")
	for _, id := range []string{"R1", "R2"} {
		if err := storetest.Mutate(context.Background(), bare, id, func(r *store.Review) error {
			if r.ReviewID == "R1" {
				r.Status = store.StatusAbandoned
				return nil
			}
			r.PositionInStack = 1
			r.Patchsets = append(r.Patchsets, store.Patchset{
				Num: 2, Kind: store.PatchsetKindRebase, TipSHA: rebased,
				TipTreeSHA: mustRevParse(t, bare, rebased+"^{tree}"), OldTipSHA: c1,
				BranchPushID: landing.LandRestackPushID("R2"), PushedByULID: "server",
			})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	mustUpdateRef(t, bare, "refs/heads/feat", c1)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/land", `{}`)
	res.Body.Close()
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != rebased {
		t.Errorf("feat = %s; want healed onto the rebased tip %s (land status %d)", got, rebased, res.StatusCode)
	}
}

// TestPartialLandLeavesBranchWithNewerCommits: commits pushed above the top
// review (uncovered work) mean the branch is no longer the tip the land
// replaced, so it must not be moved.
func TestPartialLandLeavesBranchWithNewerCommits(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, _, c2 := seedLandStack(t, bare)
	uncovered := commitFile(t, bare, c2, "c.txt", "c\n")
	mustUpdateRef(t, bare, "refs/heads/feat", uncovered)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("land status %d", res.StatusCode)
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != uncovered {
		t.Errorf("feat = %s; want it left on the uncovered commit %s", got, uncovered)
	}
}

// A web land that takes the whole stack with delete_branch deletes the
// branch here and on the GitHub mirror, and says so in the response.
func TestLandDeleteBranchDeletesItOnTheMirror(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, _, c2 := seedLandStack(t, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/land", `{"delete_branch":true}`)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("land status %d", res.StatusCode)
	}
	var body struct {
		BranchDeleted *bool  `json:"branch_deleted"`
		BranchKept    string `json:"branch_kept"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.BranchDeleted == nil || !*body.BranchDeleted || body.BranchKept != "" {
		t.Fatalf("branch_deleted %v branch_kept %q; want deleted", body.BranchDeleted, body.BranchKept)
	}
	if err := newGitCmd(bare, "rev-parse", "--verify", "--quiet", "refs/heads/feat").Run(); err == nil {
		t.Error("refs/heads/feat still on GitStack")
	}
	deadline := time.Now().Add(10 * time.Second)
	for newGitCmd(target, "rev-parse", "--verify", "--quiet", "refs/heads/feat").Run() == nil {
		if time.Now().After(deadline) {
			t.Fatal("refs/heads/feat still on the mirror")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

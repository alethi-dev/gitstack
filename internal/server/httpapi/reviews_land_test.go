package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestReviewsLandRequiresLGTMForWriter(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	ts, srv := newServerWithUsers(t, []users.User{alice, bob})
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", bob.ULID)
	bare := registeredBare(t, srv, "alice", "demo")
	// Seed: real base on main + a real-tip review patchset, but no LGTMs. With
	// real git objects the engine reaches the no_lgtm guard (409). (The old
	// fixture used placeholder SHAs that the atomic engine's ancestry check
	// could not resolve.) The default landing policy needs no LGTM, so the
	// base pins min_lgtms = 1.
	base := commitFile(t, bare, "", "m.txt", "m\n")
	base = commitGitstackFile(t, bare, base, "policy.toml", "[approvals]\nmin_lgtms = 1\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFile(t, bare, base, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = bob.ULID
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/land", `{}`, bobToken)
	if res.StatusCode != 409 {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestRepoOwnerCanLandWithoutLGTM(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	ts, srv := newServerWithUsers(t, []users.User{alice, bob})
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", bob.ULID)
	bare := registeredBare(t, srv, "alice", "demo")

	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFile(t, bare, base, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = bob.ULID
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}

	res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/land", `{}`, aliceToken)
	if res.StatusCode != 200 {
		t.Errorf("status %d, want 200", res.StatusCode)
	}
}

// TestReviewsLandRejectsDependencyNotLanded: two open reviews sharing a stack
// slot leave the order unknown, so landing refuses. (A gap below, from landed
// or abandoned reviews, is healed at land time instead.)
func TestReviewsLandRejectsDependencyNotLanded(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	for _, id := range []string{"R1", "R2"} {
		if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
			ReviewID: id, Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
			PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
			CreatedAt: "2026-05-17T10:00:00Z",
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/land", `{}`)
	if res.StatusCode != 409 {
		t.Fatalf("status %d; want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != "dependency_not_landed" {
		t.Errorf("code %q; want dependency_not_landed", code)
	}
}

func TestReviewsLandStackEmpty(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/land_stack", `{"branch":"x"}`)
	if res.StatusCode != 200 {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestReviewsLandRejectsAlreadyLanded(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	r := openReviewWithPatchset("R1", "feat", 1, "", fakeSHA("R1"))
	r.Status = store.StatusLanded
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	if res.StatusCode != 409 {
		t.Fatalf("landing an already-landed review should be 409 not_open, got %d", res.StatusCode)
	}
	if code := errCode(t, res); code != "not_open" {
		t.Errorf("code %q; want not_open", code)
	}
}

func TestReviewsLandUnknownReview(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R99/land", `{}`)
	if res.StatusCode != 404 {
		t.Errorf("status %d", res.StatusCode)
	}
}

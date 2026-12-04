package httpapi

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// newReadOnlyLandTestServer seeds alice (repo owner) + bob (writer) + an
// admin, with alice's namespace holding poolBytes of storage (over
// plans.For(TierFree).MaxStorageBytes freezes it), wires enforcement + the
// resolver, and creates a real "alice/demo" bare repo plus an open review bob
// authored, so alice (the owner) can land it without an LGTM (mirrors
// TestRepoOwnerCanLandWithoutLGTM) once past the read-only gate.
//
// The fixture seeds STORAGE rather than the extra repos it used to, because
// since #223 a repo-count overage no longer freezes anything and would leave
// this test asserting a 402 that could never happen.
func newReadOnlyLandTestServer(t *testing.T, poolBytes int64) (*Server, *httptest.Server) {
	t.Helper()
	alice := aliceUser()
	bob := bobUser()
	admin := adminUser()
	repos := []registry.Repo{{
		ID:        repotest.ID("alice", "demo"),
		Namespace: "alice", Name: "demo", OwnerULID: alice.ULID,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate,
	}}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob, admin}, repos)
	enforcePlans(t, srv)

	bare := registeredBare(t, srv, "alice", "demo")
	if err := repotest.Create(srv.cfg.RepoRoot, "alice", "demo"); err != nil {
		t.Fatalf("create demo bare repo: %v", err)
	}
	if poolBytes > 0 {
		seedSparseBytes(t, bare, poolBytes)
		noteStorageWrite(t, srv, "alice", "demo")
	}
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFile(t, bare, base, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = bob.ULID
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	return srv, ts
}

// TestReviewsLandBlockedWhenNamespaceReadOnly pins the land gate (#184): a
// namespace over its storage pool gets a 402 plan_required for the repo
// owner, before the land engine touches the repo.
func TestReviewsLandBlockedWhenNamespaceReadOnly(t *testing.T) {
	t.Parallel()
	_, ts := newReadOnlyLandTestServer(t, overPoolBytes)
	res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/land", `{}`, aliceToken)
	if res.StatusCode != 402 {
		t.Fatalf("status = %d; want 402", res.StatusCode)
	}
	body := readJSON(t, res)
	errBody, _ := body["error"].(map[string]any)
	if errBody["code"] != "plan_required" {
		t.Errorf("error.code = %v; want plan_required", errBody["code"])
	}
}

// TestReviewsLandAdminBypassesReadOnlyNamespace: a site admin lands
// successfully despite the namespace being over its storage pool.
func TestReviewsLandAdminBypassesReadOnlyNamespace(t *testing.T) {
	t.Parallel()
	_, ts := newReadOnlyLandTestServer(t, overPoolBytes)
	res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/land", `{}`, adminToken)
	if res.StatusCode != 200 {
		t.Fatalf("status = %d; want 200 (site admin bypasses the read-only gate)", res.StatusCode)
	}
}

// TestReviewsLandUnderQuotaAllowed: sanity check that the new gate doesn't
// fire when the namespace is comfortably under its cap.
func TestReviewsLandUnderQuotaAllowed(t *testing.T) {
	t.Parallel()
	_, ts := newReadOnlyLandTestServer(t, comfortablyUnder)
	res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/land", `{}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("status = %d; want 200 (under quota, writable)", res.StatusCode)
	}
}

package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/reposizes"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// reportedSize is ns/name's row in the sizes table.
func reportedSize(t *testing.T, srv *Server, ns, name string) (int64, bool) {
	t.Helper()
	n, ok, err := srv.sizeReports.RepoSize(context.Background(), ns, name)
	if err != nil {
		t.Fatal(err)
	}
	return n, ok
}

// The startup backfill reports every registered repo the git side never
// reported, at the walk's number, and leaves the rest alone.
func TestSizeBackfillReportsUnreportedRepos(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, _ := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.WithRepoSizes(reposizes.New(srv.sqlDB))
	for _, name := range []string{"old", "older"} {
		if err := repotest.CreateWithOptions(srv.cfg.RepoRoot, "alice", name, repo.CreateOptions{Seed: true}); err != nil {
			t.Fatal(err)
		}
		if err := srv.repos.Create(context.Background(), registry.Repo{ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
			t.Fatal(err)
		}
	}
	seedSparseBytes(t, registeredBare(t, srv, "alice", "older"), 5<<20)

	if n := srv.backfillSizes(context.Background()); n != 2 {
		t.Fatalf("backfill reported %d repos; want 2", n)
	}
	for _, name := range []string{"old", "older"} {
		want := freshRepoBytes(t, srv, "alice", name)
		if got, ok := reportedSize(t, srv, "alice", name); !ok || got != want {
			t.Errorf("%s: reported %d, %v; want %d", name, got, ok, want)
		}
	}
	if n := srv.backfillSizes(context.Background()); n != 0 {
		t.Errorf("second backfill reported %d repos; want 0", n)
	}
}

// The admin remeasure repairs a report that went stale behind the git
// side's back.
func TestAdminRepoRemeasure(t *testing.T) {
	t.Parallel()
	alice, admin := aliceUser(), adminUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, admin}, nil)
	srv.WithRepoSizes(reposizes.New(srv.sqlDB))
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"demo"}`, aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("create = %d", res.StatusCode)
	}
	bare := registeredBare(t, srv, "alice", "demo")
	if got, ok := reportedSize(t, srv, "alice", "demo"); !ok || got != freshRepoBytes(t, srv, "alice", "demo") {
		t.Fatalf("after create: reported %d, %v; want %d", got, ok, freshRepoBytes(t, srv, "alice", "demo"))
	}
	seedSparseBytes(t, bare, 7<<20)

	res = doAuthPOST(t, ts, "/api/v1/admin/repos/alice/demo/remeasure", ``, aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("non-admin remeasure = %d; want 403", res.StatusCode)
	}
	res = doAuthPOST(t, ts, "/api/v1/admin/repos/alice/demo/remeasure", ``, adminToken)
	body := readJSON(t, res)
	want := freshRepoBytes(t, srv, "alice", "demo")
	if res.StatusCode != http.StatusOK || body["bytes"] != float64(want) {
		t.Fatalf("remeasure = %d %v; want 200 with %d bytes", res.StatusCode, body, want)
	}
	if got, _ := reportedSize(t, srv, "alice", "demo"); got != want {
		t.Errorf("reported %d after remeasure; want %d", got, want)
	}
	res = doAuthPOST(t, ts, "/api/v1/admin/repos/alice/nope/remeasure", ``, adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("remeasure of an unknown repo = %d; want 404", res.StatusCode)
	}
}

// The gates read the report, not the disk: bytes written behind the git
// side's back stay invisible until a remeasure, and a push's report is
// seen by the next admission. (This is the one way a reported size can
// differ from a walk, and only for writes no git-side operation made.)
func TestGatesReadTheReportedSize(t *testing.T) {
	t.Parallel()
	srv, _, bare := storageQuotaServer(t, plans.TierFree, comfortablyUnder, registry.VisibilityPrivate)
	ctx := context.Background()
	reported, ok := reportedSize(t, srv, "alice", "demo")
	if !ok {
		t.Fatal("fixture repo has no report")
	}
	seedSparseBytes(t, bare, overPoolBytes)
	srv.storageCounter().Invalidate("alice", "demo")
	if got := srv.NamespaceStorageBytes(ctx, "alice"); got != reported {
		t.Errorf("pool = %d; want the reported %d until a remeasure", got, reported)
	}
	if srv.namespaceReadOnlyReason(ctx, "alice") != nil {
		t.Error("namespace froze on bytes no report has seen")
	}
	noteStorageWrite(t, srv, "alice", "demo")
	if got := srv.NamespaceStorageBytes(ctx, "alice"); got != freshRepoBytes(t, srv, "alice", "demo") {
		t.Errorf("pool after remeasure = %d; want %d", got, freshRepoBytes(t, srv, "alice", "demo"))
	}
	if srv.namespaceReadOnlyReason(ctx, "alice") == nil {
		t.Error("namespace not frozen after the remeasure saw the bytes")
	}
}

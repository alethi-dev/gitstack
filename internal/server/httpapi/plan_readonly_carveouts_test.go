package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// seedFrozenNamespace registers r0 and r1 under alice and inflates r0 past
// the free storage pool, which is what puts a namespace read-only (#223: a
// repo-count overage, which this fixture used to use, refuses new repos and
// nothing else). Enforces plans and wires the resolver.
func seedFrozenNamespace(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	alice := aliceUser()
	repos := []registry.Repo{
		{ID: repotest.ID("alice", "r0"), Namespace: "alice", Name: "r0", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate},
		{ID: repotest.ID("alice", "r1"), Namespace: "alice", Name: "r1", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate},
	}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, repos)
	enforcePlans(t, srv)
	if err := repotest.Create(srv.cfg.RepoRoot, "alice", "r0"); err != nil {
		t.Fatalf("create bare repo: %v", err)
	}
	bare := registeredBare(t, srv, "alice", "r0")
	seedSparseBytes(t, bare, overPoolBytes)
	noteStorageWrite(t, srv, "alice", "r0")
	if srv.namespaceReadOnlyReason(context.Background(), "alice") == nil {
		t.Fatal("fixture is not read-only; the carve-out assertions below would be vacuous")
	}
	return srv, ts
}

// TestRepoDeleteAllowedWhenNamespaceReadOnly pins the delete carve-out
// (#184): NamespaceWritable must never block DELETE /api/v1/repos/{ns}/{name}
// — data must always stay exportable/deletable even when a namespace is
// over its plan limits.
func TestRepoDeleteAllowedWhenNamespaceReadOnly(t *testing.T) {
	t.Parallel()
	srv, ts := seedFrozenNamespace(t)
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/repos/alice/r0", "", aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("status = %d; want 200 (delete must work on a read-only namespace)", res.StatusCode)
	}
	if _, ok := srv.repos.Get(context.Background(), "alice", "r0"); ok {
		t.Error("repo still present after delete")
	}
}

// TestRepoSetVisibilityAllowedWhenNamespaceReadOnly pins the visibility
// carve-out (#184): flipping a repo's visibility is never blocked by
// NamespaceWritable, in either direction.
func TestRepoSetVisibilityAllowedWhenNamespaceReadOnly(t *testing.T) {
	t.Parallel()
	srv, ts := seedFrozenNamespace(t)
	res := doAuthPATCH(t, ts, "/api/v1/repos/alice/r0", `{"visibility":"public"}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("status = %d; want 200 (visibility change must work on a read-only namespace)", res.StatusCode)
	}
	got, _ := srv.repos.Get(context.Background(), "alice", "r0")
	if got.Visibility != registry.VisibilityPublic {
		t.Errorf("stored visibility = %q; want public", got.Visibility)
	}
}

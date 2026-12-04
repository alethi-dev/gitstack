package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// doAuthReq sends an arbitrary-method request with a bearer token.
func doAuthReq(t *testing.T, ts *httptest.Server, method, path, body, tok string) *http.Response {
	t.Helper()
	var r *strings.Reader
	if body == "" {
		r = strings.NewReader("")
	} else {
		r = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, ts.URL+path, r)
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return res
}

func TestAdminUserPatchSetAdmin(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/users/bob", `{"is_admin":true}`, adminToken)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("set-admin = %d; want 200", res.StatusCode)
	}
	res.Body.Close()
	// Confirm via the read endpoint.
	got := readJSON(t, doAuthGET(t, ts, "/api/v1/admin/users/bob", adminToken))
	if got["is_admin"] != true {
		t.Errorf("bob is_admin = %v; want true", got["is_admin"])
	}
}

func TestAdminUserPatchSelfDemotionBlocked(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/users/root", `{"is_admin":false}`, adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("self-demote = %d; want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != "self_protected" {
		t.Errorf("code = %q; want self_protected", code)
	}
}

func TestAdminUserDisableRevokesToken(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/users/bob", `{"disabled":true}`, adminToken)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("disable = %d; want 200", res.StatusCode)
	}
	res.Body.Close()
	// bob's existing token must now be rejected.
	after := doAuthGET(t, ts, "/api/v1/me", bobToken)
	defer after.Body.Close()
	if after.StatusCode != http.StatusUnauthorized {
		t.Errorf("disabled bob GET /me = %d; want 401", after.StatusCode)
	}
}

func TestAdminUserLogoutRevokesToken(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodPost, "/api/v1/admin/users/bob/logout", "", adminToken)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("logout = %d; want 200", res.StatusCode)
	}
	res.Body.Close()
	after := doAuthGET(t, ts, "/api/v1/me", bobToken)
	defer after.Body.Close()
	if after.StatusCode != http.StatusUnauthorized {
		t.Errorf("logged-out bob GET /me = %d; want 401", after.StatusCode)
	}
}

func TestAdminUserDelete(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob", "", adminToken)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d; want 200", res.StatusCode)
	}
	res.Body.Close()
	gone := doAuthGET(t, ts, "/api/v1/admin/users/bob", adminToken)
	defer gone.Body.Close()
	if gone.StatusCode != http.StatusNotFound {
		t.Errorf("deleted bob GET = %d; want 404", gone.StatusCode)
	}
}

// TestAdminUserDeleteRefusesWhileOwningRepos proves the admin delete endpoint
// cannot orphan repos under a freed handle (#133): while the target's
// namespace still holds repos, the delete is refused with the owned list.
func TestAdminUserDeleteRefusesWhileOwningRepos(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob},
		[]registry.Repo{{ID: repotest.ID("bob", "site"), Namespace: "bob", Name: "site", OwnerULID: bob.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob", "", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("delete = %d; want 409", res.StatusCode)
	}
	body := readJSON(t, res)
	errObj, _ := body["error"].(map[string]any)
	if errObj["code"] != "owns_repos" {
		t.Errorf("code = %v; want owns_repos", errObj["code"])
	}
	details, _ := errObj["details"].(map[string]any)
	ownedList, _ := details["owned_repos"].([]any)
	if len(ownedList) != 1 || ownedList[0] != "bob/site" {
		t.Errorf("owned_repos = %v; want [bob/site]", details["owned_repos"])
	}
	if _, ok := srv.users.ByHandle(context.Background(), "bob"); !ok {
		t.Error("bob was deleted despite owning repos")
	}
}

// TestAdminUserDeleteRefusesCaseVariantHandle pins the gate to the CANONICAL
// handle: ByHandle lowercases its lookup, so DELETE /admin/users/BOB resolves
// user bob — and the repo gate must still see bob's namespace, not scan the
// raw "BOB" and sail through.
func TestAdminUserDeleteRefusesCaseVariantHandle(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob},
		[]registry.Repo{{ID: repotest.ID("bob", "site"), Namespace: "bob", Name: "site", OwnerULID: bob.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/BOB", "", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("case-variant delete = %d; want 409", res.StatusCode)
	}
	if _, ok := srv.users.ByHandle(context.Background(), "bob"); !ok {
		t.Error("bob was deleted via case-variant handle despite owning repos")
	}
	if _, ok := srv.repos.Get(context.Background(), "bob", "site"); !ok {
		t.Error("bob/site vanished")
	}
}

// TestAdminUserDeleteCascadeRemovesRepos proves ?repos=delete removes the
// namespace's repos (the storage's and the registry row) before deleting
// the user, and records both in the audit args.
func TestAdminUserDeleteCascadeRemovesRepos(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob},
		[]registry.Repo{{ID: repotest.ID("bob", "site"), Namespace: "bob", Name: "site", OwnerULID: bob.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob?repos=delete", "", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("cascade delete = %d; want 200", res.StatusCode)
	}
	if _, ok := srv.users.ByHandle(context.Background(), "bob"); ok {
		t.Error("bob still present after cascade delete")
	}
	if _, ok := srv.repos.Get(context.Background(), "bob", "site"); ok {
		t.Error("registry row bob/site survived the cascade")
	}
	args := auditArgsFor(t, srv, "user.delete")
	if len(args) != 1 || !strings.Contains(args[0], "bob/site") {
		t.Errorf("audit args = %v; want one entry naming bob/site", args)
	}
}

// TestUserDeleteDropsAccountPlan proves the admin delete removes the
// namespace's account_plans row: it is namespace-keyed with no FK to users,
// so left behind it would hand the deleted account's paid tier to the freed
// handle's next claimant.
func TestUserDeleteDropsAccountPlan(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob}, nil)
	ctx := context.Background()
	if err := db.New(srv.sqlDB).UpsertAccountPlan(ctx, db.UpsertAccountPlanParams{
		Namespace: "bob", Tier: "pro", UpdatedAt: "t",
	}); err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob", "", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d; want 200", res.StatusCode)
	}
	_, err := db.New(srv.sqlDB).GetAccountPlan(ctx, "bob")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("plan row after delete: err = %v; want ErrNoRows (row gone)", err)
	}
}

// failingRegistry wraps a real registry.Store but fails ListByNamespace,
// simulating a transient registry read failure at gate time.
type failingRegistry struct {
	registry.Store
}

func (f failingRegistry) ListByNamespace(context.Context, string) ([]registry.Repo, error) {
	return nil, errors.New("simulated registry read failure")
}

// TestUserDeleteFailsClosedOnRegistryReadError proves the admin delete
// treats a failed owns_repos read as a server fault, not as "no repos": a
// transient registry failure must never let the delete proceed and orphan
// the namespace.
func TestUserDeleteFailsClosedOnRegistryReadError(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob}, nil)
	srv.repos = failingRegistry{Store: srv.repos}
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob", "", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("delete with failing registry = %d; want 500", res.StatusCode)
	}
	if _, ok := srv.users.ByHandle(context.Background(), "bob"); !ok {
		t.Error("bob was deleted despite the failed repo-ownership read")
	}
}

// failingDelete is a git side whose DeleteRepo fails while fail is set.
type failingDelete struct {
	gitserver.Lifecycle
	fail bool
}

func (f *failingDelete) DeleteRepo(ctx context.Context, repo gitserver.RepoID) error {
	if f.fail {
		return errors.New("simulated storage failure")
	}
	return f.Lifecycle.DeleteRepo(ctx, repo)
}

// TestDeleteRepoStorageFailedRemovalKeepsRegistryRow pins the
// storage-first ordering that makes the cascade re-entrant: when the
// storage cannot delete the repo, the registry row MUST survive: it is the
// key the owns_repos gate, the cascade re-list, and EnsureOrg's
// occupied-namespace guard all read. A row deleted ahead of a failed
// delete would leave the repo's storage invisible to every gate, silently
// inherited by whoever recreates the name. The retry once the failure
// clears must then finish the job.
func TestDeleteRepoStorageFailedRemovalKeepsRegistryRow(t *testing.T) {
	t.Parallel()
	bob := bobUser()
	srv, _ := newServerWithUsersAndRepos(t, []users.User{bob},
		[]registry.Repo{{ID: repotest.ID("bob", "site"), Namespace: "bob", Name: "site", OwnerULID: bob.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	failing := &failingDelete{Lifecycle: srv.lifecycle, fail: true}
	srv.lifecycle = failing

	if err := srv.deleteRepoStorage(context.Background(), "bob", "site"); err == nil {
		t.Fatal("expected the storage delete to fail")
	}
	if _, ok := srv.repos.Get(context.Background(), "bob", "site"); !ok {
		t.Fatal("registry row deleted despite the failed storage delete; gates are now blind to the repo")
	}

	failing.fail = false
	if err := srv.deleteRepoStorage(context.Background(), "bob", "site"); err != nil {
		t.Fatalf("retry after clearing the failure: %v", err)
	}
	if _, ok := srv.repos.Get(context.Background(), "bob", "site"); ok {
		t.Error("registry row survived the successful retry")
	}
}

// TestAdminUserDeleteRejectsUnknownReposDisposition proves the repos query
// param is validated: only "delete" (or absence) is accepted.
func TestAdminUserDeleteRejectsUnknownReposDisposition(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob}, nil)
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob?repos=transfer", "", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad disposition = %d; want 400", res.StatusCode)
	}
	if code := errCode(t, res); code != "invalid_repos_disposition" {
		t.Errorf("code = %q; want invalid_repos_disposition", code)
	}
	if _, ok := srv.users.ByHandle(context.Background(), "bob"); !ok {
		t.Error("bob was deleted despite the invalid disposition")
	}
}

// TestAdminUserDeleteAllowsOrgImportedRepos proves that repos the target
// merely imported into an ORG namespace (OwnerULID matches, namespace does
// not) do not block deletion: they are governed by org membership, not by
// the importer's account.
func TestAdminUserDeleteAllowsOrgImportedRepos(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob},
		[]registry.Repo{{ID: repotest.ID("acme-org", "api"), Namespace: "acme-org", Name: "api", OwnerULID: bob.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob", "", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d; want 200", res.StatusCode)
	}
	if _, ok := srv.users.ByHandle(context.Background(), "bob"); ok {
		t.Error("bob still present after delete")
	}
	if _, ok := srv.repos.Get(context.Background(), "acme-org", "api"); !ok {
		t.Error("org-namespace repo was removed by user delete")
	}
}

// TestAdminUserDeleteTakesOrgWithItsOnlyMember: an org whose only member is
// the deleted user goes with them. Its repos count as the user's: refused
// without ?repos=delete, removed with it, and the org row, its members and
// its plan go too.
func TestAdminUserDeleteTakesOrgWithItsOnlyMember(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob},
		[]registry.Repo{{ID: repotest.ID("acme", "api"), Namespace: "acme", Name: "api", OwnerULID: bob.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	ons := registry.NewOrgNamespaceSQLiteStore(srv.sqlDB)
	oms := registry.NewOrgMemberSQLiteStore(srv.sqlDB)
	srv.WithOrgNamespaces(ons)
	srv.WithOrgMembers(oms)
	if err := ons.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedByULID: bob.ULID, CreatedAt: "t"}); err != nil {
		t.Fatalf("add org: %v", err)
	}
	if err := oms.SeedOwner(context.Background(), "acme", bob.ULID, "t"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if err := db.New(srv.sqlDB).UpsertAccountPlan(context.Background(), db.UpsertAccountPlanParams{Namespace: "acme", Tier: "pro", UpdatedAt: "t"}); err != nil {
		t.Fatalf("UpsertAccountPlan: %v", err)
	}

	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob", "", adminToken)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "acme/api") {
		t.Fatalf("delete without cascade = %d %s; want 409 naming acme/api", res.StatusCode, body)
	}

	res = doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob?repos=delete", "", adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("cascade delete = %d; want 200", res.StatusCode)
	}
	if _, ok := ons.ByHandle(context.Background(), "acme"); ok {
		t.Error("org survived its only member's delete")
	}
	if n, err := oms.CountByOrg(context.Background(), "acme"); err != nil || n != 0 {
		t.Errorf("member rows after org delete = %d, %v; want 0", n, err)
	}
	if _, ok := srv.repos.Get(context.Background(), "acme", "api"); ok {
		t.Error("acme/api survived the cascade")
	}
	if _, err := db.New(srv.sqlDB).GetAccountPlan(context.Background(), "acme"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("org plan after delete: err = %v; want no row", err)
	}
	args := auditArgsFor(t, srv, "user.delete")
	if len(args) != 1 || !strings.Contains(args[0], `"deleted_orgs":["acme"]`) {
		t.Errorf("user.delete audit args = %v; want deleted_orgs acme", args)
	}
}

func TestAdminUserDeleteSelfBlocked(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/root", "", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("self-delete = %d; want 409", res.StatusCode)
	}
}

func TestAdminMutationAudited(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/users/bob", `{"is_admin":true}`, adminToken).Body.Close()
	body := readJSON(t, doAuthGET(t, ts, "/api/v1/admin/audit", adminToken))
	entries, _ := body["audit"].([]any)
	if len(entries) == 0 {
		t.Fatal("expected an audit entry after a mutation")
	}
	first, _ := entries[0].(map[string]any)
	if first["action"] != "user.patch" || first["actor"] != "root" {
		t.Errorf("audit entry = %+v; want user.patch by root", first)
	}
}

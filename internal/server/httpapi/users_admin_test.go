package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestUsersCreateReturnsToken: an admin creating a user gets the new user's
// token back. (Non-admins are refused by requireAdmin; see
// TestAdminRoutesRefuseNonAdmins.)
func TestUsersCreateReturnsToken(t *testing.T) {
	t.Parallel()
	_, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), bobUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/users",
		`{"handle":"new","display_name":"New","email":"new@example.com"}`, adminToken)
	if res.StatusCode != 200 {
		t.Fatalf("admin: %d", res.StatusCode)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	if out["token"] == nil || out["token"] == "" {
		t.Errorf("missing token in response: %+v", out)
	}
}

func TestUsersCreateRejectsInvalidHandle(t *testing.T) {
	t.Parallel()
	_, ts := newServerWithUsersAndRepos(t, []users.User{adminUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/users",
		`{"handle":"BAD!","display_name":"X"}`, adminToken)
	if res.StatusCode != 400 {
		t.Errorf("status = %d", res.StatusCode)
	}
}

// TestUsersCreateRejectsOrgHandleCollision proves the admin create endpoint
// cannot mint a user whose handle aliases an existing org namespace: authz
// keys org grants on the repo namespace, so such a user's personal repos
// would be readable/writable by every org member.
func TestUsersCreateRejectsOrgHandleCollision(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	admin := adminUser()
	us := users.NewPostgresStore(sqlDB)
	if err := us.Add(context.Background(), admin); err != nil {
		t.Fatal(err)
	}
	if err := db.New(sqlDB).InsertOrgNamespace(context.Background(), db.InsertOrgNamespaceParams{
		Handle: "acme", CreatedByULID: admin.ULID, CreatedAt: "t",
	}); err != nil {
		t.Fatalf("InsertOrgNamespace: %v", err)
	}
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t)}
	sess := sessions.NewStore(nil)
	srv, err := New(cfg, "test-token", us, registry.NewPostgresStore(sqlDB), sess,
		seedDevicesForUsers(t, []users.User{admin}, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	res := doAuthPOST(t, ts, "/api/v1/users",
		`{"handle":"acme","display_name":"Acme Impostor"}`, adminToken)
	defer res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatalf("org-colliding create = %d; want 409", res.StatusCode)
	}
	if _, ok := srv.users.ByHandle(context.Background(), "acme"); ok {
		t.Error("user with org-colliding handle was created")
	}
}

// failingUsersAll wraps a real users.Store but forces All() to fail, so a
// test can exercise a downstream handler's error path (auth, which reads
// individual users via ByULID/devices, keeps working) without needing a
// truly broken DB. TestAdminInvitesTreeReturns500OnStoreError uses it.
type failingUsersAll struct {
	users.Store
}

func (failingUsersAll) All(ctx context.Context) ([]users.User, error) {
	return nil, errors.New("db: injected failure")
}

// TestFreedHandleGrantsNoAccessToOrphanedRepos is the orphaned-repo authz
// regression: even on a pre-fix deployment where a deleted user's repos were
// left behind, a NEW registrant claiming the freed handle must gain no
// access — user grants are keyed on ULID, never on the handle/namespace
// string.
func TestFreedHandleGrantsNoAccessToOrphanedRepos(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	// Orphan residue: namespace "ghost" holds a private repo whose owner ULID
	// no longer resolves to any user.
	_, ts := newServerWithUsersAndRepos(t, []users.User{admin},
		[]registry.Repo{{ID: repotest.ID("ghost", "legacy"), Namespace: "ghost", Name: "legacy", OwnerULID: "01JDEADDEADDEADDEADDEADDEA",
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})

	// A new user registers the freed handle.
	res := doAuthPOST(t, ts, "/api/v1/users",
		`{"handle":"ghost","display_name":"New Ghost"}`, adminToken)
	if res.StatusCode != 200 {
		t.Fatalf("register freed handle = %d; want 200", res.StatusCode)
	}
	out := readJSON(t, res)
	ghostToken, _ := out["token"].(string)
	if ghostToken == "" {
		t.Fatal("no token minted for the new ghost user")
	}

	authed := func(method, path string) int {
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+ghostToken)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	// Reads, admin envelope, and destructive verbs on the orphan must all be
	// denied for the freed-handle claimant.
	for _, probe := range []struct{ method, path string }{
		{"GET", "/api/v1/repos/ghost/legacy/"},
		{"GET", "/api/v1/repos/ghost/legacy/reviews"},
		{"DELETE", "/api/v1/repos/ghost/legacy/"},
		{"PATCH", "/api/v1/repos/ghost/legacy/"},
	} {
		if code := authed(probe.method, probe.path); code == 200 {
			t.Errorf("%s %s = 200; freed handle must not reach the orphaned repo", probe.method, probe.path)
		}
	}
}

// POST /api/v1/users from a browser needs a recent sign-in, as the other
// admin writes do; a bearer token (gsadmin) is not asked. The new account
// is audited, a new site admin as one, and a reserved handle is refused.
func TestUsersCreateNeedsRecentSignInAndIsAudited(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	root, _ := srv.users.ByHandle(ctx, "root")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	cookiePost := func(body, sid string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/users", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", "csrf-"+sid)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	put := func(sid string, authed time.Time) {
		srv.sessions.Put(ctx, sid, sessions.Session{UserULID: root.ULID, CSRFToken: "csrf-" + sid, ExpiresAt: time.Now().Add(time.Hour), AuthedAt: authed})
	}
	put("stale", time.Now().Add(-time.Hour))
	put("fresh", time.Now())

	res := cookiePost(`{"handle":"eve","display_name":"Eve","is_admin":true}`, "stale")
	if res.StatusCode != http.StatusForbidden || errCode(t, res) != codeReauthRequired {
		t.Fatalf("stale create = %d; want 403 %s", res.StatusCode, codeReauthRequired)
	}
	res.Body.Close()
	if _, ok := srv.users.ByHandle(ctx, "eve"); ok {
		t.Fatal("a stale sign-in created the account")
	}

	res = cookiePost(`{"handle":"eve","display_name":"Eve","is_admin":true}`, "fresh")
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("fresh create = %d; want 200", res.StatusCode)
	}
	res = doAuthPOST(t, ts, "/api/v1/users", `{"handle":"fred","display_name":"Fred"}`, adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("bearer create = %d; want 200", res.StatusCode)
	}
	rows, err := adminstate.ListAudit(ctx, srv.adminQueries(), adminstate.AuditFilter{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Action != "user.create" || rows[0].TargetID != "fred" || !strings.Contains(rows[0].Args, `"is_admin":false`) ||
		rows[1].Action != "user.create" || rows[1].TargetID != "eve" || !strings.Contains(rows[1].Args, `"is_admin":true`) {
		t.Fatalf("audit = %+v; want user.create for fred, then eve with is_admin", rows)
	}

	for _, h := range []string{"demo", "hooks", "admin"} {
		res = doAuthPOST(t, ts, "/api/v1/users", `{"handle":"`+h+`","display_name":"X"}`, adminToken)
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("create @%s = %d; want 400", h, res.StatusCode)
		}
		if _, ok := srv.users.ByHandle(ctx, h); ok {
			t.Errorf("a reserved handle @%s was created", h)
		}
	}
}

// failingDeviceCreate wraps a real devices.Store but forces Create to fail,
// so a test can reach the create handler's path where the user row exists
// and its token row does not.
type failingDeviceCreate struct {
	devices.Store
}

func (failingDeviceCreate) Create(ctx context.Context, d devices.Device) error {
	return errors.New("db: injected failure")
}

// An account the create committed is audited even when its token row then
// fails to save: the user exists, possibly as a site admin, so its
// user.create row must too.
func TestUsersCreateAuditsWhenDeviceInsertFails(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	srv.devices = failingDeviceCreate{srv.devices}
	ctx := context.Background()
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	res := doAuthPOST(t, ts, "/api/v1/users", `{"handle":"eve","display_name":"Eve","is_admin":true}`, adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("create = %d; want 500", res.StatusCode)
	}
	if _, ok := srv.users.ByHandle(ctx, "eve"); !ok {
		t.Fatal("the account was not created; the test no longer reaches the device insert")
	}
	rows, err := adminstate.ListAudit(ctx, srv.adminQueries(), adminstate.AuditFilter{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Action != "user.create" || rows[0].TargetID != "eve" || !strings.Contains(rows[0].Args, `"is_admin":true`) {
		t.Fatalf("audit = %+v; want one user.create for eve with is_admin", rows)
	}
}

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

const (
	ulidOwner         = "01J0000000000000000000000A"
	ulidBob           = "01J0000000000000000000000B"
	ulidCarol         = "01J0000000000000000000000C"
	orgMembersTestOrg = "acme"
)

// orgMemberServer wires a Server over a fresh DB with org "acme" (owner
// "root"), plus users "bob" and "carol" who are not yet members. sqlDB,
// sessions and devices are wired too so the user-delete handler and the
// audit writes work against the same DB.
func orgMemberServer(t *testing.T) *Server {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	for _, u := range []users.User{
		{ULID: ulidOwner, Handle: "root", CreatedAt: "t"},
		{ULID: ulidBob, Handle: "bob", CreatedAt: "t"},
		{ULID: ulidCarol, Handle: "carol", CreatedAt: "t"},
	} {
		if err := us.Add(context.Background(), u); err != nil {
			t.Fatalf("Users.Add(%s): %v", u.Handle, err)
		}
	}
	ons := registry.NewOrgNamespacePostgresStore(sqlDB)
	if err := ons.Add(context.Background(), registry.OrgNamespace{
		Handle: orgMembersTestOrg, GitHubOwner: orgMembersTestOrg,
		CreatedByULID: ulidOwner, CreatedAt: "t",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	oms := registry.NewOrgMemberPostgresStore(sqlDB)
	if err := oms.SeedOwner(context.Background(), orgMembersTestOrg, ulidOwner, "t"); err != nil {
		t.Fatalf("SeedOwner: %v", err)
	}
	sess := sessions.NewStore(nil)
	return &Server{
		users: us, orgNamespaces: ons, orgMembers: oms,
		repos: registry.NewPostgresStore(sqlDB),
		sqlDB: sqlDB, sessions: sess, devices: devices.NewPostgresStore(sqlDB),
	}
}

// withOrgMemberParams injects both chi URL params in one route context
// (withURLParam builds a fresh context per call, so chaining it drops the
// earlier param).
func withOrgMemberParams(r *http.Request, org, handle string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("org", org)
	rctx.URLParams.Add("handle", handle)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

func listOrgMembers(t *testing.T, s *Server, org string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/v1/admin/orgs/"+org+"/members", nil)
	r = withURLParam(r, "org", org)
	w := httptest.NewRecorder()
	s.handleAdminOrgMembersList(w, r)
	return w
}

func addOrgMember(t *testing.T, s *Server, org, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/v1/admin/orgs/"+org+"/members", strings.NewReader(body))
	r = withURLParam(r, "org", org)
	w := httptest.NewRecorder()
	s.handleAdminOrgMemberAdd(w, r)
	return w
}

func setOrgMemberRole(t *testing.T, s *Server, org, handle, role string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("PUT", "/api/v1/admin/orgs/"+org+"/members/"+handle+"/role", strings.NewReader(`{"role":"`+role+`"}`))
	r = withOrgMemberParams(r, org, handle)
	w := httptest.NewRecorder()
	s.handleAdminOrgMemberSetRole(w, r)
	return w
}

func removeOrgMember(t *testing.T, s *Server, org, handle string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("DELETE", "/api/v1/admin/orgs/"+org+"/members/"+handle, nil)
	r = withOrgMemberParams(r, org, handle)
	w := httptest.NewRecorder()
	s.handleAdminOrgMemberRemove(w, r)
	return w
}

func orgMemberErrCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	return env.Error.Code
}

func TestAdminOrgMembers_ListAddSetRoleRemove(t *testing.T) {
	t.Parallel()
	s := orgMemberServer(t)

	// Add bob (default role member) and carol (admin).
	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"bob"}`); w.Code != 200 {
		t.Fatalf("add bob = %d: %s", w.Code, w.Body.String())
	}
	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"carol","role":"admin"}`); w.Code != 200 {
		t.Fatalf("add carol = %d: %s", w.Code, w.Body.String())
	}

	w := listOrgMembers(t, s, orgMembersTestOrg)
	if w.Code != 200 {
		t.Fatalf("list = %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Org       string `json:"org"`
		SeatCount int    `json:"seat_count"`
		Members   []struct {
			Handle string `json:"handle"`
			Role   string `json:"role"`
		} `json:"members"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if resp.Org != orgMembersTestOrg || resp.SeatCount != 3 || len(resp.Members) != 3 {
		t.Fatalf("list = %+v; want 3 seats", resp)
	}
	if resp.SeatCount != len(resp.Members) {
		t.Fatalf("seat_count = %d; want len(members) = %d", resp.SeatCount, len(resp.Members))
	}
	roles := map[string]string{}
	for _, m := range resp.Members {
		roles[m.Handle] = m.Role
	}
	if roles["root"] != "owner" || roles["bob"] != "member" || roles["carol"] != "admin" {
		t.Fatalf("roles = %v", roles)
	}

	// Promote bob to owner (site admin acts as owner), then remove carol.
	if w := setOrgMemberRole(t, s, orgMembersTestOrg, "bob", "owner"); w.Code != 200 {
		t.Fatalf("set-role bob = %d: %s", w.Code, w.Body.String())
	}
	if w := removeOrgMember(t, s, orgMembersTestOrg, "carol"); w.Code != http.StatusNoContent {
		t.Fatalf("remove carol = %d: %s", w.Code, w.Body.String())
	}
	// With two owners, demoting one is allowed.
	if w := setOrgMemberRole(t, s, orgMembersTestOrg, "root", "member"); w.Code != 200 {
		t.Fatalf("demote root = %d: %s", w.Code, w.Body.String())
	}
}

// The last-owner guard holds on the admin surface too: an org can never be
// left without an owner, by removal or by demotion.
func TestAdminOrgMembers_LastOwnerGuard(t *testing.T) {
	t.Parallel()
	s := orgMemberServer(t)

	if w := removeOrgMember(t, s, orgMembersTestOrg, "root"); w.Code != http.StatusConflict || orgMemberErrCode(t, w) != "last_owner" {
		t.Fatalf("remove last owner = %d %q; want 409 last_owner", w.Code, orgMemberErrCode(t, w))
	}
	if w := setOrgMemberRole(t, s, orgMembersTestOrg, "root", "member"); w.Code != http.StatusConflict || orgMemberErrCode(t, w) != "last_owner" {
		t.Fatalf("demote last owner = %d %q; want 409 last_owner", w.Code, orgMemberErrCode(t, w))
	}
	// The row is untouched.
	w := listOrgMembers(t, s, orgMembersTestOrg)
	if !strings.Contains(w.Body.String(), `"role":"owner"`) {
		t.Fatalf("owner row lost: %s", w.Body.String())
	}
}

func TestAdminOrgMembers_ErrorCodes(t *testing.T) {
	t.Parallel()
	s := orgMemberServer(t)

	if w := listOrgMembers(t, s, "ghost"); w.Code != http.StatusNotFound || orgMemberErrCode(t, w) != "org_not_found" {
		t.Fatalf("unknown org = %d %q; want 404 org_not_found", w.Code, orgMemberErrCode(t, w))
	}
	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"ghost"}`); w.Code != http.StatusNotFound || orgMemberErrCode(t, w) != "user_not_found" {
		t.Fatalf("unknown user = %d %q; want 404 user_not_found", w.Code, orgMemberErrCode(t, w))
	}
	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"root"}`); w.Code != http.StatusConflict || orgMemberErrCode(t, w) != "member_exists" {
		t.Fatalf("re-add member = %d %q; want 409 member_exists", w.Code, orgMemberErrCode(t, w))
	}
	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"bob","role":"supervisor"}`); w.Code != http.StatusBadRequest || orgMemberErrCode(t, w) != "bad_role" {
		t.Fatalf("bad role = %d %q; want 400 bad_role", w.Code, orgMemberErrCode(t, w))
	}
	if w := setOrgMemberRole(t, s, orgMembersTestOrg, "bob", "admin"); w.Code != http.StatusNotFound || orgMemberErrCode(t, w) != "member_not_found" {
		t.Fatalf("set-role non-member = %d %q; want 404 member_not_found", w.Code, orgMemberErrCode(t, w))
	}
	if w := removeOrgMember(t, s, orgMembersTestOrg, "bob"); w.Code != http.StatusNotFound || orgMemberErrCode(t, w) != "member_not_found" {
		t.Fatalf("remove non-member = %d %q; want 404 member_not_found", w.Code, orgMemberErrCode(t, w))
	}
	// The retryable race sentinel maps to a 409 with its own code.
	w := httptest.NewRecorder()
	s.writeOrgMemberErr(t.Context(), w, namespace.ErrConcurrentModification)
	if w.Code != http.StatusConflict || orgMemberErrCode(t, w) != "concurrent_modification" {
		t.Fatalf("concurrent modification = %d %q; want 409 concurrent_modification", w.Code, orgMemberErrCode(t, w))
	}
}

// deleteUserViaAdmin drives the admin user-delete handler directly.
func deleteUserViaAdmin(t *testing.T, s *Server, handle string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("DELETE", "/api/v1/admin/users/"+handle, nil)
	r = withURLParam(r, "handle", handle)
	w := httptest.NewRecorder()
	s.handleAdminUserDelete(w, r)
	return w
}

// auditArgsFor returns the args JSON of every admin_audit row for action.
func auditArgsFor(t *testing.T, s *Server, action string) []string {
	t.Helper()
	rows, err := s.sqlDB.Query("SELECT args FROM admin_audit WHERE action = $1", action)
	if err != nil {
		t.Fatalf("query admin_audit: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var args string
		if err := rows.Scan(&args); err != nil {
			t.Fatalf("scan admin_audit: %v", err)
		}
		out = append(out, args)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate admin_audit: %v", err)
	}
	return out
}

// Deleting a user must remove their org membership rows: an orphaned row
// would show as a bare ULID in the member list, count as a seat, and be
// unmanageable (set-role/remove resolve users by handle first).
func TestAdminUserDelete_RemovesOrgMemberships(t *testing.T) {
	t.Parallel()
	s := orgMemberServer(t)

	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"bob"}`); w.Code != 200 {
		t.Fatalf("add bob = %d: %s", w.Code, w.Body.String())
	}
	if w := deleteUserViaAdmin(t, s, "bob"); w.Code != 200 {
		t.Fatalf("delete bob = %d: %s", w.Code, w.Body.String())
	}

	if orgs := s.orgMembers.OrgHandlesFor(context.Background(), ulidBob); len(orgs) != 0 {
		t.Fatalf("deleted bob still member of %v; want none", orgs)
	}
	w := listOrgMembers(t, s, orgMembersTestOrg)
	if w.Code != 200 {
		t.Fatalf("list = %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		SeatCount int `json:"seat_count"`
		Members   []struct {
			Handle string `json:"handle"`
			ULID   string `json:"ulid"`
		} `json:"members"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if resp.SeatCount != 1 || len(resp.Members) != 1 || resp.Members[0].Handle != "root" {
		t.Fatalf("list after delete = %+v; want only root", resp)
	}
	for _, m := range resp.Members {
		if m.Handle == m.ULID {
			t.Fatalf("orphaned ULID row in member list: %+v", m)
		}
	}

	// The delete audit entry records which orgs the user was removed from.
	args := auditArgsFor(t, s, "user.delete")
	if len(args) != 1 || !strings.Contains(args[0], orgMembersTestOrg) {
		t.Fatalf("user.delete audit args = %v; want org %q recorded", args, orgMembersTestOrg)
	}
}

// Deleting the only owner of an org that has other members is refused: an
// org must keep an owner. Once someone else is an owner, the delete goes
// through and the org keeps its other members.
func TestAdminUserDelete_RefusesSoleOwnerOfSharedOrg(t *testing.T) {
	t.Parallel()
	s := orgMemberServer(t)
	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"bob"}`); w.Code != 200 {
		t.Fatalf("add bob = %d: %s", w.Code, w.Body.String())
	}

	w := deleteUserViaAdmin(t, s, "root")
	if w.Code != http.StatusConflict || orgMemberErrCode(t, w) != "sole_org_owner" {
		t.Fatalf("delete sole owner = %d %s; want 409 sole_org_owner", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"orgs":["acme"]`) {
		t.Errorf("refusal doesn't name the org: %s", w.Body.String())
	}
	if _, ok := s.users.ByHandle(context.Background(), "root"); !ok {
		t.Fatal("refused delete removed the user")
	}

	if w := setOrgMemberRole(t, s, orgMembersTestOrg, "bob", "owner"); w.Code != 200 {
		t.Fatalf("promote bob = %d: %s", w.Code, w.Body.String())
	}
	if w := deleteUserViaAdmin(t, s, "root"); w.Code != 200 {
		t.Fatalf("delete root with a co-owner = %d: %s", w.Code, w.Body.String())
	}
	if _, ok := s.orgNamespaces.ByHandle(context.Background(), orgMembersTestOrg); !ok {
		t.Fatal("org with a remaining owner was deleted")
	}
	if m, ok := s.orgMembers.Get(context.Background(), orgMembersTestOrg, ulidBob); !ok || m.Role != registry.OrgRoleOwner {
		t.Fatalf("bob after root's delete = %+v, %v; want owner", m, ok)
	}
}

// Audit args must record the resolved user's canonical handle, not the
// caller's casing of it.
func TestAdminOrgMembers_AuditArgsCanonicalHandle(t *testing.T) {
	t.Parallel()
	s := orgMemberServer(t)

	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"BOB"}`); w.Code != 200 {
		t.Fatalf("add BOB = %d: %s", w.Code, w.Body.String())
	}
	if w := setOrgMemberRole(t, s, orgMembersTestOrg, "BOB", "admin"); w.Code != 200 {
		t.Fatalf("set-role BOB = %d: %s", w.Code, w.Body.String())
	}
	if w := removeOrgMember(t, s, orgMembersTestOrg, "BOB"); w.Code != http.StatusNoContent {
		t.Fatalf("remove BOB = %d: %s", w.Code, w.Body.String())
	}

	for _, action := range []string{"org.member.add", "org.member.set_role", "org.member.remove"} {
		args := auditArgsFor(t, s, action)
		if len(args) != 1 {
			t.Fatalf("%s: %d audit rows; want 1", action, len(args))
		}
		if !strings.Contains(args[0], `"handle":"bob"`) || strings.Contains(args[0], "BOB") {
			t.Fatalf("%s audit args = %q; want canonical handle %q", action, args[0], "bob")
		}
	}
}

// TestAdminOrgMembers_AddChecksSeats: the site-admin add counts seats like
// the org settings page. A free org at its 3 members refuses a 4th with
// plan_required, still lets an existing member through to the
// already-a-member refusal, and takes the 4th once the plan is raised.
func TestAdminOrgMembers_AddChecksSeats(t *testing.T) {
	t.Parallel()
	s := orgMemberServer(t)
	s.cfg = &config.Config{Plans: config.PlanConfig{Enforce: true}}
	s.plans = plans.New(s.sqlDB)
	s.resolver = billing.NewResolver(billing.NewStore(s.sqlDB), true)
	if err := s.users.Add(context.Background(), users.User{ULID: "01J0000000000000000000000D", Handle: "dave", CreatedAt: "t"}); err != nil {
		t.Fatalf("Users.Add(dave): %v", err)
	}
	for _, h := range []string{"bob", "carol"} {
		if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"`+h+`"}`); w.Code != 200 {
			t.Fatalf("add %s = %d: %s", h, w.Code, w.Body.String())
		}
	}

	w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"dave"}`)
	if w.Code != http.StatusPaymentRequired || orgMemberErrCode(t, w) != "plan_required" {
		t.Fatalf("4th member on free = %d %s; want 402 plan_required", w.Code, w.Body.String())
	}
	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"bob"}`); orgMemberErrCode(t, w) == "plan_required" {
		t.Fatalf("re-adding bob hit the seat cap: %s", w.Body.String())
	}

	if err := s.plans.Set(context.Background(), orgMembersTestOrg, plans.TierPro); err != nil {
		t.Fatalf("plans.Set: %v", err)
	}
	if w := addOrgMember(t, s, orgMembersTestOrg, `{"handle":"dave"}`); w.Code != 200 {
		t.Fatalf("4th member on pro = %d: %s", w.Code, w.Body.String())
	}
}

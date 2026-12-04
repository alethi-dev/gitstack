package server_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

// orgSettingsFixture seeds the "acme" org with an owner, an org admin, a
// plain member, and an unaffiliated user plus a site admin, each with a
// live session. Returned sids are keyed by handle.
type orgSettingsFixture struct {
	opts uiserver.Options
	base string
	sids map[string]string
	uids map[string]string
}

func newOrgSettingsFixture(t *testing.T) *orgSettingsFixture {
	t.Helper()
	return newOrgSettingsFixtureWithOptions(t, func(*uiserver.Options) {})
}

func newOrgSettingsFixtureWithOptions(t *testing.T, mutate func(*uiserver.Options)) *orgSettingsFixture {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, mutate)
	f := &orgSettingsFixture{opts: opts, base: hs.URL, sids: map[string]string{}, uids: map[string]string{}}

	addUser := func(handle string, isAdmin bool) string {
		t.Helper()
		uid, _ := ulid.New()
		if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: handle, IsAdmin: isAdmin, CreatedAt: "2026-07-10T00:00:00Z"}); err != nil {
			t.Fatalf("Users.Add(%s): %v", handle, err)
		}
		sid := "sid-" + handle
		opts.Sessions.Put(context.Background(), sid, sessions.Session{
			UserULID: uid, CSRFToken: "csrf-" + handle, ExpiresAt: time.Now().Add(time.Hour),
		})
		f.sids[handle] = sid
		f.uids[handle] = uid
		return uid
	}

	owner := addUser("olivia", false)
	orgAdmin := addUser("adam", false)
	member := addUser("mia", false)
	addUser("outsider", false)
	addUser("root", true) // site admin, not an org member
	addUser("newbie", false)

	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", DisplayName: "Acme Inc",
		CreatedByULID: owner, CreatedAt: "2026-07-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.SeedOwner(context.Background(), "acme", owner, "2026-07-10T00:00:00Z"); err != nil {
		t.Fatalf("SeedOwner: %v", err)
	}
	for uid, role := range map[string]string{orgAdmin: registry.OrgRoleAdmin, member: registry.OrgRoleMember} {
		if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{
			OrgHandle: "acme", UserULID: uid, Role: role, CreatedAt: "2026-07-10T00:00:00Z",
		}); err != nil {
			t.Fatalf("OrgMembers.Upsert: %v", err)
		}
	}
	return f
}

func (f *orgSettingsFixture) get(t *testing.T, handle, path string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, f.base+path, nil)
	if handle != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp
}

// post issues an htmx form post as handle and returns the HX-Redirect
// target (the handlers answer htmx posts with 204 + HX-Redirect).
func (f *orgSettingsFixture) post(t *testing.T, handle, path string, form url.Values) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST %s = %d: %s", path, resp.StatusCode, body)
	}
	return resp.Header.Get("HX-Redirect")
}

func (f *orgSettingsFixture) role(t *testing.T, handle string) (string, bool) {
	t.Helper()
	m, ok := f.opts.OrgMembers.Get(context.Background(), "acme", f.uids[handle])
	if !ok {
		return "", false
	}
	return m.Role, true
}

func TestOrgSettings_AccessControl(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)

	// Anonymous → login redirect.
	resp := f.get(t, "", "/acme/-/settings")
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || !strings.Contains(resp.Header.Get("Location"), "/login?next=") {
		t.Errorf("anonymous = %d %q; want 302 to login", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Plain members and outsiders see a 404 — the page's existence is not
	// revealed to non-managers.
	for _, handle := range []string{"mia", "outsider"} {
		resp := f.get(t, handle, "/acme/-/settings")
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s GET /acme/settings = %d; want 404", handle, resp.StatusCode)
		}
	}

	// Owner, org admin, and site admin all reach the page.
	for _, handle := range []string{"olivia", "adam", "root"} {
		resp := f.get(t, handle, "/acme/-/settings")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s GET /acme/settings = %d; want 200", handle, resp.StatusCode)
			continue
		}
		if !strings.Contains(string(body), "Acme Inc") {
			t.Errorf("%s page missing org display name", handle)
		}
	}

	// A user namespace has no org settings page.
	resp = f.get(t, "olivia", "/olivia/-/settings")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("user-namespace settings = %d; want 404", resp.StatusCode)
	}
}

func TestOrgSettings_RendersMembersSeatsAndPlan(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)

	resp := f.get(t, "olivia", "/acme/-/settings")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)

	for _, want := range []string{
		`data-member-row="olivia"`,
		`data-member-row="adam"`,
		`data-member-row="mia"`,
		`data-org-seat-count>3</span>`,
		`id="settings-rail-billing"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q\nbody:\n%s", want, html)
		}
	}

	// An owner sees owner in the role options; an org admin does not, and
	// cannot edit the owner's row at all.
	adminResp := f.get(t, "adam", "/acme/-/settings")
	defer adminResp.Body.Close()
	adminBody, _ := io.ReadAll(adminResp.Body)
	adminHTML := string(adminBody)
	if !strings.Contains(html, `<option value="owner"`) {
		t.Error("owner view missing owner role option")
	}
	if strings.Contains(adminHTML, `<option value="owner"`) {
		t.Error("org admin view offers the owner role")
	}
	if !strings.Contains(adminHTML, `data-member-role="olivia"`) {
		t.Error("org admin view should render the owner row read-only")
	}
}

func TestOrgSettings_AddChangeRemoveMember(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)

	// Owner adds newbie as member.
	target := f.post(t, "olivia", "/acme/-/settings/members", url.Values{"handle": {"newbie"}, "role": {"member"}})
	if target != "/acme/-/settings" {
		t.Fatalf("add redirect = %q; want /acme/settings", target)
	}
	if role, ok := f.role(t, "newbie"); !ok || role != registry.OrgRoleMember {
		t.Fatalf("newbie role = %q ok=%v; want member", role, ok)
	}
	if got, err := f.opts.OrgMembers.CountByOrg(context.Background(), "acme"); err != nil || got != 4 {
		t.Fatalf("seat count = %d, err %v; want 4, nil", got, err)
	}

	// Adding an unknown handle bounces back with an error code.
	target = f.post(t, "olivia", "/acme/-/settings/members", url.Values{"handle": {"ghost"}, "role": {"member"}})
	if target != "/acme/-/settings?err=user_not_found" {
		t.Fatalf("unknown-user redirect = %q", target)
	}

	// Org admin promotes newbie to admin (allowed: not an owner move).
	target = f.post(t, "adam", "/acme/-/settings/members/newbie/role", url.Values{"role": {"admin"}})
	if target != "/acme/-/settings" {
		t.Fatalf("set-role redirect = %q", target)
	}
	if role, _ := f.role(t, "newbie"); role != registry.OrgRoleAdmin {
		t.Fatalf("newbie role = %q; want admin", role)
	}

	// Org admin may NOT grant owner; owner may.
	target = f.post(t, "adam", "/acme/-/settings/members/newbie/role", url.Values{"role": {"owner"}})
	if target != "/acme/-/settings?err=owner_required&member=newbie" {
		t.Fatalf("admin grants owner redirect = %q; want owner_required", target)
	}
	target = f.post(t, "olivia", "/acme/-/settings/members/newbie/role", url.Values{"role": {"owner"}})
	if target != "/acme/-/settings" {
		t.Fatalf("owner grants owner redirect = %q", target)
	}
	if role, _ := f.role(t, "newbie"); role != registry.OrgRoleOwner {
		t.Fatalf("newbie role = %q; want owner", role)
	}

	// Org admin may not remove an owner; the owner may (another owner remains).
	target = f.post(t, "adam", "/acme/-/settings/members/newbie/remove", url.Values{})
	if target != "/acme/-/settings?err=owner_required&member=newbie" {
		t.Fatalf("admin removes owner redirect = %q; want owner_required", target)
	}
	target = f.post(t, "olivia", "/acme/-/settings/members/newbie/remove", url.Values{})
	if target != "/acme/-/settings" {
		t.Fatalf("owner removes co-owner redirect = %q", target)
	}
	if _, ok := f.role(t, "newbie"); ok {
		t.Fatal("newbie still a member after remove")
	}

	// Org admin removes a plain member.
	target = f.post(t, "adam", "/acme/-/settings/members/mia/remove", url.Values{})
	if target != "/acme/-/settings" {
		t.Fatalf("admin removes member redirect = %q", target)
	}
	if _, ok := f.role(t, "mia"); ok {
		t.Fatal("mia still a member after remove")
	}
}

// TestOrgSettings_SeatCapBlocksNewMember pins the Pro 10-member cap on the SSR
// add-member surface: when the seat gate reports the org is full, adding a NEW
// member bounces with seat_limit and creates no row, while re-adding an
// existing member skips the gate (not a new seat) and returns member_exists.
func TestOrgSettings_SeatCapBlocksNewMember(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.SeatQuotaExceeded = func(context.Context, string) bool { return true }
	})

	// Owner tries to add a brand-new member: blocked, routed to Enterprise.
	target := f.post(t, "olivia", "/acme/-/settings/members", url.Values{"handle": {"newbie"}, "role": {"member"}})
	if target != "/acme/-/settings?err=seat_limit" {
		t.Fatalf("over-cap add redirect = %q; want seat_limit", target)
	}
	if _, ok := f.role(t, "newbie"); ok {
		t.Fatal("over-cap add created a membership row")
	}

	// Re-adding an existing member is not a new seat, so the cap does not fire;
	// AddOrgMember reports the already-a-member condition instead.
	target = f.post(t, "olivia", "/acme/-/settings/members", url.Values{"handle": {"mia"}, "role": {"member"}})
	if target != "/acme/-/settings?err=member_exists" {
		t.Fatalf("re-add existing member redirect = %q; want member_exists", target)
	}

	// The banner renders on the page.
	resp := f.get(t, "olivia", "/acme/-/settings?err=seat_limit")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "member limit") {
		t.Error("seat_limit banner missing from page")
	}
}

// The last-owner guard holds end-to-end on the settings surface: the sole
// owner can be neither removed nor demoted, by anyone (including the owner
// themselves and site admins).
func TestOrgSettings_LastOwnerGuard(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)

	for _, actor := range []string{"olivia", "root"} {
		target := f.post(t, actor, "/acme/-/settings/members/olivia/remove", url.Values{})
		if target != "/acme/-/settings?err=last_owner&member=olivia" {
			t.Errorf("%s removes last owner redirect = %q; want last_owner", actor, target)
		}
		target = f.post(t, actor, "/acme/-/settings/members/olivia/role", url.Values{"role": {"member"}})
		if target != "/acme/-/settings?err=last_owner&member=olivia" {
			t.Errorf("%s demotes last owner redirect = %q; want last_owner", actor, target)
		}
	}
	if role, ok := f.role(t, "olivia"); !ok || role != registry.OrgRoleOwner {
		t.Fatalf("owner row damaged: role=%q ok=%v", role, ok)
	}

	// The refusal renders on the row it was about.
	resp := f.get(t, "olivia", "/acme/-/settings?err=last_owner&member=olivia")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "must keep at least one owner") || !strings.Contains(string(body), `data-member-error="olivia"`) {
		t.Error("last_owner error missing from olivia's row")
	}
}

// Management POSTs are gated exactly like the page: members and outsiders
// get a 404, and nothing changes.
func TestOrgSettings_PostsRequireManagerRole(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)

	for _, handle := range []string{"mia", "outsider"} {
		req, _ := http.NewRequest(http.MethodPost, f.base+"/acme/-/settings/members",
			strings.NewReader(url.Values{"handle": {"newbie"}, "role": {"member"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST as %s: %v", handle, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s POST add = %d; want 404", handle, resp.StatusCode)
		}
	}
	if _, ok := f.role(t, "newbie"); ok {
		t.Fatal("non-manager POST created a membership row")
	}
}

// TestOrgSettings_MutationsAudited proves every SSR member mutation lands in
// the audit hook with the same action names the admin API records, so the
// audit trail covers both management doors.
func TestOrgSettings_MutationsAudited(t *testing.T) {
	t.Parallel()
	type row struct {
		actor, action, target string
	}
	var rows []row
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.Audit = func(_ context.Context, actorULID, action, targetType, targetID string, _ map[string]any) {
			rows = append(rows, row{actorULID, action, targetType + "/" + targetID})
		}
	})

	f.post(t, "olivia", "/acme/-/settings/members", url.Values{"handle": {"newbie"}, "role": {"member"}})
	f.post(t, "olivia", "/acme/-/settings/members/newbie/role", url.Values{"role": {"admin"}})
	f.post(t, "olivia", "/acme/-/settings/members/newbie/remove", nil)
	// A refused mutation must not audit: unknown user bounces before the op.
	f.post(t, "olivia", "/acme/-/settings/members", url.Values{"handle": {"ghost"}, "role": {"member"}})

	want := []string{"org.member.add", "org.member.set_role", "org.member.remove"}
	if len(rows) != len(want) {
		t.Fatalf("audit rows = %d (%v); want %d", len(rows), rows, len(want))
	}
	for i, action := range want {
		if rows[i].action != action || rows[i].target != "org/acme" || rows[i].actor != f.uids["olivia"] {
			t.Errorf("audit[%d] = %+v; want action=%s target=org/acme actor=olivia", i, rows[i], action)
		}
	}
}

// TestOrgSettings_HtmxLoginBounce pins the expired-session htmx behavior: an
// unauthenticated POST carrying HX-Request must get 204 + HX-Redirect to the
// login page (a 302 would swap the login page's HTML into the form target).
func TestOrgSettings_HtmxLoginBounce(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)

	wantTarget := "/login?next=" + url.QueryEscape("/acme/-/settings")
	for name, cookie := range map[string]*http.Cookie{
		"absent session":  nil,
		"expired session": {Name: sessions.CookieName, Value: "sid-gone"},
	} {
		req, _ := http.NewRequest(http.MethodPost, f.base+"/acme/-/settings/members",
			strings.NewReader(url.Values{"handle": {"newbie"}, "role": {"member"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s POST: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("%s htmx POST = %d; want 204", name, resp.StatusCode)
		}
		if got := resp.Header.Get("HX-Redirect"); got != wantTarget {
			t.Errorf("%s HX-Redirect = %q; want %q", name, got, wantTarget)
		}
		if loc := resp.Header.Get("Location"); loc != "" {
			t.Errorf("%s htmx POST set Location %q; want none", name, loc)
		}
	}

	// Non-htmx requests keep the plain 302 to login.
	resp := f.get(t, "", "/acme/-/settings")
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != wantTarget {
		t.Errorf("plain GET = %d %q; want 302 %q", resp.StatusCode, resp.Header.Get("Location"), wantTarget)
	}
}

// failingPlanReader is a PlanReader whose reads always error, standing in for
// a broken plans store.
type failingPlanReader struct{}

func (failingPlanReader) Tier(context.Context, string) (plans.Tier, error) {
	return "", errors.New("plans store unavailable")
}

func (failingPlanReader) Info(context.Context, string) (plans.Tier, string, bool, error) {
	return "", "", false, errors.New("plans store unavailable")
}

// TestOrgSettings_PlanTierUnavailable pins that a plan-store read error renders
// an explicit unavailable state instead of wrongly claiming the org is free.
func TestOrgSettings_PlanTierUnavailable(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.Plans = failingPlanReader{}
		o.BillingState = func(context.Context, string) (views.BillingState, error) {
			return views.BillingState{Tier: "free", ManagedBy: "manual"}, nil
		}
	})

	resp := f.get(t, "olivia", "/acme/-/settings")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /acme/-/settings = %d; want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	if !strings.Contains(html, `data-billing-state="unavailable"`) || !strings.Contains(html, "Plan unavailable") {
		t.Errorf("page missing plan-unavailable state\nbody:\n%s", html)
	}
	if strings.Contains(html, `data-billing-plan>Free</span>`) {
		t.Error("errored plan read still renders the org as free")
	}
	// The rail says so too, and no upgrade button claims the org is Free.
	if !strings.Contains(html, ">Plan unavailable</span>") {
		t.Error("rail line missing Plan unavailable")
	}
}

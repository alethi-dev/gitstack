package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// orgMembersStatus fetches url as sid ("" for no session) without following
// redirects, returning the status and Location.
func orgMembersStatus(t *testing.T, url, sid string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// TestOrgMembers_TablePagesSearchesAndFilters pins the members page for an
// org with 30 members: owners first, 25 to a page, role tabs with counts,
// search by handle or name, and the htmx table fragment.
func TestOrgMembers_TablePagesSearchesAndFilters(t *testing.T) {
	t.Parallel()
	base, ownerSID, opts := dashboardFixture(t, 0, 1)
	orgHomeUser(t, opts, "ada", registry.OrgRoleAdmin)
	var memberSID string
	for i := range 28 {
		_, sid := orgHomeUser(t, opts, fmt.Sprintf("m%02d", i), registry.OrgRoleMember)
		if i == 0 {
			memberSID = sid
		}
	}

	_, page1 := dashboardGet(t, base+"/acme/-/members", memberSID, nil)
	for _, want := range []string{
		`<h1 class="m-0 text-console-ink-95 text-[22px] font-semibold tracking-[-0.01em]">Members</h1>`,
		`data-testid="org-members-range">1-25 of 30 members</span>`,
		`href="/acme/-/members?page=2"`,
		`href="/alice"`,
		`Alice Liddell`,
		`data-member-role="alice"`,
		`@m00 <span class="text-console-ink-50">(you)</span>`,
		`href="/acme/-/members?role=admin"`,
	} {
		if !strings.Contains(page1, want) {
			t.Errorf("page 1 missing %q", want)
		}
	}
	if n := strings.Count(page1, `data-testid="org-members-row"`); n != 25 {
		t.Errorf("page 1 rows = %d, want 25", n)
	}
	if a, b, c := strings.Index(page1, `data-member="alice"`), strings.Index(page1, `data-member="ada"`), strings.Index(page1, `data-member="m00"`); !(a >= 0 && a < b && b < c) {
		t.Errorf("row order alice=%d ada=%d m00=%d, want owner, admin, member", a, b, c)
	}
	if strings.Contains(page1, `data-org-members-manage`) {
		t.Error("plain member gets the Manage members link")
	}

	_, page2 := dashboardGet(t, base+"/acme/-/members?page=2", memberSID, nil)
	if !strings.Contains(page2, `26-30 of 30 members`) {
		t.Error("page 2 range wrong")
	}
	if n := strings.Count(page2, `data-testid="org-members-row"`); n != 5 {
		t.Errorf("page 2 rows = %d, want 5", n)
	}

	_, admins := dashboardGet(t, base+"/acme/-/members?role=admin", memberSID, nil)
	if n := strings.Count(admins, `data-testid="org-members-row"`); n != 1 || !strings.Contains(admins, `data-member="ada"`) {
		t.Errorf("admin tab lists %d rows, want ada alone", n)
	}

	// Search matches display names too, and the fragment carries the tabs
	// out of band with counts that follow the search.
	resp, frag := dashboardGet(t, base+"/acme/-/members?q=liddell&sort=role&role=", memberSID, map[string]string{"HX-Request": "true", "HX-Target": "org-members-list"})
	if strings.Contains(frag, "<html") {
		t.Fatal("fragment request rendered the full page")
	}
	for _, want := range []string{`data-member="alice"`, `id="org-members-roles"`, `hx-swap-oob="true"`, `1-1 of 1 member<`} {
		if !strings.Contains(frag, want) {
			t.Errorf("search fragment missing %q", want)
		}
	}
	if got := resp.Header.Get("HX-Replace-Url"); got != "/acme/-/members?q=liddell" {
		t.Errorf("HX-Replace-Url = %q, want the short URL", got)
	}

	_, owner := dashboardGet(t, base+"/acme/-/members", ownerSID, nil)
	if !strings.Contains(owner, `href="/acme/-/settings#members" data-org-members-manage`) {
		t.Error("owner lost the Manage members link")
	}
}

// TestOrgMembers_Access shows the page to members and site admins only: a
// logged-out visitor is sent to log in, a signed-in outsider gets a 404, as
// does a user namespace.
func TestOrgMembers_Access(t *testing.T) {
	t.Parallel()
	base, _, opts := dashboardFixture(t, 0, 1)
	_, outsiderSID := orgHomeUser(t, opts, "otto", "")
	adminID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: adminID, Handle: "root", IsAdmin: true, CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add(root): %v", err)
	}
	adminSID := randID(t)
	opts.Sessions.Put(context.Background(), adminSID, sessions.Session{UserULID: adminID, CSRFToken: "csrf-root", ExpiresAt: time.Now().Add(time.Hour)})

	if code, loc := orgMembersStatus(t, base+"/acme/-/members", ""); code != http.StatusFound || !strings.HasPrefix(loc, "/login?next=") {
		t.Errorf("anonymous = %d %q, want a redirect to login", code, loc)
	}
	if code, _ := orgMembersStatus(t, base+"/acme/-/members", outsiderSID); code != http.StatusNotFound {
		t.Errorf("outsider = %d, want 404", code)
	}
	if code, _ := orgMembersStatus(t, base+"/alice/-/members", adminSID); code != http.StatusNotFound {
		t.Errorf("user namespace = %d, want 404", code)
	}
	_, html := dashboardGet(t, base+"/acme/-/members", adminSID, nil)
	if !strings.Contains(html, `data-member="alice"`) || !strings.Contains(html, `data-org-members-manage`) {
		t.Error("site admin view missing the members or the Manage link")
	}
}

// TestOrgMembers_Leave: a member leaves from the members page and lands on
// the dashboard; the org's only owner sees Leave disabled, and a forced
// post comes back with the reason; an outsider gets a 404.
func TestOrgMembers_Leave(t *testing.T) {
	t.Parallel()
	base, ownerSID, opts := dashboardFixture(t, 0, 1)
	mia, miaSID := orgHomeUser(t, opts, "mia", registry.OrgRoleMember)
	_, outsiderSID := orgHomeUser(t, opts, "otto", "")

	_, page := dashboardGet(t, base+"/acme/-/members", miaSID, nil)
	if !strings.Contains(page, `hx-post="/acme/-/members/leave"`) || !strings.Contains(page, `data-org-members-leave-confirm>Leave @acme</button>`) {
		t.Fatal("member's members page has no Leave confirm")
	}
	_, owner := dashboardGet(t, base+"/acme/-/members", ownerSID, nil)
	if !strings.Contains(owner, `data-org-members-leave-blocked`) || strings.Contains(owner, `data-org-members-leave-confirm`) {
		t.Error("sole owner's Leave should be disabled")
	}

	resp, _ := postForm(t, base, "/acme/-/members/leave", miaSID, "csrf-mia", url.Values{}, true)
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("HX-Redirect") != "/" {
		t.Fatalf("leave = %d HX-Redirect %q, want 204 to /", resp.StatusCode, resp.Header.Get("HX-Redirect"))
	}
	if _, still := opts.OrgMembers.Get(context.Background(), "acme", mia); still {
		t.Fatal("mia is still a member after leaving")
	}
	if code, _ := orgMembersStatus(t, base+"/acme/-/members", miaSID); code != http.StatusNotFound {
		t.Errorf("members page after leaving = %d, want 404", code)
	}

	resp, _ = postForm(t, base, "/acme/-/members/leave", ownerSID, "csrf-fixture-token", url.Values{}, true)
	if got := resp.Header.Get("HX-Redirect"); got != "/acme/-/members?err=last_owner" {
		t.Fatalf("sole owner leave HX-Redirect = %q, want the members page with last_owner", got)
	}
	_, refused := dashboardGet(t, base+"/acme/-/members?err=last_owner", ownerSID, nil)
	if !strings.Contains(refused, `data-org-members-error>You&#39;re the only owner. Make someone else an owner before you leave.</div>`) {
		t.Error("members page doesn't explain the last-owner refusal")
	}

	resp, _ = postForm(t, base, "/acme/-/members/leave", outsiderSID, "csrf-otto", url.Values{}, true)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("outsider leave = %d, want 404", resp.StatusCode)
	}
}

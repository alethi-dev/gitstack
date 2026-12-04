package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/views"
)

// page GETs the org settings page as handle and returns the body.
func (f *orgSettingsFixture) page(t *testing.T, handle, path string) string {
	t.Helper()
	resp := f.get(t, handle, path)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s as %s = %d; want 200", path, handle, resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

// inlineRole posts an instant role change (the select's htmx post) and
// returns the fragment it answers with.
func (f *orgSettingsFixture) inlineRole(t *testing.T, actor, member, role string) string {
	t.Helper()
	form := url.Values{"role": {role}, "inline": {"1"}}
	req, _ := http.NewRequest(http.MethodPost, f.base+"/acme/-/settings/members/"+member+"/role", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[actor]})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST role: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("inline role POST = %d: %s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("HX-Redirect"); loc != "" {
		t.Fatalf("inline role POST redirected to %q; want a fragment", loc)
	}
	return string(body)
}

func TestOrgSettings_LayoutAndRail(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)
	html := f.page(t, "olivia", "/acme/-/settings")
	for _, want := range []string{
		`data-settings-page`,
		`aria-label="Organization settings sections"`,
		`id="settings-rail-members"`,
		`aria-current="location"`,
		`id="members"`,
		`id="billing"`,
		`>Organization home</a>`,
		`href="/settings"`,
		`/static/settings.js`,
		// The viewer's own row is tagged.
		`>you</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(html, "<script>") {
		t.Error("org settings page carries an inline script")
	}
}

// TestOrgSettings_InstantRoleSave pins the select's save-on-change post: the
// member list comes back in place, the changed row marked Saved, and a
// refusal comes back on that row instead.
func TestOrgSettings_InstantRoleSave(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)

	frag := f.inlineRole(t, "olivia", "mia", "admin")
	if role, _ := f.role(t, "mia"); role != registry.OrgRoleAdmin {
		t.Fatalf("mia role = %q; want admin", role)
	}
	for _, want := range []string{`id="org-members"`, `data-member-saved="mia"`, `<option value="admin" selected>admin</option>`} {
		if !strings.Contains(frag, want) {
			t.Errorf("fragment missing %q\n%s", want, frag)
		}
	}
	if strings.Contains(frag, "<html") || strings.Contains(frag, "data-settings-rail") {
		t.Error("fragment carries page chrome")
	}

	// The org admin cannot move an owner; the refusal lands on that row.
	frag = f.inlineRole(t, "adam", "olivia", "member")
	if !strings.Contains(frag, `data-member-error="olivia"`) || !strings.Contains(frag, "Only an organization owner can manage owner roles.") {
		t.Errorf("owner_required error missing from olivia's row\n%s", frag)
	}
	if role, _ := f.role(t, "olivia"); role != registry.OrgRoleOwner {
		t.Fatalf("olivia role = %q; want owner", role)
	}

	// The sole owner cannot demote themselves either.
	frag = f.inlineRole(t, "olivia", "olivia", "member")
	if !strings.Contains(frag, `data-member-error="olivia"`) || !strings.Contains(frag, "must keep at least one owner") {
		t.Errorf("last_owner error missing from olivia's row\n%s", frag)
	}

	// Without the inline marker (the no-JS Update button), the post still
	// redirects back to the page.
	target := f.post(t, "olivia", "/acme/-/settings/members/mia/role", url.Values{"role": {"member"}})
	if target != "/acme/-/settings" {
		t.Fatalf("no-JS role change redirect = %q", target)
	}
}

// TestOrgSettings_LocksShownUpFront proves the page does not offer the
// controls the server would refuse: an org admin sees owner rows locked, and
// the only owner's row cannot be demoted or removed.
func TestOrgSettings_LocksShownUpFront(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)

	owner := f.page(t, "olivia", "/acme/-/settings")
	if !strings.Contains(owner, `data-member-last-owner="olivia"`) || !strings.Contains(owner, "Only owner. Add another owner first.") {
		t.Error("sole owner's row is missing the last-owner note")
	}
	if strings.Contains(owner, `data-remove-member="olivia"`) {
		t.Error("sole owner's row offers Remove")
	}
	if !strings.Contains(owner, `data-remove-member="mia"`) {
		t.Error("member row is missing Remove")
	}

	admin := f.page(t, "adam", "/acme/-/settings")
	if !strings.Contains(admin, "Only owners can change owners") {
		t.Error("admin view is missing the owner lock note")
	}
	if strings.Contains(admin, `data-remove-member="olivia"`) || strings.Contains(admin, `aria-label="Remove @olivia"`) {
		t.Error("admin view offers to remove an owner")
	}
	if strings.Contains(admin, "Only owner. Add another owner first.") {
		t.Error("admin view shows the last-owner note instead of the owner lock")
	}

	// A second owner lifts the last-owner lock for both.
	f.post(t, "olivia", "/acme/-/settings/members/mia/role", url.Values{"role": {"owner"}})
	owner = f.page(t, "olivia", "/acme/-/settings")
	if strings.Contains(owner, "data-member-last-owner") {
		t.Error("last-owner lock still shown with two owners")
	}
	if !strings.Contains(owner, `data-remove-member="olivia"`) {
		t.Error("owner row lost Remove with two owners")
	}
}

// TestOrgSettings_RemoveRefusalOnRow proves a refused remove comes back as
// an error on that member's row.
func TestOrgSettings_RemoveRefusalOnRow(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)
	target := f.post(t, "adam", "/acme/-/settings/members/olivia/remove", url.Values{})
	if target != "/acme/-/settings?err=owner_required&member=olivia" {
		t.Fatalf("redirect = %q", target)
	}
	html := f.page(t, "adam", target)
	if !strings.Contains(html, `data-member-error="olivia"`) {
		t.Error("refusal missing from olivia's row")
	}
	if strings.Contains(html, "data-org-add-error") {
		t.Error("row refusal also rendered under the add form")
	}

	// The confirm strip carries the approved copy and the only real post.
	html = f.page(t, "olivia", "/acme/-/settings")
	if !strings.Contains(html, `data-confirm-remove-member="mia"`) {
		t.Error("confirm strip missing its remove post for mia")
	}
	text := htmltest.Parse(t, html).Text()
	for _, want := range []string{
		"Remove @mia from acme?",
		"They lose their role in this organization right away. You can add them back later.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("confirm strip missing %q", want)
		}
	}
}

// TestOrgSettings_AddErrorsUnderField pins the add form's inline error.
func TestOrgSettings_AddErrorsUnderField(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)
	html := f.page(t, "olivia", "/acme/-/settings?err=user_not_found")
	for _, want := range []string{`data-org-add-error`, "No GitStack user with that handle.", `aria-invalid="true"`} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

// TestOrgSettings_SeatLimitReplacesAddForm pins the form swap: at the seat
// ceiling on an enforcing server the add form gives way to the callout, with
// an upgrade button for a Free org. An unenforcing server keeps the form.
func TestOrgSettings_SeatLimitReplacesAddForm(t *testing.T) {
	t.Parallel()
	seats := views.CountUsage{Known: true, Used: "3", Limit: "3", AtLimit: true, Percent: 100, Enforced: true}
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.NamespaceCounts = func(context.Context, string) views.NamespaceCounts {
			return views.NamespaceCounts{Seats: seats}
		}
	})
	html := f.page(t, "olivia", "/acme/-/settings")
	if !strings.Contains(html, "data-org-seat-limit") || !strings.Contains(html, "member limit (Free 3, Pro 10)") {
		t.Error("at-the-limit callout missing")
	}
	if strings.Contains(html, "data-org-add-member") {
		t.Error("add form still shown at the seat limit")
	}
	if !strings.Contains(html, "data-org-seat-upgrade") {
		t.Error("Free org at the limit is missing Upgrade to Pro")
	}
	if !strings.Contains(html, "3 of 3 seats, at the limit") {
		t.Error("rail line missing the at-the-limit status")
	}

	seats.Enforced = false
	html = f.page(t, "olivia", "/acme/-/settings")
	if !strings.Contains(html, "data-org-add-member") || strings.Contains(html, "data-org-seat-limit") {
		t.Error("unenforcing server should keep the add form")
	}

	// A refusal the gate just made shows the callout regardless.
	html = f.page(t, "olivia", "/acme/-/settings?err=seat_limit")
	if !strings.Contains(html, "data-org-seat-limit") {
		t.Error("seat_limit refusal did not show the callout")
	}
}

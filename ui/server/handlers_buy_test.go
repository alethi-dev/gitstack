package server_test

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// buyCheckoutURL is the fixed URL the fixture's StartCheckout stub returns.
const buyCheckoutURL = "https://checkout.example/test-session"

// buyCheckoutCall records one call the fixture's StartCheckout stub was
// invoked with.
type buyCheckoutCall struct {
	ns, actorULID, actorEmail, interval string
	seats                               int64
}

// buyFixture seeds the "acme" org with an owner, an org admin, a plain
// member, an unaffiliated user, and a site admin, each with a live session --
// the same cast as handlers_org_settings_test.go's orgSettingsFixture, but
// copied rather than shared: this file's concern (checkout authorization and
// StartCheckout wiring) is different, and coupling the two fixtures would buy
// nothing. Every seeded user also gets an Email, since asserting
// StartCheckout's actorEmail argument needs a real value; orgSettingsFixture
// never set one because org settings tests never needed it.
type buyFixture struct {
	opts uiserver.Options
	base string
	sids map[string]string
	uids map[string]string

	// calls records every invocation of the StartCheckout stub, in order.
	calls *[]buyCheckoutCall
	// checkoutErr, when set, is what the StartCheckout stub fails with.
	checkoutErr *error
}

func newBuyFixture(t *testing.T) *buyFixture {
	t.Helper()
	calls := &[]buyCheckoutCall{}
	checkoutErr := new(error)
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.StartCheckout = func(_ context.Context, ns, actorULID, actorEmail, interval string, seats int64) (string, error) {
			*calls = append(*calls, buyCheckoutCall{
				ns: ns, actorULID: actorULID, actorEmail: actorEmail, interval: interval, seats: seats,
			})
			if *checkoutErr != nil {
				return "", *checkoutErr
			}
			return buyCheckoutURL, nil
		}
	})
	f := &buyFixture{opts: opts, base: hs.URL, sids: map[string]string{}, uids: map[string]string{}, calls: calls, checkoutErr: checkoutErr}

	addUser := func(handle string, isAdmin bool) string {
		t.Helper()
		uid, _ := ulid.New()
		if err := opts.Users.Add(context.Background(), users.User{
			ULID: uid, Handle: handle, Email: handle + "@example.com", IsAdmin: isAdmin,
			CreatedAt: "2026-07-10T00:00:00Z",
		}); err != nil {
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

// setTier sets ns's stored plan tier directly through the real *plans.Store
// wired by testutil.NewTestServerWithOptions -- no fake PlanReader needed.
func (f *buyFixture) setTier(t *testing.T, ns string, tier plans.Tier) {
	t.Helper()
	store, ok := f.opts.Plans.(*plans.Store)
	if !ok {
		t.Fatalf("opts.Plans is %T; want *plans.Store", f.opts.Plans)
	}
	if err := store.Set(context.Background(), ns, tier); err != nil {
		t.Fatalf("Plans.Set(%s, %s): %v", ns, tier, err)
	}
}

// postCheckout issues a POST /buy/checkout as handle (or anonymously when
// handle is ""), and reports the response status plus whichever redirect
// header applies: Location for a plain request, HX-Redirect for an htmx one.
// Unlike orgSettingsFixture's `post`, this must report non-204 outcomes too
// (a 302 login bounce, a 404, or a 303 to the external checkout URL), so it
// does not assert a status code itself -- callers check it.
func (f *buyFixture) postCheckout(t *testing.T, handle string, form url.Values, htmx bool) (status int, redirect string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.base+"/buy/checkout", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	if handle != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /buy/checkout as %q (htmx=%v): %v", handle, htmx, err)
	}
	defer resp.Body.Close()
	if htmx {
		return resp.StatusCode, resp.Header.Get("HX-Redirect")
	}
	return resp.StatusCode, resp.Header.Get("Location")
}

// buyForm builds the POST /buy/checkout form body.
func buyForm(ns, interval string) url.Values {
	return url.Values{"ns": {ns}, "interval": {interval}}
}

// TestBuyCheckout_AccessControl pins the authorization matrix on POST
// /buy/checkout: anonymous gets bounced to login, and every other rejected
// actor gets a 404 that reveals nothing about which namespaces exist or who
// manages them (the same "hide existence" posture as org settings). None of
// these should ever reach StartCheckout.
func TestBuyCheckout_AccessControl(t *testing.T) {
	t.Parallel()
	f := newBuyFixture(t)

	wantLoginTarget := "/login?next=" + url.QueryEscape("/buy")

	// Anonymous: plain POST -> 302 to login; htmx POST -> 204 + HX-Redirect
	// to the same target.
	if status, location := f.postCheckout(t, "", buyForm("acme", "monthly"), false); status != http.StatusFound || location != wantLoginTarget {
		t.Errorf("anonymous plain POST = %d %q; want %d %q", status, location, http.StatusFound, wantLoginTarget)
	}
	if status, hxRedirect := f.postCheckout(t, "", buyForm("acme", "monthly"), true); status != http.StatusNoContent || hxRedirect != wantLoginTarget {
		t.Errorf("anonymous htmx POST = %d %q; want %d %q", status, hxRedirect, http.StatusNoContent, wantLoginTarget)
	}

	// Non-member, member-but-not-admin, and personal-mismatch all 404
	// regardless of request style.
	for _, tc := range []struct{ name, handle, ns string }{
		{"non-member", "outsider", "acme"},
		{"member-not-admin", "mia", "acme"},
		{"personal-mismatch", "outsider", "olivia"},
	} {
		for _, htmx := range []bool{false, true} {
			if status, _ := f.postCheckout(t, tc.handle, buyForm(tc.ns, "monthly"), htmx); status != http.StatusNotFound {
				t.Errorf("%s (htmx=%v) = %d; want %d", tc.name, htmx, status, http.StatusNotFound)
			}
		}
	}

	if got := len(*f.calls); got != 0 {
		t.Fatalf("StartCheckout calls = %d; want 0\n%+v", got, *f.calls)
	}
}

// TestBuyCheckout_AuthorizedProceedsToCheckout pins that every actor
// buyAuthorized allows -- the namespace's own user, an org owner/admin, and a
// site admin acting on an org they don't belong to -- reaches StartCheckout
// with the right arguments, for both the plain and htmx response styles.
func TestBuyCheckout_AuthorizedProceedsToCheckout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		handle    string
		ns        string
		wantSeats int64
	}{
		{"org owner", "olivia", "acme", 3}, // olivia + adam + mia
		{"org admin", "adam", "acme", 3},
		{"site admin, not a member", "root", "acme", 3},
		{"personal namespace", "olivia", "olivia", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuyFixture(t)

			status, location := f.postCheckout(t, tc.handle, buyForm(tc.ns, "monthly"), false)
			if status != http.StatusSeeOther || location != buyCheckoutURL {
				t.Fatalf("plain POST = %d %q; want %d %q", status, location, http.StatusSeeOther, buyCheckoutURL)
			}
			if got := len(*f.calls); got != 1 {
				t.Fatalf("StartCheckout calls after plain POST = %d; want 1\n%+v", got, *f.calls)
			}
			wantCall := buyCheckoutCall{
				ns: tc.ns, actorULID: f.uids[tc.handle], actorEmail: tc.handle + "@example.com",
				interval: "monthly", seats: tc.wantSeats,
			}
			if got := (*f.calls)[0]; got != wantCall {
				t.Errorf("StartCheckout call = %+v; want %+v", got, wantCall)
			}

			status, hxRedirect := f.postCheckout(t, tc.handle, buyForm(tc.ns, "monthly"), true)
			if status != http.StatusNoContent || hxRedirect != buyCheckoutURL {
				t.Fatalf("htmx POST = %d %q; want %d %q", status, hxRedirect, http.StatusNoContent, buyCheckoutURL)
			}
			if got := len(*f.calls); got != 2 {
				t.Fatalf("StartCheckout calls after htmx POST = %d; want 2\n%+v", got, *f.calls)
			}
		})
	}
}

// TestBuyCheckout_RejectsAlreadyPaidNamespace pins the server-side tier
// re-check: an authorized actor posting for a namespace already on Pro or
// Max is bounced to /buy?err=already_paid without ever reaching
// StartCheckout -- the POST-path enforcement backing buyNamespaceOption's
// disabled radio (a tampered POST could otherwise still start a real
// Checkout Session and let the webhook downgrade a Max namespace to Pro).
func TestBuyCheckout_RejectsAlreadyPaidNamespace(t *testing.T) {
	t.Parallel()
	wantTarget := "/buy?err=already_paid"

	for _, tc := range []struct {
		name   string
		ns     string
		handle string
		tier   plans.Tier
	}{
		{"org already pro", "acme", "olivia", plans.TierPro},
		{"org already max", "acme", "olivia", plans.TierMax},
		{"personal already pro", "olivia", "olivia", plans.TierPro},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuyFixture(t)
			f.setTier(t, tc.ns, tc.tier)

			if status, location := f.postCheckout(t, tc.handle, buyForm(tc.ns, "monthly"), false); status != http.StatusSeeOther || location != wantTarget {
				t.Errorf("plain POST = %d %q; want %d %q", status, location, http.StatusSeeOther, wantTarget)
			}
			if status, hxRedirect := f.postCheckout(t, tc.handle, buyForm(tc.ns, "monthly"), true); status != http.StatusNoContent || hxRedirect != wantTarget {
				t.Errorf("htmx POST = %d %q; want %d %q", status, hxRedirect, http.StatusNoContent, wantTarget)
			}
			if got := len(*f.calls); got != 0 {
				t.Fatalf("StartCheckout calls = %d; want 0\n%+v", got, *f.calls)
			}
		})
	}

	// Control: the same two namespaces, left at the default free tier, still
	// let their authorized actor proceed to checkout -- proving the
	// rejections above are tier-specific, not a blanket refusal.
	for _, tc := range []struct{ name, ns, handle string }{
		{"org control", "acme", "olivia"},
		{"personal control", "olivia", "olivia"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuyFixture(t)

			status, location := f.postCheckout(t, tc.handle, buyForm(tc.ns, "monthly"), false)
			if status != http.StatusSeeOther || location != buyCheckoutURL {
				t.Errorf("control plain POST = %d %q; want %d %q", status, location, http.StatusSeeOther, buyCheckoutURL)
			}
			if got := len(*f.calls); got != 1 {
				t.Fatalf("control StartCheckout calls = %d; want 1\n%+v", got, *f.calls)
			}
		})
	}
}

// TestBuyCheckout_RefusesStaffManagedNamespace pins the checkout refusal for
// a namespace whose plan row is manual (staff-managed): the Stripe webhook
// never writes over a manual row, so a payment there would leave the
// namespace free. The refusal holds at free (a revoked comp or a freeze),
// and a Stripe-managed free row (a lapsed subscription) still checks out.
func TestBuyCheckout_RefusesStaffManagedNamespace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		managedBy string
		want      string
		wantCalls int
	}{
		{"manual free row is refused", plans.ManagedManual, "/buy?err=staff_managed", 0},
		{"stripe free row proceeds", plans.ManagedStripe, buyCheckoutURL, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuyFixture(t)
			store := f.opts.Plans.(*plans.Store)
			if err := store.SetManaged(context.Background(), "acme", plans.TierFree, tc.managedBy); err != nil {
				t.Fatalf("SetManaged: %v", err)
			}
			if status, location := f.postCheckout(t, "olivia", buyForm("acme", "monthly"), false); status != http.StatusSeeOther || location != tc.want {
				t.Errorf("plain POST = %d %q; want %d %q", status, location, http.StatusSeeOther, tc.want)
			}
			if tc.wantCalls == 0 {
				if status, hx := f.postCheckout(t, "olivia", buyForm("acme", "monthly"), true); status != http.StatusNoContent || hx != tc.want {
					t.Errorf("htmx POST = %d %q; want %d %q", status, hx, http.StatusNoContent, tc.want)
				}
			}
			if got := len(*f.calls); got != tc.wantCalls {
				t.Fatalf("StartCheckout calls = %d; want %d\n%+v", got, tc.wantCalls, *f.calls)
			}
		})
	}
}

// TestBuyCheckout_PaidSupersededSessionGoesToAlreadyPaid pins the UI side of
// httpapi.ErrCheckoutAlreadyPaid: when StartCheckout finds the namespace's
// previous session was paid moments ago (the plan has not flipped yet), the
// user lands on the already-paid banner, not the generic failure one.
func TestBuyCheckout_PaidSupersededSessionGoesToAlreadyPaid(t *testing.T) {
	t.Parallel()
	f := newBuyFixture(t)
	*f.checkoutErr = fmt.Errorf("start checkout: %w", billing.ErrCheckoutSessionCompleted)
	if status, location := f.postCheckout(t, "olivia", buyForm("olivia", "monthly"), false); status != http.StatusSeeOther || location != "/buy?err=already_paid" {
		t.Errorf("plain POST = %d %q; want 303 /buy?err=already_paid", status, location)
	}
}

// TestBuyStaffManagedBanner pins the copy the refusal above lands on.
func TestBuyStaffManagedBanner(t *testing.T) {
	t.Parallel()
	f := newBuyFixture(t)
	_, _, body := f.getBuy(t, "olivia", "?err=staff_managed")
	if !strings.Contains(html.UnescapeString(body), "managed by GitStack staff") {
		t.Errorf("staff-managed banner missing:\n%s", body)
	}
}

// getBuy issues a GET /buy<query> as handle (anonymously when handle is "")
// and returns the status, the Location header, and the body.
func (f *buyFixture) getBuy(t *testing.T, handle, query string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, f.base+"/buy"+query, nil)
	if handle != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /buy%s as %q: %v", query, handle, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(body)
}

// TestBuyEnterpriseLeadTrigger pins the whole trigger rule for the #224
// Enterprise-first state: a paid ?ns= the viewer manages, or nothing left to
// buy, and today's purchase form in every other case.
//
// olivia manages exactly two namespaces: her personal handle and acme.
func TestBuyEnterpriseLeadTrigger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		paid     map[string]plans.Tier
		query    string
		wantLead bool
		wantCopy string
	}{
		{
			name:     "free namespace, no reason: today's form",
			query:    "",
			wantLead: false,
		},
		{
			name:     "paid ns named by the refusal",
			paid:     map[string]plans.Tier{"acme": plans.TierPro},
			query:    "?ns=acme&reason=private_collaborators",
			wantLead: true,
			wantCopy: "acme is already on a paid plan",
		},
		{
			name:     "free ns named, even though a sibling namespace is paid",
			paid:     map[string]plans.Tier{"acme": plans.TierPro},
			query:    "?ns=olivia&reason=repo_limit",
			wantLead: false,
		},
		{
			name:     "no ns, one namespace paid and one free: still buyable",
			paid:     map[string]plans.Tier{"acme": plans.TierPro},
			query:    "?reason=repo_limit",
			wantLead: false,
		},
		{
			name:     "no ns, every namespace paid",
			paid:     map[string]plans.Tier{"acme": plans.TierPro, "olivia": plans.TierMax},
			query:    "?reason=repo_limit",
			wantLead: true,
			wantCopy: "Every namespace you manage is already on a paid plan",
		},
		{
			name:     "ns the viewer does not manage is ignored, falls through to the all-paid rule",
			paid:     map[string]plans.Tier{"acme": plans.TierPro, "olivia": plans.TierPro},
			query:    "?ns=someoneelse",
			wantLead: true,
			wantCopy: "Every namespace you manage is already on a paid plan",
		},
		{
			name:     "ns the viewer does not manage, nothing paid: today's form",
			query:    "?ns=someoneelse",
			wantLead: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuyFixture(t)
			for ns, tier := range tc.paid {
				f.setTier(t, ns, tier)
			}
			status, _, body := f.getBuy(t, "olivia", tc.query)
			if status != http.StatusOK {
				t.Fatalf("GET /buy%s = %d; want 200", tc.query, status)
			}
			gotLead := strings.Contains(body, "data-buy-enterprise-lead")
			if gotLead != tc.wantLead {
				t.Fatalf("enterprise lead = %v; want %v\n%s", gotLead, tc.wantLead, body)
			}
			if tc.wantCopy != "" && !strings.Contains(body, tc.wantCopy) {
				t.Errorf("missing lead copy %q in:\n%s", tc.wantCopy, body)
			}
			if !tc.wantLead && !strings.Contains(body, "data-buy-submit") {
				t.Errorf("non-lead page lost its purchase form:\n%s", body)
			}
		})
	}
}

// buyNSRadioRe matches the namespace picker's radio inputs so a test can ask
// which one is checked and whether it is also disabled.
var buyNSRadioRe = regexp.MustCompile(`<input type="radio" name="ns" value="([^"]*)"([^>]*)>`)

// TestBuyPreselectSkipsPaidNamespace pins that ?ns= naming an already-paid
// namespace does not preselect its disabled radio. A disabled control is not
// a successful control, so a checked-and-disabled row means the browser posts
// no ns at all and "Continue to payment" 404s with no visible feedback. R619
// and R620 are the first producers of a ?ns= that can name a paid namespace,
// which is what makes this reachable.
func TestBuyPreselectSkipsPaidNamespace(t *testing.T) {
	t.Parallel()
	f := newBuyFixture(t)
	f.setTier(t, "acme", plans.TierPro) // olivia's personal handle stays free

	_, _, body := f.getBuy(t, "olivia", "?ns=acme&reason=private_collaborators")
	if !strings.Contains(body, "data-buy-submit") {
		t.Fatalf("purchase form missing; this test no longer exercises the trap:\n%s", body)
	}
	ms := buyNSRadioRe.FindAllStringSubmatch(body, -1)
	if len(ms) != 2 {
		t.Fatalf("want 2 ns radios, got %d:\n%s", len(ms), body)
	}
	checked := ""
	for _, m := range ms {
		if !strings.Contains(m[2], "checked") {
			continue
		}
		if checked != "" {
			t.Fatalf("more than one checked ns radio:\n%s", body)
		}
		checked = m[1]
		if strings.Contains(m[2], "disabled") {
			t.Fatalf("checked ns radio %q is disabled, so the form posts no ns:\n%s", m[1], body)
		}
	}
	if checked != "olivia" {
		t.Errorf("checked ns radio = %q; want the free sibling %q", checked, "olivia")
	}
	if !strings.Contains(body, "acme is already on a paid plan") {
		t.Errorf("preselect fix must not change which namespace the lead names:\n%s", body)
	}
}

// TestBuyEnterpriseLeadDoesNotNameAnUnrelatedNamespace pins that a ?ns= the
// viewer does not manage never causes the lead to name the viewer's OWN
// namespace. outsider belongs to no org, so their only option is their
// personal handle. An owners.toml repo-admin grant confers no org role
// (authz.CanAdmin vs buyNamespaceOptions), so a member-cap refusal on acme
// really can land such a viewer here, and the card must not claim their own
// namespace is the one that will not benefit from Pro.
func TestBuyEnterpriseLeadDoesNotNameAnUnrelatedNamespace(t *testing.T) {
	t.Parallel()
	f := newBuyFixture(t)
	f.setTier(t, "outsider", plans.TierPro)

	_, _, body := f.getBuy(t, "outsider", "?ns=acme&reason=private_collaborators")
	if !strings.Contains(body, "data-buy-enterprise-lead") {
		t.Fatalf("no enterprise lead for a viewer whose only namespace is paid:\n%s", body)
	}
	if strings.Contains(body, "outsider is already on a paid plan") {
		t.Errorf("lead named the viewer's own namespace for a refusal about acme:\n%s", body)
	}
	if !strings.Contains(body, "Every namespace you manage is already on a paid plan") {
		t.Errorf("lead lost its plural fallback copy:\n%s", body)
	}
	if !strings.Contains(body, "You have reached the number of members your current plan allows") {
		t.Errorf("lead dropped the limit sentence:\n%s", body)
	}
}

// TestBuyReasonIsUntrusted proves criterion D of #224: ?reason= is a query
// param anyone can craft, so an unrecognized value must produce generic copy
// and must never appear in the rendered page in any form.
//
// END TO END, NOT A LAYER GUARD. This asserts the composed outcome and would
// still pass if plans.ParseFeature stopped validating, because buyLimitSentence
// is a closed switch that absorbs an unknown Feature downstream (verified by
// mutation: a pass-through ParseFeature leaves this test green). The two layers
// are guarded independently and neither test substitutes for this one or for
// each other: plans.TestParseFeature covers the parse (it fails seven ways
// under that same mutation) and TestBuyLimitSentenceRejectsUnknown covers the
// render. Do not delete either believing this test subsumes it.
func TestBuyReasonIsUntrusted(t *testing.T) {
	t.Parallel()
	for _, junk := range []string{
		`<script>alert(1)</script>`,
		`"><img src=x onerror=alert(1)>`,
		"member_cap",
		"REPO_LIMIT",
		"repo_limit; DROP TABLE plans",
		strings.Repeat("a", 4096),
	} {
		f := newBuyFixture(t)
		f.setTier(t, "acme", plans.TierPro)
		status, _, body := f.getBuy(t, "olivia", "?ns=acme&reason="+url.QueryEscape(junk))
		if status != http.StatusOK {
			t.Fatalf("GET /buy with junk reason = %d; want 200", status)
		}
		// Neither the raw value nor its HTML-escaped rendering may appear.
		for _, form := range []string{junk, html.EscapeString(junk)} {
			if strings.Contains(body, form) {
				t.Errorf("junk reason %q reached the page as %q", junk, form)
			}
		}
		// The page still works: the Enterprise lead fires on the tier alone,
		// it just declines to name a limit it cannot identify.
		if !strings.Contains(body, "data-buy-enterprise-lead") {
			t.Errorf("junk reason suppressed the enterprise lead for a paid namespace:\n%s", body)
		}
		if strings.Contains(body, "data-buy-limit-reason") {
			t.Errorf("junk reason %q still rendered a limit sentence:\n%s", junk, body)
		}
	}
}

// TestBuyRecognizedReasonNamesTheLimit pins that a reason from the real gate
// vocabulary does reach the page as product copy -- the positive control for
// the test above, and criterion C of #224.
func TestBuyRecognizedReasonNamesTheLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ reason, want string }{
		{"repo_limit", "This namespace has reached its fair-use repository limit. Email dev@alethi.dev to raise it."},
		{"private_collaborators", "You have reached the number of members your current plan allows access to your private repos."},
		{"namespace_writable", "This namespace is over its plan storage quota, so writes to it are paused. Export repos you want to keep, delete repos to get under the limit, or email dev@alethi.dev to raise it."},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			f := newBuyFixture(t)
			f.setTier(t, "acme", plans.TierPro)
			_, _, body := f.getBuy(t, "olivia", "?ns=acme&reason="+tc.reason)
			if !strings.Contains(body, tc.want) {
				t.Errorf("missing %q in:\n%s", tc.want, body)
			}
		})
	}
}

// TestBuyAnonymousPreservesQuery pins that the signed-out round trip keeps
// ?ns= and ?reason=: a refusal that bounces a logged-out user through /login
// otherwise delivers them to a generic purchase form.
func TestBuyAnonymousPreservesQuery(t *testing.T) {
	t.Parallel()
	f := newBuyFixture(t)
	query := "?ns=acme&reason=repo_limit"
	status, location, _ := f.getBuy(t, "", query)
	want := "/login?next=" + url.QueryEscape("/buy"+query)
	if status != http.StatusFound || location != want {
		t.Fatalf("anonymous GET /buy%s = %d %q; want %d %q", query, status, location, http.StatusFound, want)
	}
	// A bare /buy still round-trips exactly as before.
	status, location, _ = f.getBuy(t, "", "")
	if want := "/login?next=" + url.QueryEscape("/buy"); status != http.StatusFound || location != want {
		t.Fatalf("anonymous GET /buy = %d %q; want %d %q", status, location, http.StatusFound, want)
	}
}

// TestBuyPickerStaffManagedNamespace pins the GET side of the staff-managed
// gate: the row is disabled and says why (not "Current plan", which would
// claim it is paid), it never triggers the Enterprise lead, and when nothing
// is left to buy the submit button gives way to a contact note instead of a
// form that would post no ns.
func TestBuyPickerStaffManagedNamespace(t *testing.T) {
	t.Parallel()
	t.Run("one staff-managed, one buyable", func(t *testing.T) {
		f := newBuyFixture(t)
		f.setTier(t, "acme", plans.TierFree) // manual free row: staff-managed
		_, _, body := f.getBuy(t, "olivia", "?ns=acme&reason=repo_limit")
		if strings.Contains(body, "data-buy-enterprise-lead") {
			t.Fatalf("staff-managed ns must not trigger the Enterprise lead:\n%s", body)
		}
		if !strings.Contains(body, "data-buy-staff-managed") || !strings.Contains(body, "Plan managed by GitStack staff") {
			t.Fatalf("staff-managed row reason missing:\n%s", body)
		}
		for _, m := range buyNSRadioRe.FindAllStringSubmatch(body, -1) {
			disabled := strings.Contains(m[2], "disabled")
			if want := m[1] == "acme"; disabled != want {
				t.Errorf("radio %q disabled = %v; want %v", m[1], disabled, want)
			}
			if m[1] == "olivia" && !strings.Contains(m[2], "checked") {
				t.Errorf("free sibling olivia not preselected:\n%s", body)
			}
		}
		if !strings.Contains(body, "data-buy-submit") {
			t.Errorf("purchase form lost its submit with a buyable namespace left:\n%s", body)
		}
	})
	t.Run("nothing buyable", func(t *testing.T) {
		f := newBuyFixture(t)
		f.setTier(t, "acme", plans.TierFree)
		f.setTier(t, "olivia", plans.TierPro)
		_, _, body := f.getBuy(t, "olivia", "")
		if strings.Contains(body, "data-buy-enterprise-lead") {
			t.Fatalf("a staff-managed ns is not paid; the all-paid lead must not fire:\n%s", body)
		}
		if strings.Contains(body, "data-buy-submit") || !strings.Contains(body, "data-buy-nothing-buyable") {
			t.Fatalf("want the contact note instead of a dead submit button:\n%s", body)
		}
	})
}

// While the trial of private repos is switched off (settings.PrivateTrial),
// /buy drops its reason: nothing is held to the trial.
func TestBuyDropsTrialReasonWhileTrialOff(t *testing.T) {
	t.Parallel()
	f := newBuyFixture(t)
	_, _, body := f.getBuy(t, "olivia", "?ns=olivia&reason=private_trial")
	if strings.Contains(body, "The trial of private repos has ended") {
		t.Errorf("/buy shows the trial reason while the trial is off:\n%s", body)
	}
}

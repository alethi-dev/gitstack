package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// seedInviteUser adds a user and a live session, returning (user, session id).
func seedInviteUser(t *testing.T, opts server.Options, handle string, admin bool) (*users.User, string) {
	t.Helper()
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID: uid, Handle: handle, CreatedAt: "2026-07-16T00:00:00Z", IsAdmin: admin,
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	u, _ := opts.Users.ByULID(context.Background(), uid)
	sid := "sess-" + handle
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: uid, CSRFToken: "csrf-" + handle, ExpiresAt: time.Now().Add(time.Hour),
	})
	return u, sid
}

func getWithSession(t *testing.T, base, path, sid string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+path, nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

// postForm posts an urlencoded form with the session cookie and CSRF header
// (the invites forms post through htmx, which attaches X-CSRF-Token).
func postForm(t *testing.T, base, path, sid, csrf string, form url.Values, htmx bool) (*http.Response, string) {
	return postFormWithHost(t, base, path, sid, csrf, form, htmx, "")
}

func postFormWithHost(t *testing.T, base, path, sid, csrf string, form url.Values, htmx bool, host string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+path, strings.NewReader(form.Encode()))
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", csrf)
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func TestSettingsInvites_CreateRejectsUntrustedHostWithoutPublicURL(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	resp, body := postFormWithHost(t, hs.URL, "/settings/invites", sid, "csrf-alice",
		url.Values{"email": {"friend@example.com"}}, true, "attacker.example")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "Invite links are unavailable. Contact the server administrator.") {
		t.Errorf("body missing trusted URL error; body=%s", body)
	}
	if strings.Contains(body, "attacker.example") {
		t.Errorf("response contains untrusted host; body=%s", body)
	}
	list, err := opts.Invites.ListByInviter(context.Background(), alice.ULID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("created %d invites despite untrusted host; want 0", len(list))
	}
}

func TestSettingsInvites_CreateUsesConfiguredPublicURL(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.PublicURL = "https://gitstack.example"
	})
	_, sid := seedInviteUser(t, opts, "alice", false)

	resp, body := postFormWithHost(t, hs.URL, "/settings/invites", sid, "csrf-alice",
		url.Values{"email": {"friend@example.com"}}, true, "attacker.example")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "https://gitstack.example/invite/") {
		t.Errorf("response missing configured public URL; body=%s", body)
	}
	if strings.Contains(body, "attacker.example") {
		t.Errorf("response contains untrusted host; body=%s", body)
	}
}

func TestSettingsInvites_AnonymousRedirectsToLogin(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get(hs.URL + "/settings")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d; want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/login?next=%2Fsettings" {
		t.Errorf("Location = %q", loc)
	}
}

func TestSettingsInvites_ShowsQuotaAndCreateForm(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, sid := seedInviteUser(t, opts, "alice", false)

	resp, html := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body=%s", resp.StatusCode, html)
	}
	if !strings.Contains(html, "10 of 10") {
		t.Errorf("body missing quota display; body=%s", html)
	}
	if !strings.Contains(html, `data-send-invite`) {
		t.Errorf("body missing create form")
	}
	if !strings.Contains(html, `data-no-pending`) {
		t.Errorf("body missing pending empty state")
	}
}

// The section names the ways this server lets an invited person create an
// account, and says so when it has none.
func TestSettingsInvites_IntroNamesTheSignupMethods(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		methods []string
		want    string
	}{
		{"github", []string{"GitHub"}, "They follow the link and create an account with GitHub."},
		{"two", []string{"GitHub", "a passkey"}, "They follow the link and create an account with GitHub or a passkey."},
		{"three", []string{"GitHub", "a passkey", "Acme SSO"}, "They follow the link and create an account with GitHub, a passkey or Acme SSO."},
		{"passkey only", []string{"a passkey"}, "They follow the link and create an account with a passkey."},
		{"none", nil, "This server cannot create an account from an invite yet."},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
				o.InviteSignupMethods = func() []string { return c.methods }
			})
			_, sid := seedInviteUser(t, opts, "alice", false)
			_, html := getWithSession(t, hs.URL, "/settings", sid)
			want := "Invite someone to GitStack. " + c.want + " Links are single-use and expire after 30 days."
			if !strings.Contains(html, want) {
				t.Errorf("intro missing %q", want)
			}
			if strings.Contains(html, "sign in with GitHub") {
				t.Error("intro still says sign in with GitHub")
			}
		})
	}
}

func TestSettingsInvites_CreateShowsOneTimeLinkAndPendingRow(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	resp, html := postForm(t, hs.URL, "/settings/invites", sid, "csrf-alice",
		url.Values{"email": {"friend@example.com"}}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body=%s", resp.StatusCode, html)
	}
	if !strings.Contains(html, "/invite/") {
		t.Errorf("response missing invite link; body=%s", html)
	}
	if !strings.Contains(html, "9 of 10") {
		t.Errorf("quota did not decrement; body=%s", html)
	}
	if !strings.Contains(html, "friend@example.com") {
		t.Errorf("pending row missing email")
	}
	// The banner's Copy button is present, wired by shell.js's delegated
	// data-copy-from listener (loaded by the full page, not the fragment).
	if !strings.Contains(html, `id="invite-link"`) || !strings.Contains(html, `data-copy-from="#invite-link"`) {
		t.Errorf("banner missing copy button; body=%s", html)
	}
	// The link is a live token: analytics never records it.
	htmltest.Parse(t, html).Assert(`.ph-no-capture #invite-link`, `.ph-no-capture [data-copy-from="#invite-link"]`)
	// CSP invariant (d44152c): htmx fragment responses must carry no <script>
	// tags at all. A fresh inline nonce in a fragment can never match the
	// document's CSP header, so htmx's cloned script would be silently
	// blocked and the fragment's behavior would be inert.
	if strings.Contains(html, "<script") {
		t.Errorf("htmx fragment response contains a <script> tag; body=%s", html)
	}
	// The invite exists and is claimable via the raw token in the link.
	list, err := opts.Invites.ListByInviter(context.Background(), alice.ULID)
	if err != nil || len(list) != 1 || list[0].Status != invites.StatusPending {
		t.Fatalf("stored invites = %+v, %v", list, err)
	}
	// Extract the token from the rendered link and Peek it.
	i := strings.Index(html, "/invite/")
	rest := html[i+len("/invite/"):]
	token := rest[:strings.IndexAny(rest, `"'`)]
	if _, err := opts.Invites.Peek(context.Background(), token); err != nil {
		t.Errorf("rendered token not claimable: %v", err)
	}
}

// TestSettingsInvites_DuplicatePendingShowsFormError: creating a second
// invite for an address that already has a live pending invite surfaces the
// dedupe form error and consumes no quota slot.
func TestSettingsInvites_DuplicatePendingShowsFormError(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, sid := seedInviteUser(t, opts, "alice", false)

	resp, html := postForm(t, hs.URL, "/settings/invites", sid, "csrf-alice",
		url.Values{"email": {"friend@example.com"}}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first create status = %d; body=%s", resp.StatusCode, html)
	}
	// Case and whitespace differences still hit the same pending invite.
	resp, html = postForm(t, hs.URL, "/settings/invites", sid, "csrf-alice",
		url.Values{"email": {"  Friend@Example.COM "}}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("duplicate create status = %d; body=%s", resp.StatusCode, html)
	}
	if !strings.Contains(html, "You already have a pending invite for this email address. Revoke it first if you want a fresh link.") {
		t.Errorf("duplicate create did not surface the dedupe error; body=%s", html)
	}
	if strings.Contains(html, "data-invite-created") {
		t.Errorf("duplicate create still rendered a one-time link banner; body=%s", html)
	}
	// The refusal consumed no quota slot: one invite created, nine left.
	if !strings.Contains(html, "9 of 10") {
		t.Errorf("quota after refusal; body=%s", html)
	}
}

// seedInvitedUser provisions an account with invited_by stamped, as the
// OAuth callback does for an invite-admitted signup. No session needed.
func seedInvitedUser(t *testing.T, opts server.Options, handle, invitedBy string) *users.User {
	t.Helper()
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID: uid, Handle: handle, CreatedAt: "2026-07-16T00:00:00Z", InvitedBy: invitedBy,
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	u, _ := opts.Users.ByULID(context.Background(), uid)
	return u
}

// acceptInviteFrom drives the full redemption path for one invite from
// inviter, stamping redeemedBy as the redeemer.
func acceptInviteFrom(t *testing.T, opts server.Options, inviter *users.User, redeemedBy string) {
	t.Helper()
	inv, raw, err := opts.Invites.Create(context.Background(), inviter, "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opts.Invites.Claim(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if err := opts.Invites.CompleteRedemption(context.Background(), inv.ULID, redeemedBy); err != nil {
		t.Fatal(err)
	}
}

// TestSettingsInvites_StatsBlockCounts covers the #172 invite-tree count:
// alice invited bea and cal (both accepted) plus one still-pending invite,
// and bea invited dana. Alice must see 2 accepted and 3 people in her
// subtree, with dana aggregated into the count but never named.
func TestSettingsInvites_StatsBlockCounts(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	bea := seedInvitedUser(t, opts, "bea", alice.ULID)
	acceptInviteFrom(t, opts, alice, bea.ULID)
	cal := seedInvitedUser(t, opts, "cal", alice.ULID)
	acceptInviteFrom(t, opts, alice, cal.ULID)
	dana := seedInvitedUser(t, opts, "dana", bea.ULID)
	acceptInviteFrom(t, opts, bea, dana.ULID)
	if _, _, err := opts.Invites.Create(context.Background(), alice, "pending@example.com"); err != nil {
		t.Fatal(err)
	}

	resp, html := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body=%s", resp.StatusCode, html)
	}
	if !strings.Contains(html, "Accepted · 2") || !strings.Contains(html, "Pending · 1") {
		t.Errorf("list group counts missing; body=%s", html)
	}
	if !strings.Contains(html, `data-invites-transitive>3 people have joined`) {
		t.Errorf("stats block missing transitive count 3; body=%s", html)
	}
	// Direct invitees are named in the accepted table; the depth-2
	// descendant is aggregated into the count, never named.
	if !strings.Contains(html, "@bea") || !strings.Contains(html, "@cal") {
		t.Errorf("direct invitees not named in the accepted table; body=%s", html)
	}
	if strings.Contains(html, "dana") {
		t.Errorf("deeper descendant named on the page; body=%s", html)
	}

	// bea sees only her own branch.
	_, sidBea := seedInviteSession(t, opts, bea)
	_, html = getWithSession(t, hs.URL, "/settings", sidBea)
	if !strings.Contains(html, "Accepted · 1") {
		t.Errorf("bea's accepted count wrong; body=%s", html)
	}
	if !strings.Contains(html, `data-invites-transitive>1 person has joined`) {
		t.Errorf("bea's transitive count wrong; body=%s", html)
	}
}

// TestSettingsInvites_StatsBlockZeroState: a user who never invited anyone
// sees both empty lists and no invite-tree line.
func TestSettingsInvites_StatsBlockZeroState(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, sid := seedInviteUser(t, opts, "hermit", false)

	resp, html := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if !strings.Contains(html, "data-no-pending") || !strings.Contains(html, "data-no-accepted") {
		t.Errorf("zero-state empty lists missing; body=%s", html)
	}
	if strings.Contains(html, "data-invites-transitive") {
		t.Errorf("zero-state shows an invite-tree line; body=%s", html)
	}
}

// seedInviteSession mints a session for an already-provisioned user.
func seedInviteSession(t *testing.T, opts server.Options, u *users.User) (*users.User, string) {
	t.Helper()
	sid := "sess-" + u.Handle
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: u.ULID, CSRFToken: "csrf-" + u.Handle, ExpiresAt: time.Now().Add(time.Hour),
	})
	return u, sid
}

func TestSettingsInvites_QuotaExhaustedShowsContactUs(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	alice, sid := seedInviteUser(t, opts, "alice", false)
	// Distinct addresses: duplicate pending invites per email are refused.
	for i := 0; i < 10; i++ {
		if _, _, err := opts.Invites.Create(context.Background(), alice, fmt.Sprintf("friend%d@example.com", i)); err != nil {
			t.Fatal(err)
		}
	}

	resp, html := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if !strings.Contains(html, "data-invites-exhausted") || !strings.Contains(html, "Contact us") {
		t.Errorf("exhausted state missing contact-us hint; body=%s", html)
	}
	if strings.Contains(html, `data-send-invite`) {
		t.Errorf("create form still rendered at zero quota")
	}
	// And the POST path refuses too.
	_, body := postForm(t, hs.URL, "/settings/invites", sid, "csrf-alice",
		url.Values{"email": {"more@example.com"}}, true)
	if !strings.Contains(body, "out of invites") {
		t.Errorf("over-quota create did not surface the error; body=%s", body)
	}
}

// Past the day's invite emails, an invite with an address is refused with a
// way forward, and a link-only invite is still made.
func TestSettingsInvites_EmailLimitOffersALink(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	alice, sid := seedInviteUser(t, opts, "alice", false)
	for i := range invites.EmailsPerDay {
		inv, _, err := opts.Invites.Create(context.Background(), alice, fmt.Sprintf("friend%d@example.com", i))
		if err != nil {
			t.Fatal(err)
		}
		if err := opts.Invites.Revoke(context.Background(), alice.ULID, inv.ULID); err != nil {
			t.Fatal(err)
		}
	}
	_, body := postForm(t, hs.URL, "/settings/invites", sid, "csrf-alice",
		url.Values{"email": {"more@example.com"}}, true)
	if !strings.Contains(body, "invites in the last day. Try again tomorrow, or leave the email blank to get a link you can share.") {
		t.Errorf("an email invite past the cap did not surface the limit; body=%s", body)
	}
	if strings.Contains(body, "data-invite-created") {
		t.Errorf("an email invite past the cap rendered a link; body=%s", body)
	}
	_, body = postForm(t, hs.URL, "/settings/invites", sid, "csrf-alice", url.Values{"email": {""}}, true)
	if !strings.Contains(body, "data-invite-created") {
		t.Errorf("a link-only invite past the cap was not made; body=%s", body)
	}
}

func TestSettingsInvites_AdminSeesUnlimited(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, sid := seedInviteUser(t, opts, "root", true)

	resp, html := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if !strings.Contains(html, `data-invites-remaining>Unlimited`) {
		t.Errorf("admin page missing unlimited quota; body=%s", html)
	}
}

func TestSettingsInvites_RevokeRefundsSlot(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	alice, sid := seedInviteUser(t, opts, "alice", false)
	inv, _, err := opts.Invites.Create(context.Background(), alice, "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}

	resp, html := postForm(t, hs.URL, "/settings/invites/"+inv.ULID+"/revoke", sid, "csrf-alice", url.Values{}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body=%s", resp.StatusCode, html)
	}
	if !strings.Contains(html, "10 of 10") {
		t.Errorf("revoke did not refund the slot; body=%s", html)
	}
	if !strings.Contains(html, `data-no-pending`) {
		t.Errorf("revoked invite still listed as pending")
	}
	// Another user cannot revoke alice's invite.
	inv2, _, err := opts.Invites.Create(context.Background(), alice, "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}
	_, sidBob := seedInviteUser(t, opts, "bob", false)
	_, body := postForm(t, hs.URL, "/settings/invites/"+inv2.ULID+"/revoke", sidBob, "csrf-bob", url.Values{}, true)
	if !strings.Contains(body, "No such invite") {
		t.Errorf("cross-user revoke did not 404-style refuse; body=%s", body)
	}
	list, _ := opts.Invites.ListByInviter(context.Background(), alice.ULID)
	for _, i := range list {
		if i.ULID == inv2.ULID && i.Status != invites.StatusPending {
			t.Errorf("bob revoked alice's invite: %+v", i)
		}
	}
}

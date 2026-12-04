package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// getPage is a GET with cookies that reports redirects rather than
// following them, and the body.
func getPage(t *testing.T, target string, cookies ...*http.Cookie) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

// wantRecoveryHeaders checks the pages' no-cache, no-Referer headers.
func wantRecoveryHeaders(t *testing.T, res *http.Response) {
	t.Helper()
	if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("headers = %v; want no-store and no-referrer", res.Header)
	}
}

// The link page: a form that posts the token login-link.js fills, no
// analytics, and on a refusal the reason with no form.
func TestLoginLinkPage(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.Analytics = analytics.New("phc_x", "https://us.i.posthog.com")
	})
	res, html := getPage(t, hs.URL+"/login/link")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	wantRecoveryHeaders(t, res)
	doc := htmltest.Parse(t, html)
	doc.Assert(
		`form[method="post"][action="/auth/link"][data-login-link] input[type="hidden"][name="token"][value=""]`,
		`form[data-login-link] button[type="submit"][data-login-link-continue]`,
		`script[src="`+ui.AssetURL("login-link.js")+`"]`,
		`a[href="/login"]`,
	)
	doc.AssertNone(`meta[name="posthog-key"]`)
	doc.AssertText(`#gs-auth-title`, "Recover your account")

	for code, want := range map[string]string{
		"link_invalid":     "This link has expired or was already used. Ask the server's operator for a new one.",
		"account_disabled": "This account is disabled.",
	} {
		_, html := getPage(t, hs.URL+"/login/link?err="+code)
		doc := htmltest.Parse(t, html)
		doc.AssertText(`[data-login-link-error="`+code+`"]`, want)
		doc.AssertNone(`form[data-login-link]`)
	}
}

// recoverySessionCookie gives the user uid a recovery session.
func recoverySessionCookie(t *testing.T, opts server.Options, uid, restricted string) *http.Cookie {
	t.Helper()
	sid := "recovery-" + uid
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: uid, CSRFToken: "csrf-recovery", ExpiresAt: time.Now().Add(sessions.RecoveryTTL),
		AuthedAt: time.Now(), Restricted: restricted,
	})
	return &http.Cookie{Name: sessions.CookieName, Value: sid}
}

// The recovery page offers the methods the account can add, the devices
// box (ticked unless this browser unticked it) and Sign out, with no
// analytics.
func TestRecoverPage(t *testing.T) {
	t.Parallel()
	set := methods.NewSet(pageMethod{"passkey", "Passkey"}, pageMethod{"github", "GitHub"})
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
		o.Analytics = analytics.New("phc_x", "https://us.i.posthog.com")
	})
	uid, ordinary := seedFeedbackUserWithHandle(t, opts, "rita", false)
	cookie := recoverySessionCookie(t, opts, uid, sessions.RestrictedRecovery)

	res, html := getPage(t, hs.URL+"/settings/recover", cookie)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", res.StatusCode, html)
	}
	wantRecoveryHeaders(t, res)
	doc := htmltest.Parse(t, html)
	doc.Assert(
		`meta[name="csrf-token"][content="csrf-recovery"]`,
		`[data-recover-account="rita"]`,
		`form[data-passkey-add][data-passkey-scope] input[name="name"]`,
		`form[data-passkey-add] button[data-add-sign-in="passkey"]`,
		`form[data-passkey-add] [data-passkey-status]`,
		`form[method="post"][action="/auth/github/link"] input[name="csrf"][value="csrf-recovery"]`,
		`button[data-add-sign-in="github"]`,
		`input[type="checkbox"][data-recover-devices][hx-post="/settings/recover/devices"][checked]`,
		`form[action="/logout"] button[data-recover-sign-out]`,
		`script[src="`+ui.AssetURL("passkeys.js")+`"]`,
	)
	doc.AssertNone(`meta[name="posthog-key"]`, `[data-recover-no-method]`, `[data-recover-error]`)

	// A link's refusal, carried here from the settings section's code.
	_, html = getPage(t, hs.URL+"/settings/recover?err=github_account_taken", cookie)
	htmltest.Parse(t, html).AssertText(`[data-recover-error="github_account_taken"]`, "That GitHub account is connected to another GitStack account.")

	// Unticking the box keeps the choice in a cookie for the completion;
	// ticking it again clears it.
	unticked := postRecoverDevices(t, hs.URL, cookie, false)
	if unticked == nil || unticked.Value != sessions.RecoveryKeepDevices {
		t.Fatalf("unticked: cookie %+v; want %s", unticked, sessions.RecoveryKeepDevices)
	}
	_, html = getPage(t, hs.URL+"/settings/recover", cookie, unticked)
	htmltest.Parse(t, html).AssertNone(`input[data-recover-devices][checked]`)
	if ticked := postRecoverDevices(t, hs.URL, cookie, true); ticked == nil || ticked.MaxAge >= 0 {
		t.Fatalf("ticked: cookie %+v; want it cleared", ticked)
	}

	// An ordinary session goes to Settings; no session goes to sign in.
	if res, _ := getPage(t, hs.URL+"/settings/recover", ordinary); res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/settings#sign-in" {
		t.Errorf("ordinary session: %d to %q", res.StatusCode, res.Header.Get("Location"))
	}
	if res, _ := getPage(t, hs.URL+"/settings/recover"); res.Header.Get("Location") != "/login" {
		t.Errorf("no session: %d to %q", res.StatusCode, res.Header.Get("Location"))
	}
}

// postRecoverDevices posts the box's change and returns the cookie it set.
func postRecoverDevices(t *testing.T, base string, session *http.Cookie, ticked bool) *http.Cookie {
	t.Helper()
	form := url.Values{}
	if ticked {
		form.Set("devices", "1")
	}
	req, _ := http.NewRequest(http.MethodPost, base+"/settings/recover/devices", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(session)
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("devices: status %d", res.StatusCode)
	}
	for _, c := range res.Cookies() {
		if c.Name == sessions.RecoveryDevicesCookie {
			return c
		}
	}
	return nil
}

// A server with no method the account can add says so.
func TestRecoverPageWithNoMethod(t *testing.T) {
	t.Parallel()
	set := methods.NewSet(pageMethod{"dev", "Local dev"})
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
	})
	uid, _ := seedFeedbackUserWithHandle(t, opts, "rita", false)
	_, html := getPage(t, hs.URL+"/settings/recover", recoverySessionCookie(t, opts, uid, sessions.RestrictedRecovery))
	doc := htmltest.Parse(t, html)
	doc.AssertText(`[data-recover-no-method]`, "This server has no sign-in method to add. Ask its admin to set one up.")
	doc.AssertNone(`form[data-passkey-add]`, `[data-add-sign-in]`, `input[data-recover-devices]`)
	doc.Assert(`form[action="/logout"]`)
}

// A server that offers methods, to an account that already holds them all
// (GitHub here, and no passkeys), has nothing for it to add: the page says
// so of the account, not the server.
func TestRecoverPageWithNothingLeftToAdd(t *testing.T) {
	t.Parallel()
	set := methods.NewSet(pageMethod{"github", "GitHub"})
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
	})
	// A user with a GitHub account signs in with it (users.Add writes the
	// identity).
	const uid = "01HZRRRRRRRRRRRRRRRRRRRRRR"
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "rita", GitHubID: 4242, GitHubLogin: "rita", IsAdmin: true}); err != nil {
		t.Fatal(err)
	}
	_, html := getPage(t, hs.URL+"/settings/recover", recoverySessionCookie(t, opts, uid, sessions.RestrictedRecoveryAdmin))
	doc := htmltest.Parse(t, html)
	doc.AssertText(`[data-recover-none-left]`, "This account has no sign-in method left to add here.")
	doc.AssertNone(`[data-recover-no-method]`, `[data-add-sign-in]`, `input[data-recover-devices]`)
}

// With no method to add, an admin, or a link minted with --admin, is
// shown the settings that give the server one.
func TestRecoverPageSetupForAnAdmin(t *testing.T) {
	t.Parallel()
	set := methods.NewSet(pageMethod{"dev", "Local dev"})
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
	})
	admin, _ := seedFeedbackUserWithHandle(t, opts, "ada", true)
	linked, _ := seedFeedbackUserWithHandle(t, opts, "root", false)
	for uid, restricted := range map[string]string{admin: sessions.RestrictedRecovery, linked: sessions.RestrictedRecoveryAdmin} {
		_, html := getPage(t, hs.URL+"/settings/recover", recoverySessionCookie(t, opts, uid, restricted))
		doc := htmltest.Parse(t, html)
		doc.AssertText(`[data-recover-setup]`, "This server has no sign-in method to add. Set one up and restart the server, then reload this page.")
		if n := doc.Count(`[data-login-fix]`); n != 4 {
			t.Errorf("%s: %d fixes listed, want 4", restricted, n)
		}
		doc.AssertNone(`[data-recover-no-method]`)
	}
}

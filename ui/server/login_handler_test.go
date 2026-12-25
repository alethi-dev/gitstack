package server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

func TestLoginPageRendersGitHubButton(t *testing.T) {
	t.Parallel()
	// testutil.NewTestServer defaults GitHubOAuthEnabled=false; build a
	// production-shaped server inline so the GitHub button is rendered.
	hs := newLoginTestServer(t, server.Options{GitHubOAuthEnabled: true})
	resp, err := http.Get(hs.URL + "/login?next=%2Fjoel%2Fsite")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	html := string(body)
	if !strings.Contains(html, "/auth/github/start") {
		t.Errorf("body does not link to /auth/github/start; got=%s", html)
	}
	doc := htmltest.Parse(t, html)
	if !doc.Has(`body.page-console.page-login`) {
		t.Errorf("login page does not use console shell; got=%s", html)
	}
	if !doc.Has(`section[aria-labelledby="gs-auth-title"]`) || doc.One(`h1#gs-auth-title`).Text() != "Sign in" {
		t.Errorf("login panel is not named by its Sign in heading; got=%s", html)
	}
	if strings.Contains(html, `data-console-topbar`) {
		t.Errorf("login page should not render console navbar; got=%s", html)
	}
	if !doc.Has(`a[href*="/auth/github/start"] svg`) {
		t.Errorf("GitHub login button missing GitHub mark SVG; got=%s", html)
	}
	if !strings.Contains(html, `rel="icon" type="image/svg+xml" href="/favicon.svg"`) {
		t.Errorf("login page does not include favicon link; got=%s", html)
	}
	if !strings.Contains(html, "%2Fjoel%2Fsite") {
		t.Errorf("body does not preserve next param; got=%s", html)
	}
	if !strings.Contains(html, `hx-boost="false"`) {
		t.Errorf("GitHub OAuth link must opt out of htmx boost; got=%s", html)
	}
	// GitHubOAuthEnabled=true + DevAuth=false → dev form must NOT render.
	if strings.Contains(html, "gs-dev-login-form") {
		t.Errorf("dev-login form leaked into non-dev_auth server; got=%s", html)
	}
}

// A visitor who clicks Sign in on a tagged landing page arrives with the
// tags only in the Referer. The GitHub button forwards them to
// /auth/github/start so the signup event can name the campaign.
func TestLoginPageForwardsLandingUTMToGitHubStart(t *testing.T) {
	t.Parallel()
	hs := newLoginTestServer(t, server.Options{GitHubOAuthEnabled: true})
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/login?next=%2Fjoel%2Fsite", nil)
	req.Header.Set("Referer", hs.URL+"/blog/stacks?utm_source=bsky&utm_campaign=ai-volume")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	doc := htmltest.Parse(t, string(body))
	href := doc.One(`a[href^="/auth/github/start"]`).Attr("href")
	u, err := url.Parse(href)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("next") != "/joel/site" || q.Get("utm_source") != "bsky" || q.Get("utm_campaign") != "ai-volume" {
		t.Errorf("start link = %q; want next plus the landing utm_* params", href)
	}
}

// A Sign up click from an untagged visit that came from another site
// carries ref=<that site's host>; the GitHub button forwards it to
// /auth/github/start. The tags win when a visit has both.
func TestLoginPageForwardsLandingReferrerToGitHubStart(t *testing.T) {
	t.Parallel()
	hs := newLoginTestServer(t, server.Options{GitHubOAuthEnabled: true})
	start := func(path string) url.Values {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.Header.Set("Referer", hs.URL+"/")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		href := htmltest.Parse(t, string(body)).One(`a[href^="/auth/github/start"]`).Attr("href")
		u, err := url.Parse(href)
		if err != nil {
			t.Fatal(err)
		}
		return u.Query()
	}
	if q := start("/login?ref=www.linkedin.com"); q.Get("ref") != "www.linkedin.com" || q.Get("next") != "/dashboard" {
		t.Errorf("start query = %v; want next and ref=www.linkedin.com", q)
	}
	if q := start("/login?ref=www.linkedin.com&utm_source=linkedin"); q.Get("utm_source") != "linkedin" || q.Has("ref") {
		t.Errorf("start query = %v; want the utm tags only", q)
	}
	if q := start("/login?ref=%3Cbad%3E"); q.Has("ref") {
		t.Errorf("start query = %v; want an invalid ref dropped", q)
	}
}

// A cancelled GitHub sign-in comes back to /login?err=... with GitHub as the
// Referer. That is our own OAuth round trip, so a retry must not record
// github.com as where the visitor came from. An explicit ref still passes.
func TestLoginPageAfterGitHubErrorIgnoresGitHubReferer(t *testing.T) {
	t.Parallel()
	hs := newLoginTestServer(t, server.Options{GitHubOAuthEnabled: true})
	start := func(path string) url.Values {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.Header.Set("Referer", "https://github.com/")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		href := htmltest.Parse(t, string(body)).One(`a[href^="/auth/github/start"]`).Attr("href")
		u, err := url.Parse(href)
		if err != nil {
			t.Fatal(err)
		}
		return u.Query()
	}
	if q := start("/login?err=cancelled"); q.Has("ref") {
		t.Errorf("start query = %v; want no ref after a cancelled sign-in", q)
	}
	if q := start("/login?err=cancelled&ref=www.linkedin.com"); q.Get("ref") != "www.linkedin.com" {
		t.Errorf("start query = %v; want the explicit ref kept", q)
	}
	if q := start("/login"); q.Get("ref") != "github.com" {
		t.Errorf("start query = %v; want ref=github.com for a link from GitHub", q)
	}
}

func TestLoginPageRendersWaitlistWhenAllowlistRejects(t *testing.T) {
	t.Parallel()
	hs := newLoginTestServer(t, server.Options{GitHubOAuthEnabled: true})
	resp, err := http.Get(hs.URL + "/login?err=not_allowed")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{
		`Your GitHub account is not on this server&#39;s allowlist.`,
		`id="gs-waitlist-form"`,
		`/api/subscribe`,
		`Join waitlist`,
		`<input type="hidden" name="list" value="waitlist">`,
		`<input type="text" name="website" tabindex="-1" autocomplete="off">`,
		`<input type="hidden" name="source" value="login">`,
		`src="` + ui.AssetURL("subscribe.js") + `"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("body missing %q; got=%s", want, html)
		}
	}
	if strings.Contains(html, `/auth/github/start`) {
		t.Errorf("allowlist rejection should replace GitHub sign-in with waitlist; got=%s", html)
	}
}

// A refused GitHub signup the server kept for a link (link=1) keeps the
// refusal and its waitlist first, with one line under it to add the
// GitHub account to an account the person has. Without link=1, or without
// a refusal, there is no such line.
func TestLoginPageOffersTheLinkUnderARefusal(t *testing.T) {
	t.Parallel()
	hs := newLoginTestServer(t, server.Options{GitHubOAuthEnabled: true})
	get := func(q string) string {
		t.Helper()
		resp, err := http.Get(hs.URL + "/login" + q)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	for _, q := range []string{"?err=signup_closed&link=1", "?err=invite_required&link=1"} {
		html := get(q)
		doc := htmltest.Parse(t, html)
		doc.AssertText(`[data-login-link-github]`, "Already have an account? Add this GitHub to it")
		if got := doc.One(`[data-login-link-github] a`).Attr("href"); got != "/signup/link" {
			t.Errorf("%s: link = %q", q, got)
		}
	}
	if html := get("?err=signup_closed&link=1"); !strings.Contains(html, `id="gs-waitlist-form"`) {
		t.Error("the waitlist is gone under the link")
	}
	for _, q := range []string{"?err=signup_closed", "?link=1"} {
		htmltest.Parse(t, get(q)).AssertNone(`[data-login-link-github]`)
	}
}

// TestLoginPageRendersRetryBannerWhenSignupThrottled pins the
// account-creation velocity cap bounce: the banner tells the
// user the condition is temporary, and the GitHub sign-in button stays
// so retrying is one click.
func TestLoginPageRendersRetryBannerWhenSignupThrottled(t *testing.T) {
	t.Parallel()
	hs := newLoginTestServer(t, server.Options{GitHubOAuthEnabled: true})
	resp, err := http.Get(hs.URL + "/login?err=signup_throttled")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	if !strings.Contains(html, "Too many new accounts are being created right now.") {
		t.Errorf("body missing signup-throttled banner; got=%s", html)
	}
	if !strings.Contains(html, "/auth/github/start") {
		t.Errorf("throttled bounce should keep the GitHub sign-in button for the retry; got=%s", html)
	}
}

// TestLoginPageRendersGitHubNotSignInBanner: a GitHub account that is only
// someone's connected account bounces with a banner saying so.
func TestLoginPageRendersGitHubNotSignInBanner(t *testing.T) {
	t.Parallel()
	hs := newLoginTestServer(t, server.Options{GitHubOAuthEnabled: true})
	resp, err := http.Get(hs.URL + "/login?err=github_not_sign_in")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "is not one of its sign-in methods") {
		t.Errorf("body missing the github_not_sign_in banner; got=%s", body)
	}
}

// TestLoginPageHidesGitHubButtonWhenOAuthDisabled pins that a server
// without a configured GitHub client_id does NOT render the sign-in
// link — it would 404 because /auth/github/start is not mounted.
func TestLoginPageHidesGitHubButtonWhenOAuthDisabled(t *testing.T) {
	t.Parallel()
	// testutil default: both flags false.
	_, hs, _ := testutil.NewTestServer(t)
	resp, err := http.Get(hs.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	if strings.Contains(html, "/auth/github/start") {
		t.Errorf("GitHub start link rendered without an OAuth client_id; got=%s", html)
	}
	// No method at all: the setup error names the four fixes.
	if !strings.Contains(html, "data-login-no-method") {
		t.Errorf("misconfigured-server hint missing; got=%s", html)
	}
	for _, fix := range []string{"GITSTACK_GH_CLIENT_ID", "GITSTACK_OIDC_ISSUER", "GITSTACK_PUBLIC_URL=https://&lt;domain&gt;", "GITSTACK_PUBLIC_URL=http://localhost:&lt;port&gt;"} {
		if !strings.Contains(html, fix) {
			t.Errorf("the setup error does not name %q", fix)
		}
	}
	if strings.Count(html, "data-login-fix") != 4 {
		t.Errorf("want four fixes; got=%s", html)
	}
}

// TestLoginPageRendersDevFormWhenDevAuth pins that the /login page
// renders the stub dev-login form when Options.DevAuth is true.
// Closes the Phase E UX gap: dev_auth shipped a POST handler but no
// browser driver, so a sandbox user had no way to sign in without
// hand-crafting curl requests.
func TestLoginPageRendersDevFormWhenDevAuth(t *testing.T) {
	t.Parallel()
	hs := newLoginTestServer(t, server.Options{DevAuth: true})
	resp, err := http.Get(hs.URL + "/login?next=%2F")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	html := string(body)
	if !strings.Contains(html, "gs-dev-login-form") {
		t.Errorf("dev-login form missing under DevAuth=true; body=%s", html)
	}
	if !strings.Contains(html, "/auth/dev/login") {
		t.Errorf("dev-login script does not POST to /auth/dev/login; body=%s", html)
	}
	if !strings.Contains(html, "/login/continue?next=") {
		t.Errorf("dev-login script does not route successful login through /login/continue; body=%s", html)
	}
	// The forms' behavior is a same-origin file, so it also runs after a
	// boosted visit swaps the page in (an inline script would be blocked).
	if !strings.Contains(html, `src="`+ui.AssetURL("login.js")+`"`) {
		t.Errorf("login page does not load login.js; body=%s", html)
	}
	// DevAuth-only + no GitHub client_id → button must be hidden.
	if strings.Contains(html, "/auth/github/start") {
		t.Errorf("GitHub button rendered without an OAuth client_id; body=%s", html)
	}
}

func TestLoginContinueFallsBackToNamespaceWhenNext404(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := "test-session-login-continue"
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/login/continue?next="+url.QueryEscape("/alice/missing"), nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /login/continue: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d; want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/alice" {
		t.Fatalf("Location = %q; want /alice", loc)
	}
}

func TestLoginContinuePreservesExistingNextPage(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := "test-session-login-continue-ok"
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/login/continue?next="+url.QueryEscape("/alice"), nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /login/continue: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d; want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/alice" {
		t.Fatalf("Location = %q; want /alice", loc)
	}
}

// newLoginTestServer builds an httptest.Server with the given
// auth-related Options fields layered on top of fresh in-memory
// stores. Used by the login-page render tests to isolate the
// GitHubOAuthEnabled / DevAuth flag matrix without each test having
// to re-wire the full Options bundle.
func newLoginTestServer(t *testing.T, overrides server.Options) *httptest.Server {
	t.Helper()
	sqlDB := dbtest.Open(t)
	sess := sessions.NewStore(sqlDB)
	opts := server.Options{
		Hosted:             true,
		Users:              users.NewPostgresStore(sqlDB),
		Repos:              registry.NewPostgresStore(sqlDB),
		RepoRoot:           repocachetest.Root(t),
		Sessions:           sess,
		Bus:                events.New(),
		Devices:            devices.NewPostgresStore(sqlDB),
		Feedback:           feedback.NewPostgresStore(sqlDB),
		DevAuth:            overrides.DevAuth,
		GitHubOAuthEnabled: overrides.GitHubOAuthEnabled,
		SignupOpen:         overrides.SignupOpen,
	}
	r := chi.NewRouter()
	if err := server.RegisterRoutes(r, opts); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}
	hs := httptest.NewServer(r)
	t.Cleanup(hs.Close)
	return hs
}

func TestPostLoginRouteRemoved(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	resp, err := http.PostForm(hs.URL+"/login", url.Values{"token": {"x"}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotFound {
		t.Errorf("POST /login status = %d; want 405 or 404", resp.StatusCode)
	}
}

func TestHandleLogout_DeletesSessionAndRedirects(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "bob",
		DisplayName: "Bob",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}

	// Mint a session directly (POST /login is gone in Phase D).
	sid := "test-session-id-logout"
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-x",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	// Logout.
	logoutReq, _ := http.NewRequest(http.MethodPost, hs.URL+"/logout", nil)
	logoutReq.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	logoutResp, err := client.Do(logoutReq)
	if err != nil {
		t.Fatalf("POST /logout: %v", err)
	}
	defer logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusFound {
		t.Fatalf("status: %d", logoutResp.StatusCode)
	}
	if loc := logoutResp.Header.Get("Location"); loc != "/login" {
		t.Errorf("Location = %q, want /login", loc)
	}
	if _, stillThere := opts.Sessions.Get(context.Background(), sid); stillThere {
		t.Error("session still present after logout")
	}
}

// TestNotFoundSignInReturnsToPage: the 404 page's Sign in returns to the
// missing address, so a page that exists for the signed-in viewer opens
// after sign-in (and one that still 404s falls back to their console).
func TestNotFoundSignInReturnsToPage(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/no/such/page?tab=x", nil)
	req.Header.Set("Accept", "text/html")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	htmltest.Parse(t, string(body)).Assert(`main a[href="/login?next=%2Fno%2Fsuch%2Fpage%3Ftab%3Dx"]`)
}

// When signup admits the visitor, the login page links to /signup with the
// same next and attribution the GitHub button carries; otherwise it does
// not.
func TestLoginPageLinksToSignupWhenOpen(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{true, false} {
		hs := newLoginTestServer(t, server.Options{
			GitHubOAuthEnabled: true,
			SignupOpen:         func(*http.Request) bool { return open },
		})
		resp, err := http.Get(hs.URL + "/login?next=%2Fjoel%2Fsite&utm_source=bsky")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		doc := htmltest.Parse(t, string(body))
		if got := doc.Has(`a[data-login-signup]`); got != open {
			t.Fatalf("signup open %v: Create account link shown = %v", open, got)
		}
		if !open {
			continue
		}
		u, err := url.Parse(doc.One(`a[data-login-signup]`).Attr("href"))
		if err != nil {
			t.Fatal(err)
		}
		if u.Path != "/signup" || u.Query().Get("next") != "/joel/site" || u.Query().Get("utm_source") != "bsky" {
			t.Errorf("Create account link = %q; want /signup with next and utm_source", u)
		}
	}
}

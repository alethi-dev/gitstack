package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

var timeNow = func() time.Time { return time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC) }

// fakeOAuthClient lets us drive the callback handler without a real
// GitHub on the other end.
type fakeOAuthClient struct {
	profile users.GitHubProfile
}

func (f *fakeOAuthClient) Exchange(_ context.Context, _ string) (string, error) {
	return "tok", nil
}
func (f *fakeOAuthClient) GetUser(_ context.Context, _ string) (users.GitHubProfile, error) {
	return f.profile, nil
}

// oauthCallbackRequest builds GET /auth/github/callback?<query> from the
// browser that started the sign-in: it carries the state cookie
// /auth/github/start set.
func oauthCallbackRequest(query string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/auth/github/callback?"+query, nil)
	if q, err := url.ParseQuery(query); err == nil && q.Get("state") != "" {
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: q.Get("state")})
	}
	return req
}

// confirmSignup finishes a signup the callback left pending, as the
// browser does on the handle picker: POST /signup/confirm with the picked
// handle and the gs_signup cookie the callback set. A callback response
// that does not lead to the picker is returned as it is.
func confirmSignup(t *testing.T, srv *Server, cb *httptest.ResponseRecorder, handle string) *httptest.ResponseRecorder {
	t.Helper()
	if cb.Header().Get("Location") != "/signup/confirm" {
		return cb
	}
	key, ok := cookieValue(cb.Result(), signupCookieName)
	if !ok {
		t.Fatal("callback sent the browser to the picker without a signup cookie")
	}
	return postSignupConfirm(srv, key, handle)
}

// postSignupConfirm is POST /signup/confirm from the browser holding key.
func postSignupConfirm(srv *Server, key, handle string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/signup/confirm",
		strings.NewReader(url.Values{"handle": {handle}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: signupCookieName, Value: key})
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

func TestGitHubOAuthStartRedirectsToAuthorize(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	// Wire OAuth deps: minimal config + a real PendingStore.
	srv.ghClient = &fakeOAuthClient{}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID:     "Iv1.abc",
		ClientSecret: "shh",
		CallbackURL:  "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"

	req := httptest.NewRequest(http.MethodGet, "/auth/github/start?next=%2Fjoel%2Fsite", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusFound {
		t.Fatalf("status = %d; want 302", w.Code)
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	if loc.Host != "github.com" || loc.Path != "/login/oauth/authorize" {
		t.Errorf("Location = %s; want https://github.com/login/oauth/authorize", loc.String())
	}
	q := loc.Query()
	if q.Get("client_id") != "Iv1.abc" {
		t.Errorf("client_id = %q", q.Get("client_id"))
	}
	if q.Get("state") == "" {
		t.Errorf("empty state param")
	}
	if !strings.Contains(q.Get("scope"), "read:user") {
		t.Errorf("scope = %q; want read:user", q.Get("scope"))
	}
}

func TestGitHubOAuthCallbackMintsSessionAndRedirects(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghClient = &fakeOAuthClient{
		profile: users.GitHubProfile{
			ID: 42, Login: "newbie", Email: "n@example.com", DisplayName: "Newbie",
		},
	}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	srv.ghStates.Put(context.Background(), "state-x", githuboauth.Pending{
		Next: "/joel/site", ExpiresAt: timeNow().Add(10 * time.Minute),
	})

	req := oauthCallbackRequest("code=c&state=state-x")
	cb := httptest.NewRecorder()
	srv.Handler().ServeHTTP(cb, req)
	// A new person picks a handle first; nothing exists until they do.
	if loc := cb.Header().Get("Location"); cb.Code != http.StatusFound || loc != "/signup/confirm" {
		t.Fatalf("callback = %d -> %q; want 302 /signup/confirm", cb.Code, loc)
	}
	if _, ok, _ := srv.users.ByGitHubID(context.Background(), 42); ok {
		t.Fatal("the callback created the account before a handle was picked")
	}
	w := confirmSignup(t, srv.Server, cb, "newbie")

	if w.Code != http.StatusFound {
		t.Fatalf("status = %d; want 302; body=%s", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != "/login/continue?next=%2Fjoel%2Fsite" {
		t.Errorf("Location = %q; want /login/continue?next=%%2Fjoel%%2Fsite", loc)
	}
	// Cookie was set.
	var sid string
	for _, c := range w.Result().Cookies() {
		if c.Name == sessions.CookieName && c.Value != "" {
			sid = c.Value
		}
	}
	if sid == "" {
		t.Fatalf("no session cookie set; cookies=%v", w.Result().Cookies())
	}
	if _, ok := srv.sessions.Get(context.Background(), sid); !ok {
		t.Errorf("session %q not in store", sid)
	}
}

func TestGitHubOAuthCallbackBadStateReturns400(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghClient = &fakeOAuthClient{}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"

	req := oauthCallbackRequest("code=c&state=missing")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400", w.Code)
	}
}

// An old browser_url (/auth/github/start?cli=<id>, printed by a server
// from before the confirm page) goes to the confirm page instead of
// bouncing through GitHub with the handshake attached.
func TestGitHubOAuthStartOldCLILinkGoesToConfirmPage(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghClient = &fakeOAuthClient{}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"

	req := httptest.NewRequest(http.MethodGet, "/auth/github/start?cli=01HS0000000000000000000001", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d; want 302", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "/login/cli?h=01HS0000000000000000000001" {
		t.Errorf("Location = %q; want /login/cli?h=01HS0000000000000000000001", loc)
	}
	if n, _ := srv.ghStates.Len(context.Background()); n != 0 {
		t.Errorf("pending OAuth states = %d; want 0 (no GitHub round trip)", n)
	}
}

// The landing visit's campaign tags ride the sign-in state so the signup
// event can be attributed: from /auth/github/start's own query (the login
// page forwards them) or, failing that, a same-host Referer (a CTA that links
// straight to /auth/github/start from a tagged page).
func TestGitHubOAuthStartStoresLandingUTM(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		target  string
		referer string
		want    map[string]string
		wantRef string
	}{
		{
			name:   "query",
			target: "/auth/github/start?next=%2F&utm_source=bsky&utm_campaign=ai-volume",
			want:   map[string]string{"utm_source": "bsky", "utm_campaign": "ai-volume"},
		},
		{
			name:    "same-host referer",
			target:  "/auth/github/start",
			referer: "http://example.com/blog/stacks?utm_campaign=ai-volume",
			want:    map[string]string{"utm_campaign": "ai-volume"},
		},
		{
			name:   "untagged",
			target: "/auth/github/start",
			want:   nil,
		},
		// An untagged visit from another site: the login page forwards
		// its host as ref, and a link straight here leaves it in the
		// Referer.
		{
			name:    "ref param",
			target:  "/auth/github/start?next=%2F&ref=www.linkedin.com",
			referer: "http://example.com/login",
			wantRef: "www.linkedin.com",
		},
		{
			name:    "other-site referer",
			target:  "/auth/github/start",
			referer: "https://www.LinkedIn.com/feed/",
			wantRef: "www.linkedin.com",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServerWithSeed(t)
			srv.ghClient = &fakeOAuthClient{}
			srv.ghStates = githuboauth.NewPendingStore(timeNow)
			srv.ghConfig = githuboauth.Config{
				ClientID: "Iv1.abc", ClientSecret: "shh",
				CallbackURL: "https://gs.dev/auth/github/callback",
			}
			srv.testAuth().SignupMode = "open"
			req := httptest.NewRequest(http.MethodGet, "http://example.com"+tc.target, nil)
			if tc.referer != "" {
				req.Header.Set("Referer", tc.referer)
			}
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			if w.Code != http.StatusFound {
				t.Fatalf("status = %d; want 302", w.Code)
			}
			loc, _ := url.Parse(w.Header().Get("Location"))
			p, ok, _ := srv.ghStates.Take(context.Background(), loc.Query().Get("state"))
			if !ok {
				t.Fatal("Pending row missing")
			}
			if !reflect.DeepEqual(p.UTM, tc.want) {
				t.Errorf("Pending.UTM = %v; want %v", p.UTM, tc.want)
			}
			if p.LandingReferrer != tc.wantRef {
				t.Errorf("Pending.LandingReferrer = %q; want %q", p.LandingReferrer, tc.wantRef)
			}
		})
	}
}

// A new account fires the signup event carrying the landing visit's
// campaign tags, so PostHog can count signups per utm_campaign. A later
// sign-in by the same GitHub user is a login: no second signup.
func TestGitHubOAuthCallbackSignupEventCarriesUTM(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	rec := captureAnalytics(t, srv.Server)
	srv.ghClient = &fakeOAuthClient{
		profile: users.GitHubProfile{ID: 4242, Login: "tagged", DisplayName: "Tagged"},
	}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	callback := func(state string, utm map[string]string) {
		t.Helper()
		srv.ghStates.Put(context.Background(), state, githuboauth.Pending{
			Next: "/", UTM: utm, ExpiresAt: timeNow().Add(10 * time.Minute),
		})
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, oauthCallbackRequest("code=c&state="+state))
		w = confirmSignup(t, srv.Server, w, "tagged")
		if w.Code != http.StatusFound {
			t.Fatalf("callback %s: status = %d; body=%s", state, w.Code, w.Body.String())
		}
	}
	callback("st-signup", map[string]string{"utm_source": "bsky", "utm_campaign": "ai-volume"})
	callback("st-login", map[string]string{"utm_campaign": "later-visit"})

	var names []string
	for _, e := range rec.flush(t) {
		names = append(names, e.name)
		if e.name != "signup" {
			continue
		}
		if e.props["utm_campaign"] != "ai-volume" || e.props["utm_source"] != "bsky" {
			t.Errorf("signup props = %v; want the landing utm_* params", e.props)
		}
		if e.props["handle"] != "tagged" || e.props["method"] != "browser" || e.props["sign_in_method"] != "github" {
			t.Errorf("signup props = %v; want handle, method and sign_in_method", e.props)
		}
	}
	if !reflect.DeepEqual(names, []string{"signup", "login"}) {
		t.Errorf("events = %v; want [signup login]", names)
	}
}

// Signing in with GitHub on the way to a gs login signs the browser in
// and returns to the confirm page. It never approves the login: the
// handshake stays pending, so the polling CLI gets nothing until the
// person approves on that page.
func TestGitHubOAuthCallbackForGSLoginLeavesHandshakePending(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	rec := captureAnalytics(t, srv.Server)
	srv.ghClient = &fakeOAuthClient{
		profile: users.GitHubProfile{ID: 99, Login: "newbie", Email: "j@x", DisplayName: "Newbie"},
	}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	store := clihandshake.NewStore(time.Now, devices.NewSQLiteStore(dbtest.Open(t)))
	srv.WithCLIHandshake(store)
	verifier := "verifier-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, err := store.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	if err != nil {
		t.Fatal(err)
	}

	srv.ghStates.Put(context.Background(), "state-cli", githuboauth.Pending{
		Next: "/login/cli?h=" + id, ExpiresAt: timeNow().Add(10 * time.Minute),
	})
	cb := httptest.NewRecorder()
	srv.Handler().ServeHTTP(cb, oauthCallbackRequest("code=c&state=state-cli"))
	w := confirmSignup(t, srv.Server, cb, "newbie")

	if w.Code != http.StatusFound {
		t.Fatalf("status = %d; want 302; body=%s", w.Code, w.Body.String())
	}
	wantLoc := "/login/continue?next=" + url.QueryEscape("/login/cli?h="+id)
	if loc := w.Header().Get("Location"); loc != wantLoc {
		t.Errorf("Location = %q; want %q", loc, wantLoc)
	}
	var sid string
	for _, c := range w.Result().Cookies() {
		if c.Name == sessions.CookieName && c.Value != "" {
			sid = c.Value
		}
	}
	if _, ok := srv.sessions.Get(context.Background(), sid); !ok {
		t.Errorf("no session for the browser; cookies=%v", w.Result().Cookies())
	}

	if p, _, _ := store.Lookup(context.Background(), id); p.Status != clihandshake.StatusPending {
		t.Errorf("handshake status = %v; want StatusPending (sign-in must not approve)", p.Status)
	}
	body := `{"handshake_id":"` + id + `","code_verifier":"` + verifier + `"}`
	claim := httptest.NewRecorder()
	srv.Handler().ServeHTTP(claim, httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/claim", strings.NewReader(body)))
	if claim.Code != http.StatusTooEarly {
		t.Errorf("claim status = %d; want 425 (nothing to claim before approval); body=%s", claim.Code, claim.Body.String())
	}

	for _, e := range rec.flush(t) {
		if e.props["method"] != "cli" {
			t.Errorf("%s event method = %v; want cli (the sign-in was for gs login)", e.name, e.props["method"])
		}
	}
}

// TestGitHubOAuthCallbackSignupThrottled proves the open-mode account-
// creation velocity cap end to end (#201): the signup over the cap is
// told on the handle picker to retry later and creates no account, while
// an existing user's login is untouched.
func TestGitHubOAuthCallbackSignupThrottled(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	// One admission per hour, so the second NEW account trips the cap.
	srv.signupThrottle = signup.NewThrottle(timeNow, 1)

	callback := func(ghID int64, login, state string) *httptest.ResponseRecorder {
		srv.ghClient = &fakeOAuthClient{profile: users.GitHubProfile{
			ID: ghID, Login: login, Email: login + "@example.com", DisplayName: login,
		}}
		srv.ghStates.Put(context.Background(), state, githuboauth.Pending{
			Next: "/", ExpiresAt: timeNow().Add(10 * time.Minute),
		})
		req := oauthCallbackRequest("code=c&state=" + state)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return confirmSignup(t, srv.Server, w, login)
	}

	// First new account fits the cap.
	if w := callback(101, "first", "st-1"); w.Code != http.StatusFound ||
		!strings.HasPrefix(w.Header().Get("Location"), "/login/continue") {
		t.Fatalf("first signup = %d -> %q; want 302 /login/continue", w.Code, w.Header().Get("Location"))
	}

	// Second new account is over the cap: the picker says to retry in a
	// few minutes, keeps the signup pending, and creates no user.
	w := callback(102, "second", "st-2")
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "data-signup-throttled") {
		t.Fatalf("throttled signup = %d; want 422 with the throttled banner; body=%s", w.Code, w.Body.String())
	}
	if _, ok, _ := srv.users.ByGitHubID(context.Background(), 102); ok {
		t.Error("throttled signup still created the user")
	}
	if got := srv.signupThrottle.Rejected(); got != 1 {
		t.Errorf("signupThrottle.Rejected = %d; want 1 (feeds signup_throttled_total)", got)
	}

	// The first user logging in again is not throttled.
	if w := callback(101, "first", "st-3"); w.Code != http.StatusFound ||
		!strings.HasPrefix(w.Header().Get("Location"), "/login/continue") {
		t.Fatalf("existing-user login = %d -> %q; want 302 /login/continue",
			w.Code, w.Header().Get("Location"))
	}
}

// TestGitHubOAuthCallbackServerFullAndInvalidate proves the user cap
// (#249) end to end: with cap 2 and an hour-long count TTL, the second
// new signup can only be refused if the NewUser -> Invalidate hook
// refreshed the cached count, so this one flow pins the n >= limit
// threshold, the ErrServerFull -> /login?err=server_full redirect, and
// the Invalidate hook together. Existing users stay unaffected at cap.
func TestGitHubOAuthCallbackServerFullAndInvalidate(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t) // seeds one account: count starts at 1
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	srv.testAuth().SignupUserCap = 2
	// The hour TTL is the point: within this test only the
	// NewUser -> Invalidate hook can refresh the cached count. The fetch
	// reads the LIVE account count from the store, never a scripted value.
	srv.userCount = newUserCountCache(func(context.Context) (int64, error) {
		all, err := srv.users.All(context.Background())
		return int64(len(all)), err
	}, time.Hour, timeNow)

	callback := func(ghID int64, login, state string) *httptest.ResponseRecorder {
		srv.ghClient = &fakeOAuthClient{profile: users.GitHubProfile{
			ID: ghID, Login: login, Email: login + "@example.com", DisplayName: login,
		}}
		srv.ghStates.Put(context.Background(), state, githuboauth.Pending{
			Next: "/", ExpiresAt: timeNow().Add(10 * time.Minute),
		})
		req := oauthCallbackRequest("code=c&state=" + state)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return confirmSignup(t, srv.Server, w, login)
	}

	// First new signup: 1 < 2, admitted; the hook invalidates the cache.
	if w := callback(201, "newone", "st-1"); w.Code != http.StatusFound ||
		!strings.HasPrefix(w.Header().Get("Location"), "/login/continue") {
		t.Fatalf("first signup = %d -> %q; want 302 /login/continue", w.Code, w.Header().Get("Location"))
	}

	// Second new signup: the refetched count of 2 meets the cap. The
	// pre-signup cached count of 1 would have admitted it, so a refusal
	// here proves Invalidate fired.
	w := callback(202, "second", "st-2")
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/login?err=server_full" {
		t.Fatalf("at-cap signup = %d -> %q; want 302 /login?err=server_full",
			w.Code, w.Header().Get("Location"))
	}
	if _, ok, _ := srv.users.ByGitHubID(context.Background(), 202); ok {
		t.Error("at-cap signup still created the user")
	}

	// The first (now existing) user signing in again at cap is untouched.
	if w := callback(201, "newone", "st-3"); w.Code != http.StatusFound ||
		!strings.HasPrefix(w.Header().Get("Location"), "/login/continue") {
		t.Fatalf("existing-user login at cap = %d -> %q; want 302 /login/continue",
			w.Code, w.Header().Get("Location"))
	}
}

// TestGitHubOAuthStartOverloadedReturns503 proves OAuth initiation
// returns an explicit overload response when the pending-state store is
// at its cap (#135).
func TestGitHubOAuthStartOverloadedReturns503(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghClient = &fakeOAuthClient{}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	for i := 0; i < githuboauth.MaxPending; i++ {
		if err := srv.ghStates.Put(context.Background(), fmt.Sprintf("state-%d", i), githuboauth.Pending{
			Next: "/", ClientKey: fmt.Sprintf("c-%d", i/githuboauth.MaxPendingPerClient),
			ExpiresAt: timeNow().Add(10 * time.Minute),
		}); err != nil {
			t.Fatalf("Put #%d: %v", i, err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/auth/github/start", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "oauth_overloaded") {
		t.Errorf("body = %s; want oauth_overloaded envelope", w.Body.String())
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("503 without Retry-After header")
	}

	// Recovery: taking an entry frees capacity and start serves again.
	if _, ok, _ := srv.ghStates.Take(context.Background(), "state-0"); !ok {
		t.Fatal("Take(state-0): missing")
	}
	req2 := httptest.NewRequest(http.MethodGet, "/auth/github/start", nil)
	w2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w2, req2)
	if w2.Code != http.StatusFound {
		t.Fatalf("post-recovery status = %d; want 302; body=%s", w2.Code, w2.Body.String())
	}
}

// A new GitHub user whose login is a reserved namespace or someone's handle
// is no longer refused: the picker leaves the field empty, says why, refuses
// that handle, and creates the account under another.
func TestGitHubOAuthCallbackReservedOrTakenLoginPicksAnother(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		login, state string
		id           int64
	}{
		{"docs", "reserved", 303},
		{"kept", "taken", 405},
	} {
		t.Run(tc.state, func(t *testing.T) {
			srv := newTestServerWithSeed(t)
			if err := srv.users.Add(context.Background(), users.User{ULID: "01J0000000000000000000TAKN", Handle: "kept", CreatedAt: "t", GitHubID: 404, GitHubLogin: "kept-renamed"}); err != nil {
				t.Fatal(err)
			}
			srv.ghStates = githuboauth.NewPendingStore(timeNow)
			srv.ghConfig = githuboauth.Config{
				ClientID: "Iv1.abc", ClientSecret: "shh",
				CallbackURL: "https://gs.dev/auth/github/callback",
			}
			srv.testAuth().SignupMode = "open"
			srv.ghClient = &fakeOAuthClient{profile: users.GitHubProfile{ID: tc.id, Login: tc.login}}
			srv.ghStates.Put(context.Background(), "st", githuboauth.Pending{Next: "/", ExpiresAt: timeNow().Add(10 * time.Minute)})

			cb := httptest.NewRecorder()
			srv.Handler().ServeHTTP(cb, oauthCallbackRequest("code=c&state=st"))
			key, ok := cookieValue(cb.Result(), signupCookieName)
			if cb.Header().Get("Location") != "/signup/confirm" || !ok {
				t.Fatalf("callback = %d -> %q; want 302 /signup/confirm with a signup cookie", cb.Code, cb.Header().Get("Location"))
			}
			page := signupGet(t, srv.Server, "/signup/confirm", &http.Cookie{Name: signupCookieName, Value: key})
			body := page.Body.String()
			if !strings.Contains(body, `id="gs-signup-handle"`) || !strings.Contains(body, `value=""`) ||
				!strings.Contains(body, tc.login+" is "+tc.state+". Pick another handle.") {
				t.Fatalf("picker = %d; want an empty field and the %s notice; body=%s", page.Code, tc.state, body)
			}
			w := postSignupConfirm(srv.Server, key, tc.login)
			if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `data-handle-state="`+tc.state+`"`) {
				t.Fatalf("POST %s = %d; want 422 %s; body=%s", tc.login, w.Code, tc.state, w.Body.String())
			}
			if _, ok, _ := srv.users.ByGitHubID(context.Background(), tc.id); ok {
				t.Fatal("refused handle still created the user")
			}
			w = postSignupConfirm(srv.Server, key, tc.login+"-2")
			if w.Code != http.StatusFound {
				t.Fatalf("POST another handle = %d; body=%s", w.Code, w.Body.String())
			}
			u, ok, _ := srv.users.ByGitHubID(context.Background(), tc.id)
			if !ok || u.Handle != tc.login+"-2" {
				t.Fatalf("account = %+v; want handle %s-2", u, tc.login)
			}
		})
	}
}

// An untagged signup from another site carries that site's host as
// landing_referring_domain; a login never does, and a signup with no
// referring site leaves the property off.
func TestGitHubOAuthCallbackSignupEventCarriesLandingReferrer(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	rec := captureAnalytics(t, srv.Server)
	profile := users.GitHubProfile{ID: 4343, Login: "referred", DisplayName: "Referred"}
	srv.ghClient = &fakeOAuthClient{profile: profile}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	callback := func(state, ref string) {
		t.Helper()
		srv.ghStates.Put(context.Background(), state, githuboauth.Pending{
			Next: "/", LandingReferrer: ref, ExpiresAt: timeNow().Add(10 * time.Minute),
		})
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, oauthCallbackRequest("code=c&state="+state))
		w = confirmSignup(t, srv.Server, w, srv.ghClient.(*fakeOAuthClient).profile.Login)
		if w.Code != http.StatusFound {
			t.Fatalf("callback %s: status = %d; body=%s", state, w.Code, w.Body.String())
		}
	}
	callback("st-signup", "www.linkedin.com")
	callback("st-login", "news.ycombinator.com")
	srv.ghClient = &fakeOAuthClient{profile: users.GitHubProfile{ID: 4444, Login: "direct", DisplayName: "Direct"}}
	callback("st-direct", "")

	var got []string
	for _, e := range rec.flush(t) {
		ref, has := e.props["landing_referring_domain"]
		got = append(got, e.name)
		switch {
		case e.name == "signup" && e.props["handle"] == "referred":
			if ref != "www.linkedin.com" {
				t.Errorf("signup landing_referring_domain = %v; want www.linkedin.com", ref)
			}
		case has:
			t.Errorf("%s event for %v carries landing_referring_domain = %v; want none", e.name, e.props["handle"], ref)
		}
	}
	if !reflect.DeepEqual(got, []string{"signup", "login", "signup"}) {
		t.Errorf("events = %v; want [signup login signup]", got)
	}
}

// TestGitHubOAuthCallbackRefusalKeepsNext: a cancelled or refused sign-in
// lands on /login still carrying the page it began on, so retrying from
// the login page returns there. Cancelling also consumes the state.
func TestGitHubOAuthCallbackRefusalKeepsNext(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	srv.ghClient = &fakeOAuthClient{profile: users.GitHubProfile{
		ID: 304, Login: "docs", Email: "docs@example.com", DisplayName: "Docs",
	}}
	const next = "/acme/web/tree/main?path=src"
	const wantNext = "next=%2Facme%2Fweb%2Ftree%2Fmain%3Fpath%3Dsrc"
	for _, tc := range []struct{ name, query, want string }{
		{"cancelled", "error=access_denied&state=st", "/login?err=cancelled&" + wantNext},
		{"refused", "code=c&state=st", "/login?err=signup_closed&" + wantNext},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv.testAuth().SignupMode = "closed"
			srv.ghStates.Put(context.Background(), "st", githuboauth.Pending{Next: next, ExpiresAt: timeNow().Add(10 * time.Minute)})
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, oauthCallbackRequest(tc.query))
			if w.Code != http.StatusFound || w.Header().Get("Location") != tc.want {
				t.Fatalf("callback = %d -> %q; want 302 %q", w.Code, w.Header().Get("Location"), tc.want)
			}
			if n, _ := srv.ghStates.Len(context.Background()); n != 0 {
				t.Error("the sign-in's state was not consumed")
			}
		})
	}
}

// TestGitHubOAuthCallbackConnectedNotSignIn: a GitHub account that is a
// user's connected account but not one of their sign-in methods lands on
// /login with github_not_sign_in, and makes no account.
func TestGitHubOAuthCallbackConnectedNotSignIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := newTestServerWithSeed(t)
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	srv.ghClient = &fakeOAuthClient{profile: users.GitHubProfile{ID: 305, Login: "kit-gh"}}
	kit, err := srv.users.Create(ctx, users.NewUser{Handle: "kit", Identity: users.Identity{
		Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-kit"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.users.SetGitHubAccount(ctx, kit.ULID, users.GitHubAccount{ID: 305, Login: "kit-gh"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.users.RemoveIdentity(ctx, kit.ULID, users.MethodGitHub, "", "305", nil); err != nil {
		t.Fatal(err)
	}
	srv.ghStates.Put(context.Background(), "st", githuboauth.Pending{Next: "/kit", ExpiresAt: timeNow().Add(10 * time.Minute)})
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, oauthCallbackRequest("code=c&state=st"))
	if want := "/login?err=github_not_sign_in&next=%2Fkit"; w.Code != http.StatusFound || w.Header().Get("Location") != want {
		t.Fatalf("callback = %d -> %q; want 302 %q", w.Code, w.Header().Get("Location"), want)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == "gs_session" && c.Value != "" {
			t.Error("the refused sign-in set a session")
		}
	}
	if _, ok := srv.users.ByHandle(ctx, "kit-gh"); ok {
		t.Error("the refused sign-in made an account")
	}
}

func TestGitHubOAuthStartSetsStateCookie(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghClient = &fakeOAuthClient{}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"

	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/github/start", nil))
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	var got *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == oauthStateCookieName {
			got = c
		}
	}
	if got == nil {
		t.Fatalf("no %s cookie; cookies=%v", oauthStateCookieName, w.Result().Cookies())
	}
	if got.Value != loc.Query().Get("state") {
		t.Errorf("cookie = %q; want the authorize URL's state %q", got.Value, loc.Query().Get("state"))
	}
	if !got.HttpOnly || got.SameSite != http.SameSiteLaxMode || got.Path != "/auth/github/" {
		t.Errorf("cookie attrs = HttpOnly %v SameSite %v Path %q; want true Lax /auth/github/",
			got.HttpOnly, got.SameSite, got.Path)
	}
}

// A callback from a browser that did not start the sign-in is refused and
// leaves the pending state in place: a forwarded callback URL must not sign
// the person who opens it in as someone else.
func TestGitHubOAuthCallbackRefusesStateFromAnotherBrowser(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cookie string
	}{
		{"no cookie", ""},
		{"other state", "state-other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServerWithSeed(t)
			srv.ghClient = &fakeOAuthClient{
				profile: users.GitHubProfile{ID: 77, Login: "attacker", Email: "a@example.com"},
			}
			srv.ghStates = githuboauth.NewPendingStore(timeNow)
			srv.ghConfig = githuboauth.Config{
				ClientID: "Iv1.abc", ClientSecret: "shh",
				CallbackURL: "https://gs.dev/auth/github/callback",
			}
			srv.testAuth().SignupMode = "open"
			srv.ghStates.Put(context.Background(), "state-x", githuboauth.Pending{
				Next: "/", ExpiresAt: timeNow().Add(10 * time.Minute),
			})

			req := httptest.NewRequest(http.MethodGet, "/auth/github/callback?code=c&state=state-x", nil)
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d; want 400", w.Code)
			}
			for _, c := range w.Result().Cookies() {
				if c.Name == sessions.CookieName && c.Value != "" {
					t.Errorf("session cookie set for a state this browser did not start")
				}
			}
			if _, ok, _ := srv.ghStates.Take(context.Background(), "state-x"); !ok {
				t.Errorf("pending state consumed by a refused callback")
			}
		})
	}
}

func TestGitHubOAuthCallbackExpiresStateCookie(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghClient = &fakeOAuthClient{
		profile: users.GitHubProfile{ID: 42, Login: "newbie", Email: "n@example.com"},
	}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	srv.ghStates.Put(context.Background(), "state-x", githuboauth.Pending{
		Next: "/", ExpiresAt: timeNow().Add(10 * time.Minute),
	})

	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, oauthCallbackRequest("code=c&state=state-x"))

	if w.Code != http.StatusFound {
		t.Fatalf("status = %d; want 302; body=%s", w.Code, w.Body.String())
	}
	var expired bool
	for _, c := range w.Result().Cookies() {
		if c.Name == oauthStateCookieName && c.MaxAge < 0 && c.Path == "/auth/github/" {
			expired = true
		}
	}
	if !expired {
		t.Errorf("state cookie not expired; cookies=%v", w.Result().Cookies())
	}
}

// The sign-in state store is shared by every anonymous visitor, so one
// client must not be able to fill it: a flood from one client key keeps
// only its newest MaxPendingPerClient states, and another client still
// starts a sign-in. The key is the rate limiters' (clientip.Key of the
// resolved client IP).
func TestGitHubOAuthStatesCappedPerClient(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghClient = &fakeOAuthClient{profile: users.GitHubProfile{ID: 7, Login: "existing"}}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	start := func(remote string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/auth/github/start", nil)
		req.RemoteAddr = remote
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusFound {
			t.Fatalf("start from %s: status %d; body=%s", remote, w.Code, w.Body.String())
		}
		loc, err := url.Parse(w.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return loc.Query().Get("state")
	}

	t.Run("a client's ninth state cancels its own oldest", func(t *testing.T) {
		var states []string
		for range githuboauth.MaxPendingPerClient + 1 {
			states = append(states, start("203.0.113.5:4000"))
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, oauthCallbackRequest("code=c&state="+states[0]))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "oauth_state_invalid") {
			t.Fatalf("the oldest state's callback = %d %s; want oauth_state_invalid", w.Code, w.Body.String())
		}
		w = httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, oauthCallbackRequest("code=c&state="+states[1]))
		if w.Code == http.StatusBadRequest {
			t.Fatalf("the second state's callback was refused: %s", w.Body.String())
		}
	})

	t.Run("a flood from one client does not block another", func(t *testing.T) {
		for i := 0; i < 1000; i++ {
			if err := srv.ghStates.Put(context.Background(), fmt.Sprintf("flood-%d", i), githuboauth.Pending{
				Next: "/", ClientKey: clientip.Key("2001:db8:1:2::7"), ExpiresAt: timeNow().Add(10 * time.Minute),
			}); err != nil {
				t.Fatalf("flood Put #%d: %v", i, err)
			}
		}
		// Another address in the flooding /64 is the same client.
		if n, _ := srv.ghStates.Len(context.Background()); n > 2*githuboauth.MaxPendingPerClient {
			t.Fatalf("Len = %d after the flood; want it bounded by the per-client cap", n)
		}
		if state := start("198.51.100.20:5000"); state == "" {
			t.Fatal("another client could not start a sign-in")
		}
	})
}

// A pending signup records who it is pending for, so the signup store is
// capped per client as the state store is.
func TestPendingSignupsCappedPerClient(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	var keys []string
	for i := range signup.MaxPendingPerClient + 1 {
		srv.ghClient = &fakeOAuthClient{profile: users.GitHubProfile{ID: int64(5000 + i), Login: fmt.Sprintf("newbie%d", i)}}
		state := fmt.Sprintf("st-%d", i)
		srv.ghStates.Put(context.Background(), state, githuboauth.Pending{Next: "/", ClientKey: "203.0.113.5", ExpiresAt: timeNow().Add(10 * time.Minute)})
		req := oauthCallbackRequest("code=c&state=" + state)
		req.RemoteAddr = "203.0.113.5:4000"
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Header().Get("Location") != "/signup/confirm" {
			t.Fatalf("callback %d: status %d, Location %q", i, w.Code, w.Header().Get("Location"))
		}
		key, ok := cookieValue(w.Result(), signupCookieName)
		if !ok {
			t.Fatal("no signup cookie")
		}
		keys = append(keys, key)
	}
	if p, ok, _ := srv.signups.Get(context.Background(), keys[1]); !ok || p.ClientKey != "203.0.113.5" {
		t.Fatalf("pending signup = %+v, %v; want it keyed by the client IP", p, ok)
	}
	if _, ok, _ := srv.signups.Get(context.Background(), keys[0]); ok {
		t.Error("the client's oldest pending signup survived its cap")
	}
	if w := postSignupConfirm(srv.Server, keys[len(keys)-1], "newbie-last"); w.Code != http.StatusFound {
		t.Fatalf("the newest pending signup could not finish: %d %s", w.Code, w.Body.String())
	}
}

// A hand-built invite cookie longer than any real token is no invite, so
// it cannot park a large string in a pending signup.
func TestInviteCookieLengthBound(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/signup", nil)
	req.AddCookie(&http.Cookie{Name: inviteCookieName, Value: strings.Repeat("t", maxInviteTokenLen+1)})
	if got := inviteTokenFromRequest(req); got != "" {
		t.Errorf("an oversized invite cookie was read (%d bytes)", len(got))
	}
	req = httptest.NewRequest(http.MethodGet, "/signup", nil)
	req.AddCookie(&http.Cookie{Name: inviteCookieName, Value: strings.Repeat("t", 43)})
	if got := inviteTokenFromRequest(req); len(got) != 43 {
		t.Errorf("a token-sized invite cookie was dropped")
	}
}

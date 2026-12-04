package httpapi

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// reauthEnv is a server with GitHub sign-in and dev auth on, a GitHub user
// octo signed in on a session whose sign-in is old, and the audit log on a
// database of its own.
type reauthEnv struct {
	srv    *testServer
	gh     *fakeOAuthClient
	octo   *users.User
	sid    string
	csrf   string
	audits *sql.DB
}

func newReauthEnv(t *testing.T) *reauthEnv {
	t.Helper()
	srv := newTestServerWithSeed(t)
	srv.WithDevAuth(true)
	audits := dbtest.Open(t)
	srv.WithAdminDB(audits)
	gh := &fakeOAuthClient{}
	srv.ghClient = gh
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{ClientID: "Iv1.abc", ClientSecret: "shh", CallbackURL: "https://gs.dev/auth/github/callback"}
	srv.testAuth().SignupMode = "open"
	octo, err := srv.users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 4242, Login: "Octo"}, "octo", ""))
	if err != nil {
		t.Fatalf("create octo: %v", err)
	}
	env := &reauthEnv{srv: srv, gh: gh, octo: octo, sid: "octo-session", csrf: "octo-csrf", audits: audits}
	srv.sessions.Put(context.Background(), env.sid, sessions.Session{
		// A full TTL left, so the auth middleware does not renew it.
		UserULID: octo.ULID, CSRFToken: env.csrf, ExpiresAt: time.Now().Add(sessions.TTL),
		AuthedAt: time.Now().Add(-time.Hour),
	})
	return env
}

// post is POST /auth/reauth from octo's browser with form, plus headers.
func (e *reauthEnv) post(form url.Values, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/auth/reauth", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: e.sid})
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

func (e *reauthEnv) form(method string, extra ...string) url.Values {
	f := url.Values{"csrf": {e.csrf}, "method": {method}, "next": {"/login/cli?h=abc"}}
	for i := 0; i+1 < len(extra); i += 2 {
		f.Set(extra[i], extra[i+1])
	}
	return f
}

// actions is the audit log's actions, oldest first.
func (e *reauthEnv) actions(t *testing.T) []string {
	t.Helper()
	rows, err := adminstate.ListAudit(context.Background(), db.New(e.audits), adminstate.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := len(rows) - 1; i >= 0; i-- {
		out = append(out, rows[i].Action)
	}
	return out
}

// rotated asserts w finished a re-authentication of octo: a new session
// with a sign-in time of now, the old one revoked, on to next.
func (e *reauthEnv) rotated(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login/cli?h=abc" {
		t.Fatalf("status %d, Location %q; want 303 to next; body=%s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	sid := sessionCookie(w)
	if sid == "" || sid == e.sid {
		t.Fatalf("session cookie %q; want a new id", sid)
	}
	if _, ok := e.srv.sessions.Get(context.Background(), e.sid); ok {
		t.Error("the old session survived the re-authentication")
	}
	sess, ok := e.srv.sessions.Get(context.Background(), sid)
	if !ok || sess.UserULID != e.octo.ULID || !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		t.Errorf("new session %+v (ok %v); want octo's, authenticated now", sess, ok)
	}
}

// refused asserts w sent the browser back to the re-authentication page
// with code, the session as it was.
func (e *reauthEnv) refused(t *testing.T, w *httptest.ResponseRecorder, code string) {
	t.Helper()
	want := reauthPageURL("/login/cli?h=abc", code)
	if w.Header().Get("Location") != want {
		t.Errorf("status %d, Location %q; want %q", w.Code, w.Header().Get("Location"), want)
	}
	if sessionCookie(w) != "" {
		t.Error("a refused re-authentication set a session cookie")
	}
	if sess, ok := e.srv.sessions.Get(context.Background(), e.sid); !ok || sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		t.Errorf("session after a refusal = %+v (ok %v); want it kept, still not recent", sess, ok)
	}
}

func TestReauthDevProvesTheSessionsOwnUser(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	e.rotated(t, e.post(e.form("dev", "handle", "Octo"), nil))
	if got := e.actions(t); len(got) != 1 || got[0] != "auth.reauth" {
		t.Errorf("audit = %v; want [auth.reauth]", got)
	}
}

// Dev re-authentication as another handle, or one no account has (dev
// login would create it; re-authentication never does), proves nothing.
func TestReauthDevAsAnotherAccountIsRefused(t *testing.T) {
	t.Parallel()
	for _, handle := range []string{"joel", "nobody-yet", "Not A Handle"} {
		e := newReauthEnv(t)
		e.refused(t, e.post(e.form("dev", "handle", handle), nil), "reauth_wrong_account")
		if got := e.actions(t); len(got) != 1 || got[0] != "auth.reauth_wrong_account" {
			t.Errorf("%q: audit = %v; want [auth.reauth_wrong_account]", handle, got)
		}
		if _, ok := e.srv.users.ByHandle(context.Background(), "nobody-yet"); ok {
			t.Error("re-authentication created an account")
		}
	}
}

// A form without the session's token, such as one left open in another
// tab while this session rotated, goes back to the page with csrf_invalid:
// it is a page navigation, so it gets the page, not a JSON error.
func TestReauthRefusesWithoutTheSessionsToken(t *testing.T) {
	t.Parallel()
	for name, csrf := range map[string]string{"missing": "", "wrong": "nope"} {
		e := newReauthEnv(t)
		e.refused(t, e.post(e.form("dev", "handle", "octo", "csrf", csrf), nil), "csrf_invalid")
		if got := e.actions(t); len(got) != 0 {
			t.Errorf("%s token: audit = %v; want none", name, got)
		}
	}
}

// Cross-origin POSTs get a 403 nothing may cache.
func TestReauthRefusesCrossOrigin(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	w := e.post(e.form("dev", "handle", "octo"), map[string]string{"Sec-Fetch-Site": "cross-site"})
	if w.Code != http.StatusForbidden || sessionCookie(w) != "" {
		t.Errorf("cross-site: status %d; want 403 and no session", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q; want no-store", got)
	}
}

// A re-authentication near the session's expiry sets one gs_session
// cookie, the new session's: the auth middleware does not renew the old
// one on the way in.
func TestReauthSetsOneSessionCookie(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	e.srv.sessions.Put(context.Background(), e.sid, sessions.Session{
		UserULID: e.octo.ULID, CSRFToken: e.csrf, ExpiresAt: time.Now().Add(time.Hour),
		AuthedAt: time.Now().Add(-time.Hour),
	})
	w := e.post(e.form("dev", "handle", "octo"), nil)
	e.rotated(t, w)
	var n int
	for _, c := range w.Result().Cookies() {
		if c.Name == sessions.CookieName {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d gs_session cookies set; want 1", n)
	}
}

func TestReauthSignedOutGoesToSignIn(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	e.sid = "no-such-session"
	w := e.post(e.form("dev", "handle", "octo"), nil)
	if want := "/login?next=" + url.QueryEscape("/login/cli?h=abc"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
		t.Errorf("status %d, Location %q; want 303 to %q", w.Code, w.Header().Get("Location"), want)
	}
}

// A method the server does not offer, or the account does not have, is
// refused: joel has no GitHub sign-in.
func TestReauthRefusesAMethodTheAccountLacks(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	e.refused(t, e.post(e.form("passkey"), nil), "invalid_request")
	joel, _ := e.srv.users.ByULID(context.Background(), e.srv.testUserULID)
	e.srv.sessions.Put(context.Background(), "joel-session", sessions.Session{UserULID: joel.ULID, CSRFToken: "joel-csrf", ExpiresAt: time.Now().Add(sessions.TTL)})
	e.sid, e.csrf = "joel-session", "joel-csrf"
	if w := e.post(e.form("github"), nil); w.Header().Get("Location") != reauthPageURL("/login/cli?h=abc", "invalid_request") || sessionCookie(w) != "" {
		t.Errorf("github for an account without it: status %d, Location %q; want the page with invalid_request", w.Code, w.Header().Get("Location"))
	}
	ms, err := e.srv.ReauthMethods(context.Background(), joel)
	if err != nil || len(ms) != 1 || ms[0].Name() != "dev" {
		t.Errorf("joel's methods = %v (%v); want dev alone", ms, err)
	}
}

// githubReauth starts a GitHub re-authentication and comes back through
// the callback with GitHub vouching for profile.
func (e *reauthEnv) githubReauth(t *testing.T, profile users.GitHubProfile) *httptest.ResponseRecorder {
	t.Helper()
	w := e.post(e.form("github"), nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("start: status %d; body=%s", w.Code, w.Body.String())
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || loc.Host != "github.com" {
		t.Fatalf("start went to %q; want GitHub", w.Header().Get("Location"))
	}
	if loc.Query().Get("login") != "Octo" {
		t.Errorf("authorize URL suggests %q; want the user's own login", loc.Query().Get("login"))
	}
	state, ok := cookieValue(w.Result(), oauthStateCookieName)
	if !ok || state != loc.Query().Get("state") {
		t.Fatalf("state cookie %q; want the authorize URL's state", state)
	}
	e.gh.profile = profile
	req := oauthCallbackRequest("code=c&state=" + url.QueryEscape(state))
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: e.sid})
	cb := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(cb, req)
	return cb
}

func TestReauthGitHubProvesTheSessionsOwnUser(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	e.rotated(t, e.githubReauth(t, users.GitHubProfile{ID: 4242, Login: "Octo"}))
	if got := e.actions(t); len(got) != 1 || got[0] != "auth.reauth" {
		t.Errorf("audit = %v; want [auth.reauth]", got)
	}
}

// GitHub vouching for another GitStack account's GitHub, or for a GitHub
// account no one signs in with, does not re-authenticate octo, and signs
// no one in.
func TestReauthGitHubAsAnotherAccountIsRefused(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	if _, err := e.srv.users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 77, Login: "mallory"}, "mallory", "")); err != nil {
		t.Fatal(err)
	}
	e.refused(t, e.githubReauth(t, users.GitHubProfile{ID: 77, Login: "mallory"}), "reauth_wrong_account")
	e.refused(t, e.githubReauth(t, users.GitHubProfile{ID: 999, Login: "stranger"}), "reauth_wrong_account")
	if _, ok := e.srv.users.ByHandle(context.Background(), "stranger"); ok {
		t.Error("a re-authentication created an account")
	}
}

// The browser signed in as someone else while GitHub was out: the
// re-authentication was for octo, so it fails even though GitHub vouched
// for octo.
func TestReauthGitHubAfterTheSessionChangedIsRefused(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	w := e.post(e.form("github"), nil)
	state, _ := cookieValue(w.Result(), oauthStateCookieName)
	e.srv.sessions.Put(context.Background(), "joel-session", sessions.Session{UserULID: e.srv.testUserULID, CSRFToken: "c", ExpiresAt: time.Now().Add(sessions.TTL)})
	e.gh.profile = users.GitHubProfile{ID: 4242, Login: "Octo"}
	req := oauthCallbackRequest("code=c&state=" + url.QueryEscape(state))
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "joel-session"})
	cb := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(cb, req)
	if want := reauthPageURL("/login/cli?h=abc", "reauth_wrong_account"); cb.Header().Get("Location") != want || sessionCookie(cb) != "" {
		t.Errorf("status %d, Location %q; want %q and no session", cb.Code, cb.Header().Get("Location"), want)
	}
}

func TestReauthGitHubCancelledReturnsToThePage(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	w := e.post(e.form("github"), nil)
	state, _ := cookieValue(w.Result(), oauthStateCookieName)
	req := oauthCallbackRequest("error=access_denied&state=" + url.QueryEscape(state))
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: e.sid})
	cb := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(cb, req)
	e.refused(t, cb, "cancelled")
}

// Dev login is anonymous, so cross-origin protection stands in for the
// session's CSRF token: another site cannot sign a browser in.
func TestDevLoginRefusesCrossOrigin(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.WithDevAuth(true)
	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login", strings.NewReader(`{"handle":"joel"}`))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || sessionCookie(w) != "" {
		t.Errorf("status %d; want 403 and no session", w.Code)
	}
}

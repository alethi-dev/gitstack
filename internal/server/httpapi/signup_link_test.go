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
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// linkSignupEnv is an open-mode server with dev login, whose GitHub
// vouches for octo (42), a GitHub account no one has, and nia, an account
// that signs in with a passkey.
type linkSignupEnv struct {
	srv    *testServer
	nia    *users.User
	audits *sql.DB
}

func newLinkSignupEnv(t *testing.T) *linkSignupEnv {
	t.Helper()
	srv := newSignupServer(t, users.GitHubProfile{ID: 42, Login: "octo", AvatarURL: "https://a/42",
		Email: "octo@example.com", VerifiedEmails: []string{"octo@example.com"}})
	srv.WithDevAuth(true)
	audits := dbtest.Open(t)
	srv.WithAdminDB(audits)
	nia, err := srv.users.Create(context.Background(), users.NewUser{Handle: "nia", Identity: users.Identity{Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-nia"}})
	if err != nil {
		t.Fatal(err)
	}
	return &linkSignupEnv{srv: srv, nia: nia, audits: audits}
}

// signIn gives nia a browser session whose sign-in was at authedAt.
func (e *linkSignupEnv) signIn(authedAt time.Time) *http.Cookie {
	e.srv.sessions.Put(context.Background(), "nia-session", sessions.Session{
		UserULID: e.nia.ULID, CSRFToken: "nia-csrf", ExpiresAt: time.Now().Add(sessions.TTL), AuthedAt: authedAt,
	})
	return &http.Cookie{Name: sessions.CookieName, Value: "nia-session"}
}

// choose posts the confirm page's "Add this GitHub to it" for key.
func (e *linkSignupEnv) choose(t *testing.T, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/signup/confirm", strings.NewReader(url.Values{"action": {"link"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: signupCookieName, Value: key})
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

// link is GET /signup/link from the browser holding key and cookies.
func (e *linkSignupEnv) link(t *testing.T, key string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return signupGet(t, e.srv.Server, "/signup/link", append([]*http.Cookie{{Name: signupCookieName, Value: key}}, cookies...)...)
}

// add posts the link page's form from the browser holding key and
// cookies: csrf as its token, action "" for Add GitHub.
func (e *linkSignupEnv) add(t *testing.T, key, csrf, action string, header map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"csrf": {csrf}}
	if action != "" {
		form.Set("action", action)
	}
	req := httptest.NewRequest(http.MethodPost, "/signup/link", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	req.AddCookie(&http.Cookie{Name: signupCookieName, Value: key})
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

// githubSignsIn is who signs in with GitHub 42, "" for no one.
func (e *linkSignupEnv) githubSignsIn(t *testing.T) string {
	t.Helper()
	id := users.GitHubIdentity(42, "")
	u, ok, err := e.srv.users.ByIdentity(context.Background(), id.Method, id.Provider, id.Subject)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return u.Handle
}

func (e *linkSignupEnv) actions(t *testing.T) []string {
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

// The whole flow: the picker offers the link, the choice goes to a sign-in
// without GitHub, and once nia has signed in the GitHub account is her
// sign-in, audited, with no second account made. The link is spent.
func TestSignupLinkAddsTheGitHubToTheAccount(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	key := startSignup(t, e.srv.Server, "")
	if w := signupGet(t, e.srv.Server, "/signup/confirm", &http.Cookie{Name: signupCookieName, Value: key}); !strings.Contains(w.Body.String(), "data-signup-link") {
		t.Fatalf("the picker does not offer the link:\n%s", w.Body.String())
	}
	if w := e.choose(t, key); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/signup/link" {
		t.Fatalf("choose = %d %q; want 303 to /signup/link", w.Code, w.Header().Get("Location"))
	}

	page := e.link(t, key)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "data-signup-link-signin") || !strings.Contains(body, ">octo<") {
		t.Fatalf("sign-in page = %d:\n%s", page.Code, body)
	}
	if strings.Contains(body, "/auth/github/start") {
		t.Error("the link's sign-in offers GitHub")
	}
	if !strings.Contains(body, `id="gs-dev-login-form"`) || !strings.Contains(body, `data-next="%2Fsignup%2Flink"`) {
		t.Errorf("the dev sign-in does not come back to the link:\n%s", body)
	}

	// Signed in: a page that names both accounts, and links nothing.
	page = e.link(t, key, e.signIn(time.Now()))
	body = page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "Add @octo to @nia?") ||
		!strings.Contains(body, `name="csrf" value="nia-csrf"`) || !strings.Contains(body, "data-signup-link-switch") {
		t.Fatalf("confirm page = %d:\n%s", page.Code, body)
	}
	if got := e.githubSignsIn(t); got != "" {
		t.Fatalf("the GET linked GitHub 42 to %q", got)
	}

	w := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now()))
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/settings#sign-in" {
		t.Fatalf("link = %d %q; want 302 to /settings#sign-in; body=%s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	if got := e.githubSignsIn(t); got != "nia" {
		t.Fatalf("GitHub 42 signs in %q; want nia", got)
	}
	if u, _ := e.srv.users.ByHandle(context.Background(), "octo"); u != nil {
		t.Error("the link made an account too")
	}
	rows, err := adminstate.ListAudit(context.Background(), db.New(e.audits), adminstate.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Action != "auth.method_add" || !strings.Contains(rows[0].Args, `"via":"signup_link"`) {
		t.Errorf("audit = %+v; want one auth.method_add via signup_link", rows)
	}
	// The emails GitHub's sign-in read are nia's now.
	wantGitHubEmails(t, e.srv.Server, e.nia.ULID, "octo@example.com", "octo@example.com")
	if c, ok := cookieValue(w.Result(), signupCookieName); !ok || c != "" {
		t.Errorf("signup cookie after the link = %q (set %v); want it cleared", c, ok)
	}
	if again := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now())); again.Code != http.StatusGone {
		t.Fatalf("second link = %d; want 410", again.Code)
	}
}

// A planted gs_signup cookie and a link to the page add nothing: the GET
// never links, and the POST needs the session's own CSRF token and a
// same-origin form.
func TestSignupLinkPostNeedsTheSessionsToken(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	key := startSignup(t, e.srv.Server, "")
	e.choose(t, key)
	for _, csrf := range []string{"", "someone-elses"} {
		w := e.add(t, key, csrf, "", nil, e.signIn(time.Now()))
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/signup/link?err=csrf_invalid" {
			t.Fatalf("csrf %q: post = %d %q; want 303 back to the page", csrf, w.Code, w.Header().Get("Location"))
		}
	}
	if w := e.add(t, key, "nia-csrf", "", map[string]string{"Sec-Fetch-Site": "cross-site"}, e.signIn(time.Now())); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site post = %d; want 403", w.Code)
	}
	if got := e.githubSignsIn(t); got != "" {
		t.Fatalf("GitHub 42 signs in %q; want no one", got)
	}
	page := e.link(t, key, e.signIn(time.Now()))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "data-signup-link-confirm") {
		t.Fatalf("the pending link was spent by a refused post: %d", page.Code)
	}
	if w := signupGet(t, e.srv.Server, "/signup/link?err=csrf_invalid", &http.Cookie{Name: signupCookieName, Value: key}, e.signIn(time.Now())); !strings.Contains(w.Body.String(), "This page was out of date. Try again.") {
		t.Errorf("the refusal is not shown:\n%s", w.Body.String())
	}
}

// "Sign in as someone else" signs this browser out and goes back to the
// link's sign-in; the pending link waits.
func TestSignupLinkSignInAsSomeoneElse(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	key := startSignup(t, e.srv.Server, "")
	e.choose(t, key)
	w := e.add(t, key, "nia-csrf", "switch", nil, e.signIn(time.Now()))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/signup/link" {
		t.Fatalf("switch = %d %q; want 303 to /signup/link", w.Code, w.Header().Get("Location"))
	}
	if _, ok := e.srv.sessions.Get(context.Background(), "nia-session"); ok {
		t.Error("the session outlived the switch")
	}
	if c, ok := cookieValue(w.Result(), sessions.CookieName); !ok || c != "" {
		t.Errorf("session cookie after the switch = %q (set %v); want it cleared", c, ok)
	}
	if page := e.link(t, key); !strings.Contains(page.Body.String(), "data-signup-link-signin") {
		t.Fatalf("after the switch the page is not the sign-in:\n%s", page.Body.String())
	}
	if got := e.githubSignsIn(t); got != "" {
		t.Fatalf("GitHub 42 signs in %q; want no one", got)
	}
}

// The link page's "Create a new account" goes back to the picker, which
// undoes the choice.
func TestSignupLinkBackToThePickerUndoesTheChoice(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	key := startSignup(t, e.srv.Server, "")
	e.choose(t, key)
	if w := signupGet(t, e.srv.Server, "/signup/confirm", &http.Cookie{Name: signupCookieName, Value: key}); w.Code != http.StatusOK {
		t.Fatalf("picker = %d", w.Code)
	}
	if p, _, _ := e.srv.signups.Get(context.Background(), key); p.LinkChosen {
		t.Fatal("the picker kept the link choice")
	}
	if w := e.link(t, key, e.signIn(time.Now())); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/signup/confirm" {
		t.Fatalf("link after going back = %d %q; want 303 to the picker", w.Code, w.Header().Get("Location"))
	}
}

// A disabled account's session counts as signed out: the page is the
// sign-in, and a post links nothing.
func TestSignupLinkRefusesADisabledAccount(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	key := startSignup(t, e.srv.Server, "")
	e.choose(t, key)
	disabled := true
	if _, err := e.srv.users.SetAccess(context.Background(), e.nia.ULID, users.AccessChange{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if page := e.link(t, key, e.signIn(time.Now())); !strings.Contains(page.Body.String(), "data-signup-link-signin") {
		t.Fatalf("a disabled account got the confirm page:\n%s", page.Body.String())
	}
	if w := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now())); w.Header().Get("Location") != "/signup/link" {
		t.Fatalf("post = %d %q; want 303 back to the sign-in", w.Code, w.Header().Get("Location"))
	}
	if got := e.githubSignsIn(t); got != "" {
		t.Fatalf("GitHub 42 signs in %q; want no one", got)
	}
}

// Visiting the link without choosing it on the picker links nothing.
func TestSignupLinkNeedsTheChoice(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	key := startSignup(t, e.srv.Server, "")
	w := e.link(t, key, e.signIn(time.Now()))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/signup/confirm" {
		t.Fatalf("link without the choice = %d %q; want 303 to the picker", w.Code, w.Header().Get("Location"))
	}
	if w := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now())); w.Header().Get("Location") != "/signup/confirm" {
		t.Fatalf("post without the choice = %d %q; want 303 to the picker", w.Code, w.Header().Get("Location"))
	}
	if got := e.githubSignsIn(t); got != "" {
		t.Fatalf("GitHub 42 signs in %q; want no one", got)
	}
}

// A browser signed in long ago re-authenticates first, and the pending
// link waits for it.
func TestSignupLinkNeedsARecentSignIn(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	key := startSignup(t, e.srv.Server, "")
	e.choose(t, key)
	w := e.link(t, key, e.signIn(time.Now().Add(-time.Hour)))
	if want := reauthPageURL("/signup/link", ""); w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
		t.Fatalf("stale link = %d %q; want 303 to %s", w.Code, w.Header().Get("Location"), want)
	}
	if got := e.githubSignsIn(t); got != "" {
		t.Fatalf("GitHub 42 signs in %q; want no one yet", got)
	}
	if w := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now().Add(-time.Hour))); w.Header().Get("Location") != reauthPageURL("/signup/link", "") {
		t.Fatalf("stale post = %d %q; want the re-authentication", w.Code, w.Header().Get("Location"))
	}
	if w := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now())); w.Header().Get("Location") != "/settings#sign-in" {
		t.Fatalf("link after re-authenticating = %d %q", w.Code, w.Header().Get("Location"))
	}
}

// The GitHub account was taken while the person signed in: refused, and
// nia keeps no GitHub.
func TestSignupLinkRefusesATakenGitHub(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	key := startSignup(t, e.srv.Server, "")
	e.choose(t, key)
	if _, err := e.srv.users.SetGitHubAccount(context.Background(), e.srv.testUserULID, users.GitHubAccount{ID: 42, Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	w := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now()))
	if want := signInSettingsErrURL("github_account_taken"); w.Header().Get("Location") != want {
		t.Fatalf("link = %d %q; want %s", w.Code, w.Header().Get("Location"), want)
	}
	if got, _ := e.srv.users.ByULID(context.Background(), e.nia.ULID); got.GitHubID != 0 {
		t.Fatalf("nia's GitHub = %d; want none", got.GitHubID)
	}
	if got := e.actions(t); len(got) != 0 {
		t.Errorf("audit = %v; want none", got)
	}
}

// Signed in to an account that has another GitHub account, the page says
// so at once and offers no Add GitHub.
func TestSignupLinkPageRefusesAnAccountWithAnotherGitHub(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	if _, err := e.srv.users.SetGitHubAccount(context.Background(), e.nia.ULID, users.GitHubAccount{ID: 77, Login: "nia-gh"}); err != nil {
		t.Fatal(err)
	}
	key := startSignup(t, e.srv.Server, "")
	e.choose(t, key)
	page := e.link(t, key, e.signIn(time.Now()))
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "This account already has a GitHub account, @nia-gh.") ||
		strings.Contains(body, "data-signup-link-add") || !strings.Contains(body, "data-signup-link-switch") {
		t.Fatalf("page = %d:\n%s", page.Code, body)
	}
}

// An account that has another GitHub account already is refused.
func TestSignupLinkRefusesAnAccountWithAnotherGitHub(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	if _, err := e.srv.users.SetGitHubAccount(context.Background(), e.nia.ULID, users.GitHubAccount{ID: 77, Login: "nia-gh"}); err != nil {
		t.Fatal(err)
	}
	key := startSignup(t, e.srv.Server, "")
	e.choose(t, key)
	w := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now()))
	if want := signInSettingsErrURL("github_account_other"); w.Header().Get("Location") != want {
		t.Fatalf("link = %d %q; want %s", w.Code, w.Header().Get("Location"), want)
	}
	if got := e.githubSignsIn(t); got != "" {
		t.Fatalf("GitHub 42 signs in %q; want no one", got)
	}
}

// The pending link lasts as long as the signup it came from: once that
// expires, nothing is linked.
func TestSignupLinkExpires(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	key := startSignup(t, e.srv.Server, "")
	e.choose(t, key)
	p, ok, _ := e.srv.signups.Take(context.Background(), key)
	if !ok || !p.LinkChosen {
		t.Fatalf("pending after the choice = %+v (%v); want it marked for a link", p, ok)
	}
	p.ExpiresAt = time.Now().Add(-time.Second)
	if err := e.srv.signups.Put(context.Background(), key, p); err != nil {
		t.Fatal(err)
	}
	w := e.link(t, key, e.signIn(time.Now()))
	if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), `data-signup-confirm="expired"`) {
		t.Fatalf("expired link = %d; want 410 expired", w.Code)
	}
	if w := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now())); w.Code != http.StatusGone {
		t.Fatalf("expired post = %d; want 410", w.Code)
	}
	if got := e.githubSignsIn(t); got != "" {
		t.Fatalf("GitHub 42 signs in %q; want no one", got)
	}
}

// A server with GitHub as its only method has no other way to sign in to
// an account, so the picker offers no link and refuses the choice.
func TestSignupLinkNeedsAnotherMethod(t *testing.T) {
	t.Parallel()
	srv := newSignupServer(t, users.GitHubProfile{ID: 42, Login: "octo"})
	key := startSignup(t, srv.Server, "")
	if w := signupGet(t, srv.Server, "/signup/confirm", &http.Cookie{Name: signupCookieName, Value: key}); strings.Contains(w.Body.String(), "data-signup-link") {
		t.Fatal("a GitHub-only server offers the link")
	}
	e := &linkSignupEnv{srv: srv}
	if w := e.choose(t, key); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/signup/confirm" {
		t.Fatalf("choose = %d %q; want 303 back to the picker", w.Code, w.Header().Get("Location"))
	}
	if p, _, _ := srv.signups.Get(context.Background(), key); p.LinkChosen {
		t.Error("the choice was kept")
	}
}

// githubCallback runs /auth/github/start and its callback, and returns the
// callback's answer.
func githubCallback(t *testing.T, srv *Server) *httptest.ResponseRecorder {
	t.Helper()
	start := httptest.NewRecorder()
	srv.Handler().ServeHTTP(start, httptest.NewRequest(http.MethodGet, "/auth/github/start", nil))
	loc, err := url.Parse(start.Header().Get("Location"))
	if err != nil || start.Code != http.StatusFound {
		t.Fatalf("start = %d %q", start.Code, start.Header().Get("Location"))
	}
	cb := httptest.NewRecorder()
	srv.Handler().ServeHTTP(cb, oauthCallbackRequest("code=c&state="+loc.Query().Get("state")))
	return cb
}

// In closed mode an unknown GitHub account cannot make an account, but it
// can still go to one the person has: the callback lands on the login
// page's refusal, as before, with link=1 so the page offers the link; the
// link's sign-in says why no account can be made and leads back there.
// The picker is out of reach, the handle check does not answer, and the
// link works.
func TestSignupLinkWhenSignupIsRefused(t *testing.T) {
	t.Parallel()
	e := newLinkSignupEnv(t)
	e.srv.testAuth().SignupMode = "closed"
	cb := githubCallback(t, e.srv.Server)
	key, ok := cookieValue(cb.Result(), signupCookieName)
	if !ok || cb.Header().Get("Location") != "/login?err=signup_closed&link=1" {
		t.Fatalf("callback = %d %q; want the login page's refusal with the link", cb.Code, cb.Header().Get("Location"))
	}
	// A refused signup is no way to probe which handles are free.
	if w := signupGet(t, e.srv.Server, "/signup/handle?handle=free-one", &http.Cookie{Name: signupCookieName, Value: key}); w.Code != http.StatusForbidden {
		t.Fatalf("handle check for a refused signup = %d; want 403", w.Code)
	}
	page := e.link(t, key)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "data-signup-link-refused") ||
		!strings.Contains(body, "This server is not accepting new signups.") ||
		!strings.Contains(body, `href="/login?err=signup_closed&amp;link=1"`) || strings.Contains(body, "Create a new account") {
		t.Fatalf("sign-in page = %d:\n%s", page.Code, body)
	}
	if w := signupGet(t, e.srv.Server, "/signup/confirm", &http.Cookie{Name: signupCookieName, Value: key}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/signup/link" {
		t.Fatalf("picker = %d %q; want 303 to the link", w.Code, w.Header().Get("Location"))
	}
	if w := postSignupConfirm(e.srv.Server, key, "octo"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/signup/link" {
		t.Fatalf("create = %d %q; want 303 to the link", w.Code, w.Header().Get("Location"))
	}
	if u, _ := e.srv.users.ByHandle(context.Background(), "octo"); u != nil {
		t.Fatal("a refused signup made an account")
	}
	if w := e.add(t, key, "nia-csrf", "", nil, e.signIn(time.Now())); w.Header().Get("Location") != "/settings#sign-in" {
		t.Fatalf("link = %d %q; want /settings#sign-in", w.Code, w.Header().Get("Location"))
	}
	if got := e.githubSignsIn(t); got != "nia" {
		t.Fatalf("GitHub 42 signs in %q; want nia", got)
	}
}

// With no way into an account but GitHub, a refused signup ends on the
// login page as before.
func TestSignupRefusedWithoutAnotherMethodGoesToLogin(t *testing.T) {
	t.Parallel()
	srv := newSignupServer(t, users.GitHubProfile{ID: 42, Login: "octo"})
	srv.testAuth().SignupMode = "closed"
	cb := githubCallback(t, srv.Server)
	if loc := cb.Header().Get("Location"); !strings.HasPrefix(loc, "/login?err=signup_closed") {
		t.Fatalf("callback = %d %q; want the login page's signup_closed", cb.Code, loc)
	}
	if _, ok := cookieValue(cb.Result(), signupCookieName); ok {
		t.Error("a refused signup with nothing to link set a pending signup")
	}
}

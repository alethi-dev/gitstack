package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// linkEnv is reauthEnv with octo signed in recently and GitHub sign-in
// unlinked: octo's GitHub account (4242) is still connected, and octo
// signs in with a passkey.
func newLinkEnv(t *testing.T) *reauthEnv {
	t.Helper()
	e := newReauthEnv(t)
	ctx := context.Background()
	if err := e.srv.users.AddIdentity(ctx, users.Identity{UserULID: e.octo.ULID, Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-octo"}); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.users.RemoveIdentity(ctx, e.octo.ULID, users.MethodGitHub, "", "4242", nil); err != nil {
		t.Fatal(err)
	}
	e.recent()
	return e
}

// recent marks octo's session as just signed in.
func (e *reauthEnv) recent() {
	e.srv.sessions.Put(context.Background(), e.sid, sessions.Session{
		UserULID: e.octo.ULID, CSRFToken: e.csrf, ExpiresAt: time.Now().Add(sessions.TTL), AuthedAt: time.Now(),
	})
}

// postLink is POST /auth/github/link from octo's browser with csrf.
func (e *reauthEnv) postLink(csrf string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/auth/github/link", strings.NewReader(url.Values{"csrf": {csrf}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: e.sid})
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

// link starts a link from octo's browser and comes back through the
// callback, from the browser holding session sid, with GitHub vouching
// for profile.
func (e *reauthEnv) link(t *testing.T, profile users.GitHubProfile, sid string) *httptest.ResponseRecorder {
	t.Helper()
	w := e.postLink(e.csrf, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("start: status %d, Location %q; body=%s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || loc.Host != "github.com" {
		t.Fatalf("start went to %q; want GitHub", w.Header().Get("Location"))
	}
	if loc.Query().Get("login") != e.octo.GitHubLogin {
		t.Errorf("authorize URL suggests %q; want the connected account %q", loc.Query().Get("login"), e.octo.GitHubLogin)
	}
	state, ok := cookieValue(w.Result(), oauthStateCookieName)
	if !ok || state != loc.Query().Get("state") {
		t.Fatalf("state cookie %q; want the authorize URL's state", state)
	}
	e.gh.profile = profile
	req := oauthCallbackRequest("code=c&state=" + url.QueryEscape(state))
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	cb := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(cb, req)
	return cb
}

// githubSignIn is who signs in with GitHub account id, "" for no one.
func (e *reauthEnv) githubSignIn(t *testing.T, id int64) string {
	t.Helper()
	gid := users.GitHubIdentity(id, "")
	u, ok, err := e.srv.users.ByIdentity(context.Background(), gid.Method, gid.Provider, gid.Subject)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return u.ULID
}

func wantLocation(t *testing.T, w *httptest.ResponseRecorder, want string) {
	t.Helper()
	if got := w.Header().Get("Location"); got != want {
		t.Fatalf("status %d, Location %q; want %q; body=%s", w.Code, got, want, w.Body.String())
	}
}

// Linking the connected account brings GitHub sign-in back: the identity,
// an audit row, back to the section, and no new session.
func TestGitHubLinkAddsTheSignIn(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	cb := e.link(t, users.GitHubProfile{ID: 4242, Login: "Octo", AvatarURL: "https://a/4242"}, e.sid)
	wantLocation(t, cb, "/settings#sign-in")
	if e.githubSignIn(t, 4242) != e.octo.ULID {
		t.Fatal("octo does not sign in with GitHub after the link")
	}
	if sessionCookie(cb) != "" {
		t.Error("a link set a session cookie")
	}
	if _, ok := e.srv.sessions.Get(context.Background(), e.sid); !ok {
		t.Error("a link ended the session")
	}
	if got := e.actions(t); len(got) != 1 || got[0] != "auth.method_add" {
		t.Errorf("audit = %v; want [auth.method_add]", got)
	}
}

// Linking the sign-in the account has already (a second tab, a stale
// page) changes nothing, so it is not audited.
func TestGitHubLinkOfALinkedSignInIsNotAudited(t *testing.T) {
	t.Parallel()
	e := newReauthEnv(t)
	e.recent()
	wantLocation(t, e.link(t, users.GitHubProfile{ID: 4242, Login: "Octo"}, e.sid), "/settings#sign-in")
	if e.githubSignIn(t, 4242) != e.octo.ULID {
		t.Fatal("octo lost GitHub sign-in")
	}
	if got := e.actions(t); len(got) != 0 {
		t.Errorf("audit = %v; want none", got)
	}
}

// A user with no GitHub account links one: it becomes their connected
// account and their sign-in.
func TestGitHubLinkConnectsANewAccount(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	nia, err := e.srv.users.Create(context.Background(), users.NewUser{Handle: "nia", Identity: users.Identity{Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-nia"}})
	if err != nil {
		t.Fatal(err)
	}
	e.octo, e.sid = nia, "nia-session"
	e.recent()
	cb := e.link(t, users.GitHubProfile{ID: 5151, Login: "Nia"}, e.sid)
	wantLocation(t, cb, "/settings#sign-in")
	if e.githubSignIn(t, 5151) != nia.ULID {
		t.Fatal("nia does not sign in with GitHub after the link")
	}
	if got, _ := e.srv.users.ByULID(context.Background(), nia.ULID); got.GitHubID != 5151 || got.GitHubLogin != "Nia" {
		t.Errorf("nia's GitHub account = (%d, %q); want (5151, Nia)", got.GitHubID, got.GitHubLogin)
	}
}

// The link stores the emails GitHub's sign-in read, as a GitHub sign-in
// would, rather than leaving them to the next one.
func TestGitHubLinkStoresTheEmails(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	nia, err := e.srv.users.Create(context.Background(), users.NewUser{Handle: "nia", Identity: users.Identity{Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-nia"}})
	if err != nil {
		t.Fatal(err)
	}
	e.octo, e.sid = nia, "nia-session"
	e.recent()
	cb := e.link(t, users.GitHubProfile{ID: 5151, Login: "Nia", Email: "nia@example.com", VerifiedEmails: []string{"nia@example.com", "nia@work.example"}}, e.sid)
	wantLocation(t, cb, "/settings#sign-in")
	wantGitHubEmails(t, e.srv.Server, nia.ULID, "nia@example.com", "nia@example.com", "nia@work.example")
}

// An account email the user already has is kept; only the GitHub list
// is stored.
func TestGitHubLinkKeepsTheAccountEmail(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	nia, err := e.srv.users.Create(context.Background(), users.NewUser{Handle: "nia", Email: "nia@own.example", Identity: users.Identity{Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-nia"}})
	if err != nil {
		t.Fatal(err)
	}
	e.octo, e.sid = nia, "nia-session"
	e.recent()
	cb := e.link(t, users.GitHubProfile{ID: 5151, Login: "Nia", Email: "nia@example.com", VerifiedEmails: []string{"nia@example.com"}}, e.sid)
	wantLocation(t, cb, "/settings#sign-in")
	wantGitHubEmails(t, e.srv.Server, nia.ULID, "nia@own.example", "nia@example.com")
}

// wantGitHubEmails fails unless the user's account email is email and
// their GitHub emails are exactly verified, in address order.
func wantGitHubEmails(t *testing.T, srv *Server, userULID, email string, verified ...string) {
	t.Helper()
	u, ok := srv.users.ByULID(context.Background(), userULID)
	if !ok {
		t.Fatal("user missing")
	}
	if u.Email != email {
		t.Errorf("account email = %q; want %q", u.Email, email)
	}
	got, err := srv.users.Emails(context.Background(), userULID)
	if err != nil {
		t.Fatal(err)
	}
	var addrs []string
	for _, e := range got {
		if e.Source == users.EmailSourceGitHub {
			addrs = append(addrs, e.Address)
		}
	}
	if strings.Join(addrs, " ") != strings.Join(verified, " ") {
		t.Errorf("GitHub emails = %v; want %v", addrs, verified)
	}
}

// GitHub vouching for another account than the connected one is
// github_account_mismatch; for another user's, github_account_taken.
// Neither links anything.
func TestGitHubLinkRefusesMismatchAndTaken(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	wantLocation(t, e.link(t, users.GitHubProfile{ID: 999, Login: "stranger"}, e.sid), "/settings?sign_in_err=github_account_mismatch#sign-in")
	if e.githubSignIn(t, 999) != "" || e.githubSignIn(t, 4242) != "" {
		t.Error("a mismatched link linked a sign-in")
	}

	mallory, err := e.srv.users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 77, Login: "mallory"}, "mallory", ""))
	if err != nil {
		t.Fatal(err)
	}
	nia, err := e.srv.users.Create(context.Background(), users.NewUser{Handle: "nia", Identity: users.Identity{Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-nia"}})
	if err != nil {
		t.Fatal(err)
	}
	e.octo, e.sid = nia, "nia-session"
	e.recent()
	wantLocation(t, e.link(t, users.GitHubProfile{ID: 77, Login: "mallory"}, e.sid), "/settings?sign_in_err=github_account_taken#sign-in")
	if e.githubSignIn(t, 77) != mallory.ULID {
		t.Error("a taken link moved mallory's sign-in")
	}
	if got, _ := e.srv.users.ByULID(context.Background(), nia.ULID); got.GitHubID != 0 {
		t.Errorf("nia's GitHub account = %d; want none", got.GitHubID)
	}
	if got := e.actions(t); len(got) != 0 {
		t.Errorf("audit = %v; want none", got)
	}
}

// A link needs a recent sign-in: a stale session goes to re-authenticate,
// back to the section, before anything leaves for GitHub.
func TestGitHubLinkNeedsRecentAuth(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	e.srv.sessions.Put(context.Background(), e.sid, sessions.Session{
		UserULID: e.octo.ULID, CSRFToken: e.csrf, ExpiresAt: time.Now().Add(sessions.TTL), AuthedAt: time.Now().Add(-time.Hour),
	})
	w := e.postLink(e.csrf, nil)
	wantLocation(t, w, reauthPageURL("/settings#sign-in", ""))
	if _, ok := cookieValue(w.Result(), oauthStateCookieName); ok {
		t.Error("a stale link started a GitHub round trip")
	}
}

// The start checks the session's token from the form, refuses another
// site, and sends a signed-out browser to sign in.
func TestGitHubLinkStartRefusals(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	wantLocation(t, e.postLink("wrong", nil), "/settings?sign_in_err=csrf_invalid#sign-in")
	if w := e.postLink(e.csrf, map[string]string{"Sec-Fetch-Site": "cross-site"}); w.Code != http.StatusForbidden {
		t.Errorf("cross-site link = %d; want 403", w.Code)
	}
	e.sid = "no-such-session"
	wantLocation(t, e.postLink(e.csrf, nil), "/login?next="+url.QueryEscape("/settings#sign-in"))
}

// The browser signed in as someone else while GitHub was out: the link was
// for octo, so nothing links, whoever GitHub vouched for.
func TestGitHubLinkAfterTheSessionChangedIsRefused(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	e.srv.sessions.Put(context.Background(), "joel-session", sessions.Session{UserULID: e.srv.testUserULID, CSRFToken: "c", ExpiresAt: time.Now().Add(sessions.TTL), AuthedAt: time.Now()})
	wantLocation(t, e.link(t, users.GitHubProfile{ID: 4242, Login: "Octo"}, "joel-session"), "/settings?sign_in_err=reauth_wrong_account#sign-in")
	if e.githubSignIn(t, 4242) != "" {
		t.Error("a link finished in another account's browser")
	}
}

func TestGitHubLinkCancelledReturnsToTheSection(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	w := e.postLink(e.csrf, nil)
	state, _ := cookieValue(w.Result(), oauthStateCookieName)
	req := oauthCallbackRequest("error=access_denied&state=" + url.QueryEscape(state))
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: e.sid})
	cb := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(cb, req)
	wantLocation(t, cb, "/settings?sign_in_err=cancelled#sign-in")
}

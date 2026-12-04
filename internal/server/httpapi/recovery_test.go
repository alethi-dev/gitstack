package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/loginlinks"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc/oidctest"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// recoveryEnv is the passkey server with recovery links over its users'
// database.
type recoveryEnv struct {
	*passkeyEnv
	links *loginlinks.Store
}

func newRecoveryEnv(t *testing.T) *recoveryEnv {
	t.Helper()
	e := newPasskeyEnv(t, config.AuthConfig{})
	links := loginlinks.NewStore(e.db)
	e.srv.WithLoginLinks(links)
	return &recoveryEnv{passkeyEnv: e, links: links}
}

// mint is a link to u's account.
func (e *recoveryEnv) mint(t *testing.T, u *users.User, admin bool) string {
	t.Helper()
	tok, _, err := e.links.Mint(context.Background(), u.ULID, admin)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// useLink is the link page's Continue: POST /auth/link with the token,
// from a browser holding cookies.
func (e *recoveryEnv) useLink(t *testing.T, token string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/link", strings.NewReader(url.Values{"token": {token}}.Encode()))
	req.RemoteAddr = nextClientAddr()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

// get is a GET from the session sid, with extra headers.
func (e *recoveryEnv) get(t *testing.T, path, sid string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = nextClientAddr()
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

// csrf is the session's CSRF header, for its htmx and JSON posts.
func (e *recoveryEnv) csrf(sid string) map[string]string {
	sess, _ := e.srv.sessions.Get(context.Background(), sid)
	return map[string]string{"X-CSRF-Token": sess.CSRFToken}
}

// recoverySession uses a fresh link to u's account and returns the
// recovery session's id.
func (e *recoveryEnv) recoverySession(t *testing.T, u *users.User, admin bool) string {
	t.Helper()
	w := e.useLink(t, e.mint(t, u, admin))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != recoverPath {
		t.Fatalf("use link: %d to %q; want 303 to %s", w.Code, w.Header().Get("Location"), recoverPath)
	}
	sid := sessionCookie(w)
	if sid == "" {
		t.Fatal("use link set no session")
	}
	return sid
}

// A link signs in once, to a recovery session; the second use, and an
// expired link, sign in no one and say so alike.
func TestRecoveryLinkOnceTwiceExpired(t *testing.T) {
	t.Parallel()
	e := newRecoveryEnv(t)
	tok := e.mint(t, e.ana, false)

	first := e.useLink(t, tok)
	if first.Code != http.StatusSeeOther || first.Header().Get("Location") != recoverPath {
		t.Fatalf("first use: %d to %q", first.Code, first.Header().Get("Location"))
	}
	if first.Header().Get("Cache-Control") != "no-store" || first.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("first use headers = %v", first.Header())
	}
	sid := sessionCookie(first)
	sess, ok := e.srv.sessions.Get(context.Background(), sid)
	if !ok || sess.UserULID != e.ana.ULID || sess.Restricted != sessions.RestrictedRecovery {
		t.Fatalf("session = %+v, %v; want ana's recovery session", sess, ok)
	}
	if left := time.Until(sess.ExpiresAt); left > sessions.RecoveryTTL || left < sessions.RecoveryTTL-time.Minute {
		t.Errorf("recovery session lasts %v, want %v", left, sessions.RecoveryTTL)
	}
	if !slices.Contains(e.actions(t), "auth.login_link_used") {
		t.Errorf("audit = %v, want auth.login_link_used", e.actions(t))
	}

	second := e.useLink(t, tok)
	if second.Code != http.StatusSeeOther || second.Header().Get("Location") != "/login/link?err=link_invalid" || sessionCookie(second) != "" {
		t.Fatalf("second use: %d to %q, cookie %q; want link_invalid and no session",
			second.Code, second.Header().Get("Location"), sessionCookie(second))
	}

	expired := e.mint(t, e.ben, false)
	e.links.SetClock(func() time.Time { return time.Now().Add(loginlinks.TTL + time.Second) })
	defer e.links.SetClock(time.Now)
	if w := e.useLink(t, expired); w.Header().Get("Location") != "/login/link?err=link_invalid" || sessionCookie(w) != "" {
		t.Fatalf("expired use: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if w := e.useLink(t, "made-up"); w.Header().Get("Location") != "/login/link?err=link_invalid" {
		t.Fatalf("unknown token: %d to %q", w.Code, w.Header().Get("Location"))
	}
}

// A link to an account disabled since it was minted signs in no one.
func TestRecoveryLinkDisabledAccount(t *testing.T) {
	t.Parallel()
	e := newRecoveryEnv(t)
	tok := e.mint(t, e.ben, false)
	yes := true
	if _, err := e.users.SetAccess(context.Background(), e.ben.ULID, users.AccessChange{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	w := e.useLink(t, tok)
	if w.Header().Get("Location") != "/login/link?err=account_disabled" || sessionCookie(w) != "" {
		t.Fatalf("disabled: %d to %q", w.Code, w.Header().Get("Location"))
	}
}

// A recovery session reaches the recovery page, its form, the link page
// and adding a passkey. Pages go to the recovery page, the API and the gs
// login confirm are refused.
func TestRecoverySessionIsRestricted(t *testing.T) {
	t.Parallel()
	e := newRecoveryEnv(t)
	sid := e.recoverySession(t, e.ana, false)

	for _, path := range []string{"/dashboard", "/settings", "/ana", "/login/reauth?next=%2Fsettings", "/login/cli?h=abc"} {
		w := e.get(t, path, sid, nil)
		if w.Code != http.StatusFound || w.Header().Get("Location") != recoverPath {
			t.Errorf("GET %s: %d to %q; want 302 to %s", path, w.Code, w.Header().Get("Location"), recoverPath)
		}
	}
	if w := e.get(t, "/settings?sign_in_err=cancelled", sid, nil); w.Header().Get("Location") != recoverPath+"?err=cancelled" {
		t.Errorf("settings refusal: to %q; want the code carried", w.Header().Get("Location"))
	}
	if w := e.get(t, "/dashboard", sid, map[string]string{"HX-Request": "true"}); w.Code != http.StatusNoContent || w.Header().Get("HX-Redirect") != recoverPath {
		t.Errorf("htmx: %d, HX-Redirect %q", w.Code, w.Header().Get("HX-Redirect"))
	}
	w := e.get(t, "/api/v1/me", sid, nil)
	if w.Code != http.StatusForbidden || pkErrCode(t, w) != codeRecoveryIncomplete {
		t.Errorf("API: %d %s; want 403 %s", w.Code, w.Body.String(), codeRecoveryIncomplete)
	}
	// The gs login confirm's Approve is a POST from the page.
	approve := e.do(t, call{path: "/login/cli/approve", body: map[string]string{}, sid: sid, header: map[string]string{"HX-Request": "true"}})
	if approve.Code != http.StatusNoContent || approve.Header().Get("HX-Redirect") != recoverPath {
		t.Errorf("gs login approve: %d, HX-Redirect %q", approve.Code, approve.Header().Get("HX-Redirect"))
	}
	// Re-authentication has no method to use.
	reauth := e.do(t, call{path: "/auth/reauth", body: map[string]string{}, sid: sid})
	if reauth.Code != http.StatusSeeOther || reauth.Header().Get("Location") != recoverPath {
		t.Errorf("reauth: %d to %q", reauth.Code, reauth.Header().Get("Location"))
	}
	// The recovery page's own paths pass the gate (no route here: 404).
	for _, path := range []string{recoverPath, loginLinkPagePath} {
		if w := e.get(t, path, sid, nil); w.Code == http.StatusFound || w.Code == http.StatusForbidden {
			t.Errorf("GET %s: %d to %q; want it let through", path, w.Code, w.Header().Get("Location"))
		}
	}
	// An ordinary session is not held back.
	if w := e.get(t, "/api/v1/me", "ben-sid", nil); w.Code != http.StatusOK {
		t.Errorf("ordinary session: %d %s", w.Code, w.Body.String())
	}
}

// addDevice gives u a gs login device.
func (e *recoveryEnv) addDevice(t *testing.T, u *users.User, name string) {
	t.Helper()
	if err := e.srv.devices.Create(context.Background(), devices.Device{
		ULID: "01HZ" + strings.Repeat("D", 21) + strings.ToUpper(u.Handle[:1]), UserULID: u.ULID, Name: name,
		TokenHash: auth.HashToken(name + "-token"), CreatedAt: "2026-11-09T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
}

// Adding a passkey completes the recovery: the session rotates to an
// ordinary one, the account's other sessions end, its devices go, and
// --admin applies then and not before.
func TestRecoveryCompletesOnAddingAMethod(t *testing.T) {
	t.Parallel()
	e := newRecoveryEnv(t)
	e.addDevice(t, e.ana, "laptop")
	sid := e.recoverySession(t, e.ana, true)
	if sess, _ := e.srv.sessions.Get(context.Background(), sid); sess.Restricted != sessions.RestrictedRecoveryAdmin {
		t.Fatalf("restricted = %q, want %q", sess.Restricted, sessions.RestrictedRecoveryAdmin)
	}
	// The browser's own session at the link's use was replaced; the
	// account's session in another browser lives until completion.
	e.signIn(e.ana.ULID, "ana-other", time.Now())
	if u, _ := e.users.ByULID(context.Background(), e.ana.ULID); u.IsAdmin {
		t.Fatal("--admin applied at the link's use")
	}

	begin := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: sid, header: e.csrf(sid)})
	if begin.Code != http.StatusOK {
		t.Fatalf("register begin: %d %s", begin.Code, begin.Body.String())
	}
	a := newAuthenticator()
	_, resp := a.create(t, begin)
	fin := e.do(t, call{path: "/auth/passkey/register/finish", sid: sid, key: ceremonyKey(t, begin),
		body: map[string]any{"name": "Laptop", "credential": resp}, header: e.csrf(sid)})
	if fin.Code != http.StatusOK {
		t.Fatalf("register finish: %d %s", fin.Code, fin.Body.String())
	}

	next := sessionCookie(fin)
	if next == "" || next == sid {
		t.Fatalf("finish set session %q; want a new one", next)
	}
	sess, ok := e.srv.sessions.Get(context.Background(), next)
	if !ok || sess.Restricted != "" || sess.UserULID != e.ana.ULID {
		t.Fatalf("new session = %+v, %v; want ana's, unrestricted", sess, ok)
	}
	for _, old := range []string{sid, "ana-other"} {
		if _, ok := e.srv.sessions.Get(context.Background(), old); ok {
			t.Errorf("session %s survived the recovery", old)
		}
	}
	if _, ok := e.srv.sessions.Get(context.Background(), "ben-sid"); !ok {
		t.Error("another user's session was signed out")
	}
	if left := e.srv.devices.ByUser(context.Background(), e.ana.ULID); len(left) != 0 {
		t.Errorf("devices = %v, want none", left)
	}
	if u, _ := e.users.ByULID(context.Background(), e.ana.ULID); !u.IsAdmin {
		t.Error("--admin did not apply on completion")
	}
	if w := e.get(t, "/api/v1/me", next, nil); w.Code != http.StatusOK {
		t.Errorf("completed session's API: %d %s", w.Code, w.Body.String())
	}
	if acts := e.actions(t); !slices.Contains(acts, "auth.method_add") || !slices.Contains(acts, "auth.recovery_complete") {
		t.Errorf("audit = %v, want auth.method_add and auth.recovery_complete", acts)
	}
}

// Without --admin a recovery makes no one an admin, and an unticked "Sign
// out every device" keeps the devices.
func TestRecoveryKeepsDevicesWhenAsked(t *testing.T) {
	t.Parallel()
	e := newRecoveryEnv(t)
	e.addDevice(t, e.ben, "desktop")
	sid := e.recoverySession(t, e.ben, false)
	keep := &http.Cookie{Name: sessions.RecoveryDevicesCookie, Value: sessions.RecoveryKeepDevices}

	begin := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: sid, header: e.csrf(sid)})
	_, resp := newAuthenticator().create(t, begin)
	fin := e.do(t, call{path: "/auth/passkey/register/finish", sid: sid, key: ceremonyKey(t, begin),
		body: map[string]any{"name": "Desktop", "credential": resp}, cookies: []*http.Cookie{keep}, header: e.csrf(sid)})
	if fin.Code != http.StatusOK {
		t.Fatalf("register finish: %d %s", fin.Code, fin.Body.String())
	}
	if left := e.srv.devices.ByUser(context.Background(), e.ben.ULID); len(left) != 1 {
		t.Errorf("devices = %v, want the one kept", left)
	}
	if u, _ := e.users.ByULID(context.Background(), e.ben.ULID); u.IsAdmin {
		t.Error("a link without --admin made an admin")
	}
}

// Linking GitHub from a recovery session completes the recovery as adding
// a passkey does, with no recent sign-in asked of it: its user has no
// method to re-authenticate with.
func TestRecoveryCompletesOnLinkingGitHub(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	e.srv.sessions.Put(context.Background(), e.sid, sessions.Session{
		UserULID: e.octo.ULID, CSRFToken: e.csrf, ExpiresAt: time.Now().Add(sessions.RecoveryTTL),
		AuthedAt: time.Now().Add(-time.Hour), Restricted: sessions.RestrictedRecovery,
	})
	cb := e.link(t, users.GitHubProfile{ID: 4242, Login: "Octo", AvatarURL: "https://a/4242"}, e.sid)
	wantLocation(t, cb, "/settings#sign-in")
	if e.githubSignIn(t, 4242) != e.octo.ULID {
		t.Fatal("octo does not sign in with GitHub after the link")
	}
	next := sessionCookie(cb)
	sess, ok := e.srv.sessions.Get(context.Background(), next)
	if next == "" || next == e.sid || !ok || sess.Recovery() {
		t.Fatalf("session after the link = %q (%+v, %v); want a new, ordinary one", next, sess, ok)
	}
	if _, ok := e.srv.sessions.Get(context.Background(), e.sid); ok {
		t.Error("the recovery session survived its completion")
	}
	if got := e.actions(t); !slices.Contains(got, "auth.recovery_complete") {
		t.Errorf("audit = %v; want auth.recovery_complete", got)
	}
}

// Adding the OIDC provider's account from a recovery session completes
// the recovery too.
func TestRecoveryCompletesOnLinkingOIDC(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	b := e.browser()
	sid := "ben-recovery-" + randomSuffix(t)
	e.srv.sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: e.ben.ULID, CSRFToken: sid + "-csrf", ExpiresAt: time.Now().Add(sessions.RecoveryTTL),
		AuthedAt: time.Now().Add(-time.Hour), Restricted: sessions.RestrictedRecovery,
	})
	b.cookies[sessions.CookieName] = &http.Cookie{Name: sessions.CookieName, Value: sid}
	w := b.answer(b.toProvider(b.post("/auth/oidc/link", url.Values{"csrf": {sid + "-csrf"}})), &oidctest.Account{Subject: "ben-sub"})
	wantRedirect(t, w, "/settings#sign-in")
	if _, ok := e.identity(e.ben, "ben-sub"); !ok {
		t.Fatal("the identity was not added")
	}
	sess, now, ok := b.session()
	if !ok || now == sid || sess.Recovery() {
		t.Fatalf("session after the link = %q (%+v, %v); want a new, ordinary one", now, sess, ok)
	}
	if got := e.actions(); !slices.Contains(got, "auth.recovery_complete") {
		t.Errorf("audit = %v; want auth.recovery_complete", got)
	}
}

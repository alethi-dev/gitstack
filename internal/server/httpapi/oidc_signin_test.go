package httpapi

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc/oidctest"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// OIDC sign-in end to end against oidctest's fake provider: the server's
// handlers, its stores and a browser that keeps cookies, with the provider
// answering each authorization request as a test says.

const oidcPublicURL = "https://gs.dev"

type oidcEnv struct {
	t       *testing.T
	srv     *Server
	iss     *oidctest.Issuer
	users   users.Store
	invites *invites.Service
	audits  *sql.DB
	// ana signs in with the provider as subject "ana-sub"; ben has only a
	// passkey.
	ana, ben *users.User
}

type oidcOpts struct {
	auth        config.AuthConfig
	trustEmails bool
}

func newOIDCEnv(t *testing.T, o oidcOpts) *oidcEnv {
	t.Helper()
	if o.auth.SignupMode == "" {
		o.auth.SignupMode = "open"
	}
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	srv, err := New(&config.Config{Auth: o.auth}, "", us, registry.NewPostgresStore(sqlDB), sess, devices.NewPostgresStore(sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	iss, err := oidctest.New(oidctest.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(iss.Close)
	if err := srv.WithOIDC(context.Background(), oidc.Config{
		Issuer: iss.URL(), ClientID: iss.ClientID(), ClientSecret: iss.ClientSecret(),
		Name: "Acme SSO", PublicURL: oidcPublicURL,
	}, o.trustEmails, oidc.Options{HTTPClient: iss.Client()}); err != nil {
		t.Fatal(err)
	}
	svc := invites.NewService(sqlDB)
	srv.WithInvites(svc)
	audits := dbtest.Open(t)
	srv.WithAdminDB(audits)
	e := &oidcEnv{t: t, srv: srv, iss: iss, users: us, invites: svc, audits: audits}
	ctx := context.Background()
	if e.ana, err = us.Create(ctx, users.NewUser{Handle: "ana", Identity: users.Identity{Method: users.MethodOIDC, Provider: iss.URL(), Subject: "ana-sub"}}); err != nil {
		t.Fatal(err)
	}
	if e.ben, err = us.Create(ctx, users.NewUser{Handle: "ben", Identity: users.Identity{Method: users.MethodPasskey, Provider: "gs.dev", Subject: "ben-cred"}}); err != nil {
		t.Fatal(err)
	}
	return e
}

// browser is a cookie jar for one person's browser.
type browser struct {
	e       *oidcEnv
	cookies map[string]*http.Cookie
}

func (e *oidcEnv) browser() *browser { return &browser{e: e, cookies: map[string]*http.Cookie{}} }

// signedIn is a browser with a session for u, signed in at authedAt.
func (e *oidcEnv) signedIn(u *users.User, authedAt time.Time) *browser {
	b := e.browser()
	sid := u.Handle + "-sid-" + randomSuffix(e.t)
	e.srv.sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: u.ULID, CSRFToken: sid + "-csrf", ExpiresAt: time.Now().Add(sessions.TTL), AuthedAt: authedAt,
	})
	b.cookies[sessions.CookieName] = &http.Cookie{Name: sessions.CookieName, Value: sid}
	return b
}

func randomSuffix(t *testing.T) string {
	t.Helper()
	s, err := randomState()
	if err != nil {
		t.Fatal(err)
	}
	return s[:8]
}

// session is the browser's session, ok false without one.
func (b *browser) session() (sessions.Session, string, bool) {
	c, ok := b.cookies[sessions.CookieName]
	if !ok {
		return sessions.Session{}, "", false
	}
	s, ok := b.e.srv.sessions.Get(context.Background(), c.Value)
	return s, c.Value, ok
}

// do sends req with the browser's cookies and keeps the ones it sets.
func (b *browser) do(req *http.Request) *httptest.ResponseRecorder {
	b.e.t.Helper()
	req.RemoteAddr = nextClientAddr()
	for _, c := range b.cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	b.e.srv.Handler().ServeHTTP(w, req)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 || c.Value == "" {
			delete(b.cookies, c.Name)
			continue
		}
		b.cookies[c.Name] = c
	}
	return w
}

func (b *browser) get(target string) *httptest.ResponseRecorder {
	return b.do(httptest.NewRequest(http.MethodGet, target, nil))
}

func (b *browser) post(target string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.do(req)
}

// toProvider asserts w sends the browser to the provider and returns the
// authorization URL.
func (b *browser) toProvider(w *httptest.ResponseRecorder) string {
	b.e.t.Helper()
	loc := w.Header().Get("Location")
	if (w.Code != http.StatusFound && w.Code != http.StatusSeeOther) || !strings.HasPrefix(loc, b.e.iss.URL()+"/authorize?") {
		b.e.t.Fatalf("status %d, Location %q; want the provider's authorization page; body=%s", w.Code, loc, w.Body.String())
	}
	if _, ok := b.cookies[oidcStateCookieName]; !ok {
		b.e.t.Fatal("no state cookie for the round trip")
	}
	return loc
}

// answer has the provider answer authURL as a (or deny it when a is nil)
// and follows its redirect to the callback.
func (b *browser) answer(authURL string, a *oidctest.Account) *httptest.ResponseRecorder {
	b.e.t.Helper()
	var cb string
	var err error
	if a == nil {
		cb, err = b.e.iss.Deny(authURL)
	} else {
		cb, err = b.e.iss.Approve(authURL, *a)
	}
	if err != nil {
		b.e.t.Fatal(err)
	}
	return b.callback(cb)
}

// callback follows the provider's redirect to callback URL cb.
func (b *browser) callback(cb string) *httptest.ResponseRecorder {
	b.e.t.Helper()
	if !strings.HasPrefix(cb, oidcPublicURL+oidc.CallbackPath+"?") {
		b.e.t.Fatalf("callback %q is not the server's", cb)
	}
	return b.get(strings.TrimPrefix(cb, oidcPublicURL))
}

// signIn runs a sign-in from /auth/oidc/start?query as a.
func (b *browser) signIn(query string, a oidctest.Account) *httptest.ResponseRecorder {
	b.e.t.Helper()
	return b.answer(b.toProvider(b.get("/auth/oidc/start?"+query)), &a)
}

func wantRedirect(t *testing.T, w *httptest.ResponseRecorder, want string) {
	t.Helper()
	if got := w.Header().Get("Location"); (w.Code != http.StatusFound && w.Code != http.StatusSeeOther) || got != want {
		t.Fatalf("status %d, Location %q; want a redirect to %q; body=%s", w.Code, got, want, w.Body.String())
	}
}

func (e *oidcEnv) actions() []string {
	e.t.Helper()
	rows, err := adminstate.ListAudit(context.Background(), db.New(e.audits), adminstate.AuditFilter{})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for i := len(rows) - 1; i >= 0; i-- {
		out = append(out, rows[i].Action)
	}
	return out
}

func (e *oidcEnv) identity(u *users.User, subject string) (users.Identity, bool) {
	e.t.Helper()
	ids, err := e.users.Identities(context.Background(), u.ULID)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, id := range ids {
		if id.Is(users.MethodOIDC, e.iss.URL(), subject) {
			return id, true
		}
	}
	return users.Identity{}, false
}

// An identity at the issuer signs its account in: a fresh session, sent on
// to next through /login/continue, and the identity's last use recorded.
func TestOIDCSignIn(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	b := e.browser()
	authURL := b.toProvider(b.get("/auth/oidc/start?next=%2Fana%2Frepo"))
	q, _ := url.Parse(authURL)
	for k, want := range map[string]string{
		"redirect_uri": oidcPublicURL + "/auth/oidc/callback", "code_challenge_method": "S256", "scope": "openid email profile",
	} {
		if got := q.Query().Get(k); got != want {
			t.Errorf("authorization %s = %q; want %q", k, got, want)
		}
	}
	if q.Query().Has("prompt") {
		t.Error("a sign-in asks the provider to prompt")
	}
	w := b.answer(authURL, &oidctest.Account{Subject: "ana-sub", PreferredUsername: "ana"})
	wantRedirect(t, w, "/login/continue?next=%2Fana%2Frepo")
	sess, _, ok := b.session()
	if !ok || sess.UserULID != e.ana.ULID || !sess.AuthedWithin(time.Now(), time.Minute) {
		t.Fatalf("session = %+v, %v; want ana, just signed in", sess, ok)
	}
	if _, ok := b.cookies[oidcStateCookieName]; ok {
		t.Error("the state cookie outlived its callback")
	}
	if id, _ := e.identity(e.ana, "ana-sub"); id.LastUsedAt == "" {
		t.Error("the sign-in did not record the identity's use")
	}
}

// The sign-in's next goes through nextpath.Safe, whatever the start
// request carried: no open redirect after the provider.
func TestOIDCSignInNextIsChecked(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	w := e.browser().signIn("next="+url.QueryEscape(`/\evil.com`), oidctest.Account{Subject: "ana-sub"})
	wantRedirect(t, w, "/login/continue?next=%2Fana")
}

// Each refusal of a sign-in lands on the login page with its code.
func TestOIDCSignInRefusals(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})

	t.Run("cancelled at the provider", func(t *testing.T) {
		b := e.browser()
		w := b.answer(b.toProvider(b.get("/auth/oidc/start?next=%2Fx")), nil)
		wantRedirect(t, w, "/login?err=cancelled&next=%2Fx")
	})
	t.Run("a callback this browser did not begin", func(t *testing.T) {
		mine, theirs := e.browser(), e.browser()
		cb, err := e.iss.Approve(mine.toProvider(mine.get("/auth/oidc/start")), oidctest.Account{Subject: "ana-sub"})
		if err != nil {
			t.Fatal(err)
		}
		// Another browser follows the callback URL: it signs no one in,
		// and the state stays good for the browser that began it.
		wantRedirect(t, theirs.callback(cb), "/login?err=oidc_state_invalid")
		if _, _, ok := theirs.session(); ok {
			t.Fatal("a forwarded callback signed a browser in")
		}
		wantRedirect(t, mine.callback(cb), "/login/continue?next=%2Fana")
	})
	t.Run("a state used twice", func(t *testing.T) {
		b := e.browser()
		authURL := b.toProvider(b.get("/auth/oidc/start"))
		state := b.cookies[oidcStateCookieName]
		cb, err := e.iss.Approve(authURL, oidctest.Account{Subject: "ana-sub"})
		if err != nil {
			t.Fatal(err)
		}
		b.callback(cb)
		b.cookies[oidcStateCookieName] = state
		wantRedirect(t, b.callback(cb), "/login?err=oidc_state_invalid")
	})
	t.Run("a refused code", func(t *testing.T) {
		b := e.browser()
		cb, err := e.iss.Approve(b.toProvider(b.get("/auth/oidc/start")), oidctest.Account{Subject: "ana-sub"})
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(cb)
		q := u.Query()
		q.Set("code", "forged")
		u.RawQuery = q.Encode()
		wantRedirect(t, b.callback(u.String()), "/login?err=oidc_token_invalid")
	})
	t.Run("a disabled account", func(t *testing.T) {
		yes, no := true, false
		if _, err := e.users.SetAccess(context.Background(), e.ana.ULID, users.AccessChange{Disabled: &yes}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_, _ = e.users.SetAccess(context.Background(), e.ana.ULID, users.AccessChange{Disabled: &no})
		}()
		wantRedirect(t, e.browser().signIn("", oidctest.Account{Subject: "ana-sub"}), "/login?err=account_disabled")
	})
}

// forgetProvider has the server discover its provider again on the next
// round trip, once the boot's discovery is done.
func (e *oidcEnv) forgetProvider() {
	e.t.Helper()
	c := e.srv.oidc
	if _, err := c.provider(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	c.mu.Lock()
	c.prov.Store(nil)
	c.tried, c.lastErr = time.Time{}, nil
	c.mu.Unlock()
}

// A provider that cannot be reached answers oidc_unavailable at the start.
func TestOIDCProviderUnavailable(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	// A server whose first discovery has not happened yet, against a
	// provider that has gone away.
	e.forgetProvider()
	e.iss.Close()
	wantRedirect(t, e.browser().get("/auth/oidc/start?next=%2Fx"), "/login?err=oidc_unavailable&next=%2Fx")
}

// A new person the gate admits picks a handle, prefilled from the
// provider's username, and the account is made with the identity only
// when they confirm it.
func TestOIDCSignup(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	b := e.browser()
	w := b.signIn("next=%2Fsettings", oidctest.Account{Subject: "cleo-sub", PreferredUsername: "Cleo.Ray", Name: "Cleo Ray", Email: "cleo@acme.example", EmailVerified: true})
	wantRedirect(t, w, "/signup/confirm")
	if _, found, _ := e.users.ByIdentity(context.Background(), users.MethodOIDC, e.iss.URL(), "cleo-sub"); found {
		t.Fatal("an account exists before the handle is confirmed")
	}
	page := b.get("/signup/confirm")
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, `value="cleo-ray"`) || !strings.Contains(body, "data-signup-oidc-account") || !strings.Contains(body, "Acme SSO") {
		t.Fatalf("picker = %d; want cleo-ray prefilled under Acme SSO:\n%s", page.Code, body)
	}
	w = b.post("/signup/confirm", url.Values{"handle": {"cleo"}})
	wantRedirect(t, w, "/login/continue?next=%2Fsettings")
	u, ok := e.users.ByHandle(context.Background(), "cleo")
	if !ok || u.DisplayName != "Cleo Ray" || u.Email != "" {
		t.Fatalf("cleo = %+v; want the account, display name from the provider and no account email", u)
	}
	if sess, _, ok := b.session(); !ok || sess.UserULID != u.ULID {
		t.Fatal("the signup did not sign cleo in")
	}
	id, ok := e.identity(u, "cleo-sub")
	if !ok || id.Name != "Cleo.Ray" {
		t.Errorf("identity = %+v, %v; want cleo-sub named by the username", id, ok)
	}
	// Not trusted for emails: none stored.
	if emails, _ := e.users.Emails(context.Background(), u.ULID); len(emails) != 0 {
		t.Errorf("emails = %v; want none from an untrusted provider", emails)
	}
}

// A provider with no username (Google) prefills the handle from the
// email's local part; a taken guess leaves the field empty with no notice.
func TestOIDCSignupHandleFromEmail(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	b := e.browser()
	wantRedirect(t, b.signIn("", oidctest.Account{Subject: "gia-sub", Name: "Gia Lo", Email: "gia.lo+gs@mail.example", EmailVerified: true}), "/signup/confirm")
	if body := b.get("/signup/confirm").Body.String(); !strings.Contains(body, `value="gia-lo"`) {
		t.Errorf("picker is not prefilled from the email:\n%s", body)
	}

	if _, err := e.users.Create(context.Background(), users.NewUser{Handle: "hal", Identity: users.Identity{Method: users.MethodPasskey, Provider: "gs.dev", Subject: "hal-cred"}}); err != nil {
		t.Fatal(err)
	}
	b = e.browser()
	wantRedirect(t, b.signIn("", oidctest.Account{Subject: "hal2-sub", Email: "hal@mail.example", EmailVerified: true}), "/signup/confirm")
	body := b.get("/signup/confirm").Body.String()
	if strings.Contains(body, `value="hal"`) || strings.Contains(body, "is taken") {
		t.Errorf("a taken email guess shows up:\n%s", body)
	}
}

// The handle typed on /signup rides through the provider to the picker.
func TestOIDCSignupKeepsTheTypedHandle(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	b := e.browser()
	wantRedirect(t, b.signIn("handle=dee", oidctest.Account{Subject: "dee-sub", PreferredUsername: "other"}), "/signup/confirm")
	if body := b.get("/signup/confirm").Body.String(); !strings.Contains(body, `value="dee"`) {
		t.Errorf("picker does not start from the typed handle:\n%s", body)
	}
}

// The signup gate decides an OIDC signup as it does a passkey's: closed
// refuses unless an invite admits, and hosted's open mode admits one
// without an invite.
func TestOIDCSignupGate(t *testing.T) {
	t.Parallel()
	t.Run("closed", func(t *testing.T) {
		e := newOIDCEnv(t, oidcOpts{auth: config.AuthConfig{SignupMode: "closed"}})
		wantRedirect(t, e.browser().signIn("", oidctest.Account{Subject: "new-sub"}), "/login?err=signup_closed")
	})
	t.Run("hosted admits without an invite", func(t *testing.T) {
		e := newOIDCEnv(t, oidcOpts{auth: config.AuthConfig{SignupMode: "open", Hosted: true}})
		b := e.browser()
		wantRedirect(t, b.signIn("", oidctest.Account{Subject: "new-sub"}), "/signup/confirm")
		wantRedirect(t, b.post("/signup/confirm", url.Values{"handle": {"fay"}}), "/login/continue?next=%2Ffay")
		if u, ok := e.users.ByHandle(context.Background(), "fay"); !ok || u.InvitedBy != "" {
			t.Fatalf("fay = %+v; want an uninvited account", u)
		}
	})
	t.Run("closed, an invite admits", func(t *testing.T) {
		e := newOIDCEnv(t, oidcOpts{auth: config.AuthConfig{SignupMode: "closed"}})
		wantRedirect(t, e.browser().signIn("", oidctest.Account{Subject: "new-sub"}), "/login?err=signup_closed")
		// Signing in is not signing up: ana still gets in.
		wantRedirect(t, e.browser().signIn("", oidctest.Account{Subject: "ana-sub"}), "/login/continue?next=%2Fana")

		inviter, _ := e.users.ByULID(context.Background(), e.ana.ULID)
		_, token, err := e.invites.Create(context.Background(), inviter, "")
		if err != nil {
			t.Fatal(err)
		}
		b := e.browser()
		b.cookies[inviteCookieName] = &http.Cookie{Name: inviteCookieName, Value: token}
		wantRedirect(t, b.signIn("", oidctest.Account{Subject: "new-sub"}), "/signup/confirm")
		if _, ok := b.cookies[inviteCookieName]; ok {
			t.Error("the invite cookie outlived the callback")
		}
		wantRedirect(t, b.post("/signup/confirm", url.Values{"handle": {"eve"}}), "/login/continue?next=%2Feve")
		u, ok := e.users.ByHandle(context.Background(), "eve")
		if !ok || u.InvitedBy != e.ana.ULID {
			t.Fatalf("eve = %+v; want an account invited by ana", u)
		}
		if _, err := e.invites.Peek(context.Background(), token); err == nil {
			t.Error("the invite is still claimable after the signup")
		}
	})
}

// A provider trusted for emails has the verified email it vouches for
// stored for commit matching, replaced on each sign-in; an unverified one
// is not kept.
func TestOIDCEmails(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{trustEmails: true})
	ctx := context.Background()
	e.browser().signIn("", oidctest.Account{Subject: "ana-sub", Email: "Ana@Acme.example", EmailVerified: true})
	emails, err := e.users.Emails(ctx, e.ana.ULID)
	if err != nil || len(emails) != 1 || emails[0].Address != "ana@acme.example" || emails[0].Source != users.EmailSourceOIDC(e.iss.URL()) {
		t.Fatalf("emails after a verified sign-in = %+v, %v", emails, err)
	}
	e.browser().signIn("", oidctest.Account{Subject: "ana-sub", Email: "ana@new.example", EmailVerified: false})
	if emails, _ := e.users.Emails(ctx, e.ana.ULID); len(emails) != 0 {
		t.Errorf("emails after an unverified sign-in = %+v; want none", emails)
	}
	// Turning trust off (a restart without GITSTACK_OIDC_TRUST_EMAILS)
	// drops what was stored.
	e.browser().signIn("", oidctest.Account{Subject: "ana-sub", Email: "ana@acme.example", EmailVerified: true})
	e.srv.oidc.trustEmails = false
	if err := e.srv.PruneOIDCEmails(ctx); err != nil {
		t.Fatal(err)
	}
	if emails, _ := e.users.Emails(ctx, e.ana.ULID); len(emails) != 0 {
		t.Errorf("emails after trust was turned off = %+v; want none", emails)
	}
}

// Linking from Settings: a recent session posts with its CSRF token, the
// provider vouches for an account, and it joins the user's methods.
func TestOIDCLink(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	link := func(b *browser, csrf string) *httptest.ResponseRecorder {
		return b.post("/auth/oidc/link", url.Values{"csrf": {csrf}})
	}
	csrfOf := func(b *browser) string {
		s, _, _ := b.session()
		return s.CSRFToken
	}

	t.Run("adds the account", func(t *testing.T) {
		b := e.signedIn(e.ben, time.Now())
		_, sid, _ := b.session()
		w := b.answer(b.toProvider(link(b, csrfOf(b))), &oidctest.Account{Subject: "ben-sub", PreferredUsername: "ben.b"})
		wantRedirect(t, w, "/settings#sign-in")
		id, ok := e.identity(e.ben, "ben-sub")
		if !ok || id.Name != "ben.b" {
			t.Fatalf("identity = %+v, %v; want ben-sub", id, ok)
		}
		if _, now, _ := b.session(); now != sid {
			t.Error("a link changed the session")
		}
		if got := e.actions(); !slices.Equal(got, []string{"auth.method_add"}) {
			t.Errorf("audit = %v; want [auth.method_add]", got)
		}
		// Linked already: no Add, nothing new to audit.
		b.answer(b.toProvider(link(b, csrfOf(b))), &oidctest.Account{Subject: "ben-sub"})
		if got := e.actions(); len(got) != 1 {
			t.Errorf("audit after a repeat link = %v", got)
		}
	})
	t.Run("needs a recent sign-in", func(t *testing.T) {
		b := e.signedIn(e.ben, time.Now().Add(-time.Hour))
		wantRedirect(t, link(b, csrfOf(b)), "/login/reauth?next=%2Fsettings%23sign-in")
	})
	t.Run("needs the session's token", func(t *testing.T) {
		b := e.signedIn(e.ben, time.Now())
		wantRedirect(t, link(b, "wrong"), "/settings?sign_in_err=csrf_invalid#sign-in")
	})
	t.Run("refuses another account's identity", func(t *testing.T) {
		b := e.signedIn(e.ben, time.Now())
		w := b.answer(b.toProvider(link(b, csrfOf(b))), &oidctest.Account{Subject: "ana-sub"})
		wantRedirect(t, w, "/settings?sign_in_err=identity_taken#sign-in")
		if u, _, _ := e.users.ByIdentity(context.Background(), users.MethodOIDC, e.iss.URL(), "ana-sub"); u.ULID != e.ana.ULID {
			t.Error("ana's identity moved")
		}
	})
	t.Run("refuses a browser that signed in as someone else", func(t *testing.T) {
		b := e.signedIn(e.ben, time.Now())
		authURL := b.toProvider(link(b, csrfOf(b)))
		other := e.signedIn(e.ana, time.Now())
		b.cookies[sessions.CookieName] = other.cookies[sessions.CookieName]
		wantRedirect(t, b.answer(authURL, &oidctest.Account{Subject: "ben-other"}), "/settings?sign_in_err=oidc_wrong_account#sign-in")
		if _, ok := e.identity(e.ana, "ben-other"); ok {
			t.Error("the identity was linked to the account the browser switched to")
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		b := e.signedIn(e.ben, time.Now())
		wantRedirect(t, b.answer(b.toProvider(link(b, csrfOf(b))), nil), "/settings?sign_in_err=oidc_cancelled#sign-in")
	})
}

// Re-authentication with the provider asks it to sign the person in again
// and needs a recent auth_time; it must prove the session's own account.
func TestOIDCReauth(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	reauth := func(b *browser) string {
		s, _, _ := b.session()
		w := b.post("/auth/reauth", url.Values{"csrf": {s.CSRFToken}, "method": {"oidc"}, "next": {"/login/cli?h=abc"}})
		authURL := b.toProvider(w)
		q, _ := url.Parse(authURL)
		if q.Query().Get("prompt") != "login" || q.Query().Get("max_age") != "0" {
			t.Fatalf("re-authentication does not force a fresh sign-in: %s", authURL)
		}
		return authURL
	}

	t.Run("rotates the session", func(t *testing.T) {
		b := e.signedIn(e.ana, time.Now().Add(-time.Hour))
		_, old, _ := b.session()
		w := b.answer(reauth(b), &oidctest.Account{Subject: "ana-sub"})
		wantRedirect(t, w, "/login/cli?h=abc")
		sess, sid, ok := b.session()
		if !ok || sid == old || !sess.AuthedWithin(time.Now(), time.Minute) {
			t.Fatalf("session %q (%+v); want a new one, just signed in", sid, sess)
		}
		if _, ok := e.srv.sessions.Get(context.Background(), old); ok {
			t.Error("the old session survived the re-authentication")
		}
	})
	t.Run("a stale auth_time", func(t *testing.T) {
		b := e.signedIn(e.ana, time.Now().Add(-time.Hour))
		w := b.answer(reauth(b), &oidctest.Account{Subject: "ana-sub", AuthTime: time.Now().Add(-time.Hour)})
		wantRedirect(t, w, "/login/reauth?err=oidc_reauth_stale&next=%2Flogin%2Fcli%3Fh%3Dabc")
	})
	t.Run("no auth_time", func(t *testing.T) {
		b := e.signedIn(e.ana, time.Now().Add(-time.Hour))
		w := b.answer(reauth(b), &oidctest.Account{Subject: "ana-sub", NoAuthTime: true})
		wantRedirect(t, w, "/login/reauth?err=oidc_reauth_stale&next=%2Flogin%2Fcli%3Fh%3Dabc")
	})
	t.Run("another account at the provider", func(t *testing.T) {
		if err := e.users.AddIdentity(context.Background(), users.Identity{UserULID: e.ben.ULID, Method: users.MethodOIDC, Provider: e.iss.URL(), Subject: "ben-sub"}); err != nil {
			t.Fatal(err)
		}
		b := e.signedIn(e.ana, time.Now().Add(-time.Hour))
		w := b.answer(reauth(b), &oidctest.Account{Subject: "ben-sub"})
		wantRedirect(t, w, "/login/reauth?err=reauth_wrong_account&next=%2Flogin%2Fcli%3Fh%3Dabc")
		if sess, _, _ := b.session(); sess.AuthedWithin(time.Now(), time.Minute) {
			t.Error("a re-authentication as ben counted for ana")
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		b := e.signedIn(e.ana, time.Now().Add(-time.Hour))
		wantRedirect(t, b.answer(reauth(b), nil), "/login/reauth?err=cancelled&next=%2Flogin%2Fcli%3Fh%3Dabc")
	})
	t.Run("an account without the provider is not offered it", func(t *testing.T) {
		cy, err := e.users.Create(context.Background(), users.NewUser{Handle: "cy", Identity: users.Identity{Method: users.MethodPasskey, Provider: "gs.dev", Subject: "cy-cred"}})
		if err != nil {
			t.Fatal(err)
		}
		b := e.signedIn(cy, time.Now().Add(-time.Hour))
		s, _, _ := b.session()
		w := b.post("/auth/reauth", url.Values{"csrf": {s.CSRFToken}, "method": {"oidc"}, "next": {"/x"}})
		wantRedirect(t, w, "/login/reauth?err=invalid_request&next=%2Fx")
	})
}

// Methods: an identity at the configured issuer works and one at another
// issuer does not, so the last-method guard and the pages agree.
func TestOIDCMethodWorksOnlyAtTheIssuer(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	set := e.srv.SignInMethods()
	for _, tc := range []struct {
		id   users.Identity
		want bool
	}{
		{users.Identity{Method: users.MethodOIDC, Provider: e.iss.URL(), Subject: "s"}, true},
		{users.Identity{Method: users.MethodOIDC, Provider: "https://old-sso.example", Subject: "s"}, false},
	} {
		if got := set.Works(tc.id); got != tc.want {
			t.Errorf("Works(%s) = %v; want %v", tc.id.Provider, got, tc.want)
		}
	}
}

// Pages whose forms leave for the provider allow its origin in form-action.
func TestOIDCFormActionInCSP(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	w := e.browser().get("/signup")
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "form-action 'self' https://github.com "+e.iss.URL()+";") {
		t.Errorf("CSP %q does not allow the provider in form-action", csp)
	}
}

// /signup offers the provider when signing up through it would admit the
// visitor, as the form's own action without GitHub; on hosted only an
// invite does, and the invite landing offers Create account to it.
func TestOIDCSignupPages(t *testing.T) {
	t.Parallel()
	t.Run("open, no GitHub", func(t *testing.T) {
		e := newOIDCEnv(t, oidcOpts{})
		w := e.browser().get("/signup")
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, "data-signup-oidc") || !strings.Contains(body, "Continue with Acme SSO") {
			t.Fatalf("/signup = %d; want Continue with Acme SSO:\n%s", w.Code, body)
		}
		if !strings.Contains(body, `action="/auth/oidc/start"`) || strings.Contains(body, "data-passkey-signup-submit") {
			t.Error("the form does not leave for the provider")
		}
	})
	t.Run("hosted, no invite", func(t *testing.T) {
		e := newOIDCEnv(t, oidcOpts{auth: config.AuthConfig{SignupMode: "open", Hosted: true}})
		if body := e.browser().get("/signup").Body.String(); !strings.Contains(body, "data-signup-oidc") {
			t.Errorf("uninvited /signup lacks Continue with the provider:\n%s", body)
		}
		inviter, _ := e.users.ByULID(context.Background(), e.ana.ULID)
		_, token, err := e.invites.Create(context.Background(), inviter, "")
		if err != nil {
			t.Fatal(err)
		}
		if body := e.browser().get("/invite/" + token).Body.String(); !strings.Contains(body, "data-invite-create") {
			t.Errorf("invite landing lacks Create account:\n%s", body)
		}
	})
}

// A discovery that hangs (a provider that accepts and never answers) holds
// up only the round trips that need it: every page's CSP reads the
// provider without waiting, and adds no origin until one is discovered.
func TestOIDCSlowDiscoveryBlocksNothingElse(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer slow.Close()
	defer close(release)
	sqlDB := dbtest.Open(t)
	sess := sessions.NewStore(nil)
	srv, err := New(&config.Config{Auth: config.AuthConfig{SignupMode: "open"}}, "", users.NewPostgresStore(sqlDB), registry.NewPostgresStore(sqlDB), sess, devices.NewPostgresStore(sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.WithOIDC(context.Background(), oidc.Config{Issuer: slow.URL, ClientID: "c", Name: "Acme SSO", PublicURL: oidcPublicURL}, false, oidc.Options{}); err != nil {
		t.Fatal(err)
	}
	// A sign-in waits on the discovery the boot began.
	started := make(chan struct{})
	go func() {
		close(started)
		_, _ = srv.oidc.provider(context.Background())
	}()
	<-started

	done := make(chan string, 1)
	go func() {
		if srv.oidc.cached() != nil || len(srv.formActionOrigins()) != 0 {
			done <- "an undiscovered provider is in the CSP"
			return
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
		csp := w.Header().Get("Content-Security-Policy")
		w = httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/signup", nil))
		if strings.Contains(w.Header().Get("Content-Security-Policy"), slow.URL) || strings.Contains(csp, slow.URL) {
			done <- "the configured issuer is in form-action before discovery"
			return
		}
		done <- ""
	}()
	select {
	case msg := <-done:
		if msg != "" {
			t.Fatal(msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a request waited on a hanging discovery")
	}
}

// A callback refused before its state is consumed (the provider out of
// reach, a malformed query, a state that is not this browser's) lands
// where the browser's round trip began, and drops it.
func TestOIDCEarlyRefusalsLandWhereTheyBegan(t *testing.T) {
	t.Parallel()
	csrfOf := func(b *browser) string {
		s, _, _ := b.session()
		return s.CSRFToken
	}
	t.Run("a link while the provider is out of reach", func(t *testing.T) {
		e := newOIDCEnv(t, oidcOpts{})
		b := e.signedIn(e.ben, time.Now())
		authURL := b.toProvider(b.post("/auth/oidc/link", url.Values{"csrf": {csrfOf(b)}}))
		cb, err := e.iss.Approve(authURL, oidctest.Account{Subject: "ben-sub"})
		if err != nil {
			t.Fatal(err)
		}
		e.forgetProvider()
		e.iss.Close()
		wantRedirect(t, b.callback(cb), "/settings?sign_in_err=oidc_unavailable#sign-in")
		if n, _ := e.srv.oidc.pending.Len(context.Background()); n != 0 {
			t.Errorf("%d begun sign-ins left behind", n)
		}
	})
	t.Run("a re-authentication's malformed callback", func(t *testing.T) {
		e := newOIDCEnv(t, oidcOpts{})
		b := e.signedIn(e.ana, time.Now().Add(-time.Hour))
		s, _, _ := b.session()
		authURL := b.toProvider(b.post("/auth/reauth", url.Values{"csrf": {s.CSRFToken}, "method": {"oidc"}, "next": {"/x"}}))
		cb, err := e.iss.Approve(authURL, oidctest.Account{Subject: "ana-sub"})
		if err != nil {
			t.Fatal(err)
		}
		wantRedirect(t, b.callback(cb+"&state=again"), "/login/reauth?err=oidc_state_invalid&next=%2Fx")
		if n, _ := e.srv.oidc.pending.Len(context.Background()); n != 0 {
			t.Errorf("%d begun sign-ins left behind", n)
		}
	})
	t.Run("a callback this browser did not begin, mid-link", func(t *testing.T) {
		e := newOIDCEnv(t, oidcOpts{})
		b := e.signedIn(e.ben, time.Now())
		b.toProvider(b.post("/auth/oidc/link", url.Values{"csrf": {csrfOf(b)}}))
		other := e.browser()
		cb, err := e.iss.Approve(other.toProvider(other.get("/auth/oidc/start")), oidctest.Account{Subject: "ana-sub"})
		if err != nil {
			t.Fatal(err)
		}
		wantRedirect(t, b.callback(cb), "/settings?sign_in_err=oidc_state_invalid#sign-in")
		// The other browser's sign-in is not this browser's to end.
		if n, _ := e.srv.oidc.pending.Len(context.Background()); n != 1 {
			t.Errorf("%d begun sign-ins; want only the other browser's", n)
		}
		wantRedirect(t, other.callback(cb), "/login/continue?next=%2Fana")
	})
}

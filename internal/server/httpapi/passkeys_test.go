package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

const (
	pkURL    = "https://gitstack.example"
	pkRPID   = "gitstack.example"
	pkOrigin = "https://gitstack.example"
)

// passkeyEnv is a server with passkeys on gitstack.example, dev users ana
// and ben with sessions of their own, invites, and the audit log on a
// database of its own.
type passkeyEnv struct {
	srv     *Server
	db      *sql.DB
	users   users.Store
	invites *invites.Service
	audits  *sql.DB
	ana     *users.User
	ben     *users.User
}

// newPasskeyEnv builds the server; auth is the config's signup posture
// (passkey signup, hosted, mode).
func newPasskeyEnv(t *testing.T, auth config.AuthConfig) *passkeyEnv {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	srv, err := New(&config.Config{Auth: auth}, "", us, registry.NewPostgresStore(sqlDB), sess, devices.NewPostgresStore(sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	rp, err := passkeys.New(pkURL, "GitStack", nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithPasskeys(rp, auth.PasskeySignup)
	svc := invites.NewService(sqlDB)
	srv.WithInvites(svc)
	audits := dbtest.Open(t)
	srv.WithAdminDB(audits)
	// Recovery codes reference users, so they live beside them.
	srv.WithRecoveryCodes(recoverycodes.NewStore(sqlDB))
	e := &passkeyEnv{srv: srv, db: sqlDB, users: us, invites: svc, audits: audits}
	for _, h := range []string{"ana", "ben"} {
		uid := "01HZ" + strings.Repeat(strings.ToUpper(h[:1]), 22)
		if err := us.Add(context.Background(), users.User{ULID: uid, Handle: h, CreatedAt: "2026-11-08T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		u, _ := us.ByULID(context.Background(), uid)
		e.signIn(u.ULID, h+"-sid", time.Now())
		if h == "ana" {
			e.ana = u
		} else {
			e.ben = u
		}
	}
	return e
}

// signIn puts a session for the user, signed in at authedAt.
func (e *passkeyEnv) signIn(uid, sid string, authedAt time.Time) {
	e.srv.sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: uid, CSRFToken: sid + "-csrf", ExpiresAt: time.Now().Add(sessions.TTL), AuthedAt: authedAt,
	})
}

// call is one ceremony POST: path, the JSON body, the browser's cookies
// (sid "" for none) and the ceremony key from the last begin.
type call struct {
	path   string
	body   any
	sid    string
	key    string
	header map[string]string
	// cookies ride beside the session's and the ceremony's.
	cookies []*http.Cookie
}

// clientAddrs spreads the tests' requests over client addresses, so the
// auth tier's per-client limits never refuse a test's own calls.
var clientAddrs atomic.Uint32

func nextClientAddr() string {
	n := clientAddrs.Add(1)
	return fmt.Sprintf("198.51.%d.%d:4242", (n/250)%250, n%250+1)
}

func (e *passkeyEnv) do(t *testing.T, c call) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(c.body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, c.path, bytes.NewReader(b))
	req.RemoteAddr = nextClientAddr()
	req.Header.Set("Content-Type", "application/json")
	if c.sid != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: c.sid})
		req.Header.Set("X-CSRF-Token", c.sid+"-csrf")
	}
	if c.key != "" {
		req.AddCookie(&http.Cookie{Name: passkeyCookieName, Value: c.key})
	}
	for _, ck := range c.cookies {
		req.AddCookie(ck)
	}
	for k, v := range c.header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

// ceremonyKey is the key a begin set.
func ceremonyKey(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == passkeyCookieName && c.MaxAge > 0 {
			return c.Value
		}
	}
	t.Fatalf("no ceremony cookie; status %d, body %s", w.Code, w.Body.String())
	return ""
}

// ceremonyCookieSet reports whether w began a ceremony.
func ceremonyCookieSet(w *httptest.ResponseRecorder) bool {
	for _, c := range w.Result().Cookies() {
		if c.Name == passkeyCookieName && c.MaxAge > 0 {
			return true
		}
	}
	return false
}

// pkErrCode is a refusal's code.
func pkErrCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return body.Error.Code
}

// authenticator is a virtual authenticator for gitstack.example.
type authenticator struct {
	rp   virtualwebauthn.RelyingParty
	auth virtualwebauthn.Authenticator
}

func newAuthenticator() *authenticator {
	return &authenticator{
		rp:   virtualwebauthn.RelyingParty{ID: pkRPID, Name: "GitStack", Origin: pkOrigin},
		auth: virtualwebauthn.NewAuthenticator(),
	}
}

// create answers a begin's registration options with a new credential.
func (a *authenticator) create(t *testing.T, begin *httptest.ResponseRecorder) (virtualwebauthn.Credential, json.RawMessage) {
	t.Helper()
	parsed, err := virtualwebauthn.ParseAttestationOptions(begin.Body.String())
	if err != nil {
		t.Fatalf("parse attestation options: %v; body %s", err, begin.Body.String())
	}
	cred := virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)
	return cred, a.attest(cred, *parsed)
}

func (a *authenticator) attest(cred virtualwebauthn.Credential, opts virtualwebauthn.AttestationOptions) json.RawMessage {
	return json.RawMessage(virtualwebauthn.CreateAttestationResponse(a.rp, a.auth, cred, opts))
}

// get answers a begin's sign-in options with cred, the authenticator
// naming userULID as the user handle.
func (a *authenticator) get(t *testing.T, begin *httptest.ResponseRecorder, cred virtualwebauthn.Credential, userULID string) json.RawMessage {
	t.Helper()
	parsed, err := virtualwebauthn.ParseAssertionOptions(begin.Body.String())
	if err != nil {
		t.Fatalf("parse assertion options: %v; body %s", err, begin.Body.String())
	}
	id, err := passkeys.UserID(userULID)
	if err != nil {
		t.Fatal(err)
	}
	a.auth.Options.UserHandle = id
	return json.RawMessage(virtualwebauthn.CreateAssertionResponse(a.rp, a.auth, cred, *parsed))
}

// addPasskey adds a passkey named name to the account signed in on sid,
// through the two register calls, and returns it.
func (e *passkeyEnv) addPasskey(t *testing.T, a *authenticator, sid, name string) virtualwebauthn.Credential {
	t.Helper()
	begin := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: sid})
	if begin.Code != http.StatusOK {
		t.Fatalf("register begin: %d %s", begin.Code, begin.Body.String())
	}
	cred, resp := a.create(t, begin)
	fin := e.do(t, call{path: "/auth/passkey/register/finish", sid: sid, key: ceremonyKey(t, begin),
		body: map[string]any{"name": name, "credential": resp}})
	if fin.Code != http.StatusOK {
		t.Fatalf("register finish: %d %s", fin.Code, fin.Body.String())
	}
	a.auth.AddCredential(cred)
	return cred
}

// passkeyIdentity is the user's identity for cred.
func (e *passkeyEnv) passkeyIdentity(t *testing.T, uid string, cred virtualwebauthn.Credential) users.Identity {
	t.Helper()
	ids, err := e.users.Identities(context.Background(), uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if id.Is(users.MethodPasskey, pkRPID, passkeys.Subject(cred.ID)) {
			return id
		}
	}
	t.Fatalf("no passkey identity for %x among %+v", cred.ID, ids)
	return users.Identity{}
}

func (e *passkeyEnv) actions(t *testing.T) []string {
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

// signInWith runs a passkey sign-in with cred, as the user it names.
func (e *passkeyEnv) signInWith(t *testing.T, a *authenticator, cred virtualwebauthn.Credential, userULID, next string) *httptest.ResponseRecorder {
	t.Helper()
	begin := e.do(t, call{path: "/auth/passkey/signin/begin", body: map[string]string{}})
	if begin.Code != http.StatusOK {
		t.Fatalf("sign-in begin: %d %s", begin.Code, begin.Body.String())
	}
	return e.do(t, call{path: "/auth/passkey/signin/finish", key: ceremonyKey(t, begin),
		body: map[string]any{"next": next, "credential": a.get(t, begin, cred, userULID)}})
}

// Adding a passkey: the options exclude the account's passkeys, the new
// one is stored with its label under this server's RP ID, and the add is
// audited.
func TestPasskeyAdd(t *testing.T) {
	t.Parallel()
	e := newPasskeyEnv(t, config.AuthConfig{})
	a := newAuthenticator()
	first := e.addPasskey(t, a, "ana-sid", "  Work   laptop ")

	id := e.passkeyIdentity(t, e.ana.ULID, first)
	if id.Name != "Work laptop" || id.Provider != pkRPID || id.Credential == "" {
		t.Errorf("stored identity = %+v; want the cleaned name, the RP ID and a credential", id)
	}
	if !slices.Contains(e.actions(t), "auth.method_add") {
		t.Errorf("audit = %v; want auth.method_add", e.actions(t))
	}

	begin := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: "ana-sid"})
	opts, err := virtualwebauthn.ParseAttestationOptions(begin.Body.String())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(opts.ExcludeCredentials, func(c string) bool { return c == passkeys.Subject(first.ID) }) {
		t.Errorf("exclude credentials = %v; want ana's passkey %s", opts.ExcludeCredentials, passkeys.Subject(first.ID))
	}

	t.Run("a name over 64 characters", func(t *testing.T) {
		begin := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: "ana-sid"})
		_, resp := a.create(t, begin)
		fin := e.do(t, call{path: "/auth/passkey/register/finish", sid: "ana-sid", key: ceremonyKey(t, begin),
			body: map[string]any{"name": strings.Repeat("x", 65), "credential": resp}})
		if fin.Code != http.StatusBadRequest || pkErrCode(t, fin) != "invalid_name" {
			t.Errorf("finish = %d %s; want 400 invalid_name", fin.Code, fin.Body.String())
		}
	})
}

// Adding a passkey needs a recent sign-in: a stale session is sent to
// re-authenticate, back to the settings page the script names.
func TestPasskeyAddNeedsRecentAuth(t *testing.T) {
	t.Parallel()
	e := newPasskeyEnv(t, config.AuthConfig{})
	e.signIn(e.ana.ULID, "stale", time.Now().Add(-time.Hour))
	w := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{"return": "/settings?passkey_name=Phone#sign-in"}, sid: "stale"})
	if w.Code != http.StatusForbidden || pkErrCode(t, w) != codeReauthRequired {
		t.Fatalf("begin = %d %s; want 403 reauth_required", w.Code, w.Body.String())
	}
	var body struct {
		Error struct {
			Details struct {
				Redirect string `json:"redirect"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if want := reauthPageURL("/settings?passkey_name=Phone#sign-in", ""); body.Error.Details.Redirect != want {
		t.Errorf("redirect = %q; want %q", body.Error.Details.Redirect, want)
	}
	// An off-settings return is not followed.
	w = e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{"return": "/elsewhere"}, sid: "stale"})
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if want := reauthPageURL(signInSettingsPath, ""); body.Error.Details.Redirect != want {
		t.Errorf("redirect for /elsewhere = %q; want %q", body.Error.Details.Redirect, want)
	}
	// No session at all is turned away (requireAuth), and a CSRF header
	// is required.
	if w := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}}); w.Code == http.StatusOK || ceremonyCookieSet(w) {
		t.Errorf("begin with no session = %d; want a refusal", w.Code)
	}
	if w := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: "ana-sid",
		header: map[string]string{"X-CSRF-Token": "wrong"}}); w.Code != http.StatusForbidden || pkErrCode(t, w) != "csrf_invalid" {
		t.Errorf("begin with a wrong CSRF header = %d %s; want 403 csrf_invalid", w.Code, w.Body.String())
	}
}

// The begin asks for a sign-in that stays recent through the whole
// ceremony, so a finish never refuses a passkey the device already made:
// a sign-in 6 minutes old (recent now, stale before a 5-minute ceremony
// ends) is sent to re-authenticate, one 4 minutes old begins, and its
// finish succeeds even once the sign-in has gone stale.
func TestPasskeyAddRecentThroughTheCeremony(t *testing.T) {
	t.Parallel()
	e := newPasskeyEnv(t, config.AuthConfig{})
	e.signIn(e.ana.ULID, "ana-6m", time.Now().Add(-6*time.Minute))
	w := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: "ana-6m"})
	if w.Code != http.StatusForbidden || pkErrCode(t, w) != codeReauthRequired || ceremonyCookieSet(w) {
		t.Fatalf("begin 6 minutes after sign-in = %d %s; want 403 reauth_required, no ceremony", w.Code, w.Body.String())
	}

	e.signIn(e.ana.ULID, "ana-4m", time.Now().Add(-4*time.Minute))
	begin := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: "ana-4m"})
	if begin.Code != http.StatusOK {
		t.Fatalf("begin 4 minutes after sign-in = %d %s", begin.Code, begin.Body.String())
	}
	a := newAuthenticator()
	cred, resp := a.create(t, begin)
	// The sign-in goes stale while the browser asks for the passkey.
	e.signIn(e.ana.ULID, "ana-4m", time.Now().Add(-time.Hour))
	fin := e.do(t, call{path: "/auth/passkey/register/finish", sid: "ana-4m", key: ceremonyKey(t, begin),
		body: map[string]any{"name": "Late", "credential": resp}})
	if fin.Code != http.StatusOK {
		t.Fatalf("finish after the sign-in went stale = %d %s; want 200", fin.Code, fin.Body.String())
	}
	if id := e.passkeyIdentity(t, e.ana.ULID, cred); id.Name != "Late" {
		t.Errorf("stored identity = %+v", id)
	}
	// A finish with no session at all still refuses.
	begin = e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: "ana-sid"})
	_, resp = a.create(t, begin)
	if fin := e.do(t, call{path: "/auth/passkey/register/finish", key: ceremonyKey(t, begin),
		body: map[string]any{"credential": resp}}); fin.Code == http.StatusOK {
		t.Errorf("finish with no session = %d; want a refusal", fin.Code)
	}
}

// A ceremony begun for one account cannot add a passkey to another, and a
// credential id another account holds is identity_taken.
func TestPasskeyAddUserAndTakenChecks(t *testing.T) {
	t.Parallel()
	e := newPasskeyEnv(t, config.AuthConfig{})
	a := newAuthenticator()

	begin := e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: "ana-sid"})
	_, resp := a.create(t, begin)
	fin := e.do(t, call{path: "/auth/passkey/register/finish", sid: "ben-sid", key: ceremonyKey(t, begin),
		body: map[string]any{"credential": resp}})
	if fin.Code != http.StatusForbidden || pkErrCode(t, fin) != "reauth_wrong_account" {
		t.Fatalf("ana's ceremony finished as ben = %d %s; want 403 reauth_wrong_account", fin.Code, fin.Body.String())
	}
	if ids, _ := e.users.Identities(context.Background(), e.ben.ULID); len(ids) != 0 {
		t.Errorf("ben's identities = %+v; want none", ids)
	}

	// Ana's passkey, then ben presenting the same credential id.
	cred := e.addPasskey(t, a, "ana-sid", "")
	begin = e.do(t, call{path: "/auth/passkey/register/begin", body: map[string]string{}, sid: "ben-sid"})
	opts, err := virtualwebauthn.ParseAttestationOptions(begin.Body.String())
	if err != nil {
		t.Fatal(err)
	}
	fin = e.do(t, call{path: "/auth/passkey/register/finish", sid: "ben-sid", key: ceremonyKey(t, begin),
		body: map[string]any{"credential": a.attest(cred, *opts)}})
	if fin.Code != http.StatusConflict || pkErrCode(t, fin) != codeIdentityTaken {
		t.Fatalf("a colliding credential id = %d %s; want 409 identity_taken", fin.Code, fin.Body.String())
	}
}

// Signing in with a passkey: the account it names, a fresh session, the
// sign-in recorded on the identity (its last use and its counter).
func TestPasskeySignIn(t *testing.T) {
	t.Parallel()
	e := newPasskeyEnv(t, config.AuthConfig{})
	a := newAuthenticator()
	cred := e.addPasskey(t, a, "ana-sid", "Laptop")
	cred.Counter = 7

	w := e.signInWith(t, a, cred, e.ana.ULID, "/dashboard")
	if w.Code != http.StatusOK {
		t.Fatalf("finish = %d %s", w.Code, w.Body.String())
	}
	var body struct{ Redirect string }
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body.Redirect != "/login/continue?next=%2Fana" {
		t.Errorf("redirect = %q; want ana's page", body.Redirect)
	}
	sid := sessionCookie(w)
	if sess, ok := e.srv.sessions.Get(context.Background(), sid); !ok || sess.UserULID != e.ana.ULID || !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		t.Errorf("session %+v (ok %v); want ana's, authenticated now", sess, ok)
	}
	id := e.passkeyIdentity(t, e.ana.ULID, cred)
	stored, err := passkeys.Decode(id.Credential)
	if err != nil {
		t.Fatal(err)
	}
	if id.LastUsedAt == "" || stored.Authenticator.SignCount != 7 {
		t.Errorf("identity after sign-in: last used %q, counter %d; want set and 7", id.LastUsedAt, stored.Authenticator.SignCount)
	}

	t.Run("a passkey no account holds", func(t *testing.T) {
		stranger := virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)
		w := e.signInWith(t, a, stranger, e.ana.ULID, "/")
		if w.Code != http.StatusUnauthorized || pkErrCode(t, w) != codePasskeyUnknown {
			t.Errorf("finish = %d %s; want 401 passkey_unknown", w.Code, w.Body.String())
		}
		if sessionCookie(w) != "" {
			t.Error("an unknown passkey signed someone in")
		}
	})
	t.Run("a passkey naming another account", func(t *testing.T) {
		w := e.signInWith(t, a, cred, e.ben.ULID, "/")
		if w.Code == http.StatusOK || sessionCookie(w) != "" {
			t.Errorf("ana's passkey with ben's user handle = %d %s; want a refusal", w.Code, w.Body.String())
		}
	})
	t.Run("a replayed ceremony", func(t *testing.T) {
		w := e.do(t, call{path: "/auth/passkey/signin/finish", key: "no-such-key",
			body: map[string]any{"credential": json.RawMessage(`{}`)}})
		if w.Code != http.StatusBadRequest || pkErrCode(t, w) != methods.CodePasskeyFailed {
			t.Errorf("finish = %d %s; want 400 passkey_failed", w.Code, w.Body.String())
		}
	})
	t.Run("cross-origin", func(t *testing.T) {
		w := e.do(t, call{path: "/auth/passkey/signin/begin", body: map[string]string{},
			header: map[string]string{"Sec-Fetch-Site": "cross-site"}})
		if w.Code != http.StatusForbidden || pkErrCode(t, w) != "cross_origin" {
			t.Errorf("cross-site begin = %d %s; want 403 cross_origin", w.Code, w.Body.String())
		}
	})
}

// A signature counter that goes backwards locks the passkey for good: the
// refusal has its own code and names the passkey, the lock is stored (the
// passkey stops working and can be removed while another method works),
// and it is audited.
func TestPasskeyCloneLocks(t *testing.T) {
	t.Parallel()
	e := newPasskeyEnv(t, config.AuthConfig{})
	a := newAuthenticator()
	cred := e.addPasskey(t, a, "ana-sid", "Laptop")
	spare := e.addPasskey(t, newAuthenticator(), "ana-sid", "Phone")
	cred.Counter = 10
	if w := e.signInWith(t, a, cred, e.ana.ULID, "/"); w.Code != http.StatusOK {
		t.Fatalf("first sign-in = %d %s", w.Code, w.Body.String())
	}

	cred.Counter = 3 // a copy of the key that has signed fewer times
	w := e.signInWith(t, a, cred, e.ana.ULID, "/")
	if w.Code != http.StatusForbidden || pkErrCode(t, w) != methods.CodePasskeyLocked {
		t.Fatalf("clone sign-in = %d %s; want 403 passkey_locked", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Laptop") {
		t.Errorf("refusal %s does not name the passkey", w.Body.String())
	}
	if sessionCookie(w) != "" {
		t.Error("a cloned passkey signed someone in")
	}
	id := e.passkeyIdentity(t, e.ana.ULID, cred)
	pm := e.srv.passkeyMethod()
	if !methods.IsLocked(id) || pm.Works(id) {
		t.Errorf("identity after the clone warning: locked %v, works %v; want locked, not working", methods.IsLocked(id), pm.Works(id))
	}
	if !slices.Contains(e.actions(t), "auth.passkey_locked") {
		t.Errorf("audit = %v; want auth.passkey_locked", e.actions(t))
	}

	// The real key, its counter well ahead, stays locked out.
	cred.Counter = 50
	if w := e.signInWith(t, a, cred, e.ana.ULID, "/"); pkErrCode(t, w) != methods.CodePasskeyLocked {
		t.Errorf("sign-in after the lock = %d %s; want passkey_locked", w.Code, w.Body.String())
	}
	// It can go while the other passkey works.
	have, _ := e.users.Identities(context.Background(), e.ana.ULID)
	if !users.CanRemove(have, users.MethodPasskey, pkRPID, passkeys.Subject(cred.ID), e.srv.signInMethods().Works) {
		t.Error("the locked passkey cannot be removed beside a working one")
	}
	if users.CanRemove(have, users.MethodPasskey, pkRPID, passkeys.Subject(spare.ID), e.srv.signInMethods().Works) {
		t.Error("the working passkey can be removed though the other is locked")
	}
}

// Passkeys are a methods.Method: one works only for this server's RP ID,
// and the account has the method only with a working one.
func TestPasskeyMethodWorks(t *testing.T) {
	t.Parallel()
	e := newPasskeyEnv(t, config.AuthConfig{})
	a := newAuthenticator()
	cred := e.addPasskey(t, a, "ana-sid", "")
	id := e.passkeyIdentity(t, e.ana.ULID, cred)
	set := e.srv.signInMethods()
	if !set.Works(id) {
		t.Error("ana's passkey does not work")
	}
	stale := id
	stale.Provider = "old.example"
	if set.Works(stale) {
		t.Error("a passkey for another host works")
	}
	ms, err := set.For(context.Background(), e.ana)
	if err != nil || len(ms) == 0 || ms[0].Name() != methods.Passkey {
		t.Errorf("ana's methods = %v, %v; want passkey first", ms, err)
	}
	if ms, _ := set.For(context.Background(), e.ben); len(ms) != 0 {
		t.Errorf("ben's methods = %v; want none", ms)
	}
	// A server without a relying party offers none.
	bare := newPasskeyEnv(t, config.AuthConfig{})
	bare.srv.WithPasskeys(nil, false)
	if _, ok := bare.srv.signInMethods().Get(methods.Passkey); ok {
		t.Error("a server with no relying party offers passkeys")
	}
	if w := bare.do(t, call{path: "/auth/passkey/signin/begin", body: map[string]string{}}); w.Code != http.StatusNotFound || pkErrCode(t, w) != codePasskeyUnavailable {
		t.Errorf("begin with no relying party = %d %s; want 404 passkey_unavailable", w.Code, w.Body.String())
	}
}

// Re-authenticating by passkey: begin from the session, finish through
// the re-authentication form, which rotates the session; another
// account's ceremony proves nothing.
func TestPasskeyReauth(t *testing.T) {
	t.Parallel()
	e := newPasskeyEnv(t, config.AuthConfig{})
	a := newAuthenticator()
	cred := e.addPasskey(t, a, "ana-sid", "")
	e.signIn(e.ana.ULID, "ana-stale", time.Now().Add(-time.Hour))

	reauth := func(t *testing.T, sid, key string, credential json.RawMessage) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"csrf": {sid + "-csrf"}, "method": {methods.Passkey}, "next": {"/settings"}, "credential": {string(credential)}}
		req := httptest.NewRequest(http.MethodPost, "/auth/reauth", strings.NewReader(form.Encode()))
		req.RemoteAddr = nextClientAddr()
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		req.AddCookie(&http.Cookie{Name: passkeyCookieName, Value: key})
		w := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(w, req)
		return w
	}

	begin := e.do(t, call{path: "/auth/passkey/reauth/begin", body: map[string]string{}, sid: "ana-stale"})
	if begin.Code != http.StatusOK {
		t.Fatalf("reauth begin = %d %s", begin.Code, begin.Body.String())
	}
	cred.Counter = 2
	w := reauth(t, "ana-stale", ceremonyKey(t, begin), a.get(t, begin, cred, e.ana.ULID))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings" {
		t.Fatalf("reauth = %d %q; want 303 to /settings", w.Code, w.Header().Get("Location"))
	}
	sid := sessionCookie(w)
	if sess, ok := e.srv.sessions.Get(context.Background(), sid); !ok || sid == "ana-stale" || !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		t.Errorf("session after reauth %q %+v; want a new, recent one", sid, sess)
	}
	if id := e.passkeyIdentity(t, e.ana.ULID, cred); id.LastUsedAt == "" {
		t.Error("the re-authentication did not record the passkey's use")
	}
	if !slices.Contains(e.actions(t), "auth.reauth") {
		t.Errorf("audit = %v; want auth.reauth", e.actions(t))
	}

	t.Run("ben has no passkey to begin with", func(t *testing.T) {
		w := e.do(t, call{path: "/auth/passkey/reauth/begin", body: map[string]string{}, sid: "ben-sid"})
		if w.Code != http.StatusBadRequest {
			t.Errorf("ben's begin = %d %s; want 400", w.Code, w.Body.String())
		}
	})
	t.Run("a bad answer", func(t *testing.T) {
		e.signIn(e.ana.ULID, "ana-stale2", time.Now().Add(-time.Hour))
		begin := e.do(t, call{path: "/auth/passkey/reauth/begin", body: map[string]string{}, sid: "ana-stale2"})
		w := reauth(t, "ana-stale2", ceremonyKey(t, begin), json.RawMessage(`{"id":"x"}`))
		if want := reauthPageURL("/settings", methods.CodePasskeyFailed); w.Header().Get("Location") != want {
			t.Errorf("Location %q; want %q", w.Header().Get("Location"), want)
		}
		if sessionCookie(w) != "" {
			t.Error("a failed passkey re-authentication rotated the session")
		}
	})
	t.Run("a ceremony begun for another account", func(t *testing.T) {
		e.signIn(e.ana.ULID, "ana-stale3", time.Now().Add(-time.Hour))
		b := newAuthenticator()
		benCred := e.addPasskey(t, b, "ben-sid", "")
		begin := e.do(t, call{path: "/auth/passkey/reauth/begin", body: map[string]string{}, sid: "ben-sid"})
		w := reauth(t, "ana-stale3", ceremonyKey(t, begin), b.get(t, begin, benCred, e.ben.ULID))
		if want := reauthPageURL("/settings", "reauth_wrong_account"); w.Header().Get("Location") != want {
			t.Errorf("Location %q; want %q", w.Header().Get("Location"), want)
		}
	})
}

// Signing up with a passkey: off unless GITSTACK_PASSKEY_SIGNUP; then the
// gate decides as for GitHub, and on hosted an invite is required.
func TestPasskeySignup(t *testing.T) {
	t.Parallel()
	signupWith := func(t *testing.T, e *passkeyEnv, handle string, cookies ...*http.Cookie) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
		t.Helper()
		post := func(path string, body any, key string) *httptest.ResponseRecorder {
			b, _ := json.Marshal(body)
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
			req.RemoteAddr = nextClientAddr()
			for _, c := range cookies {
				req.AddCookie(c)
			}
			if key != "" {
				req.AddCookie(&http.Cookie{Name: passkeyCookieName, Value: key})
			}
			w := httptest.NewRecorder()
			e.srv.Handler().ServeHTTP(w, req)
			return w
		}
		begin := post("/auth/passkey/signup/begin", map[string]string{"handle": handle}, "")
		if begin.Code != http.StatusOK {
			return begin, nil
		}
		_, resp := newAuthenticator().create(t, begin)
		return begin, post("/auth/passkey/signup/finish", map[string]any{"credential": resp}, ceremonyKey(t, begin))
	}

	t.Run("off by default", func(t *testing.T) {
		e := newPasskeyEnv(t, config.AuthConfig{SignupMode: "open"})
		begin, _ := signupWith(t, e, "cleo")
		if begin.Code != http.StatusNotFound || pkErrCode(t, begin) != codePasskeyUnavailable {
			t.Errorf("begin = %d %s; want 404 passkey_unavailable", begin.Code, begin.Body.String())
		}
	})
	t.Run("open self-host", func(t *testing.T) {
		e := newPasskeyEnv(t, config.AuthConfig{SignupMode: "open", PasskeySignup: true})
		_, fin := signupWith(t, e, " Cleo ")
		if fin == nil || fin.Code != http.StatusOK {
			t.Fatalf("finish = %v", fin)
		}
		u, ok := e.users.ByHandle(context.Background(), "cleo")
		if !ok {
			t.Fatal("no account for cleo")
		}
		ids, _ := e.users.Identities(context.Background(), u.ULID)
		if len(ids) != 1 || ids[0].Method != users.MethodPasskey || ids[0].Provider != pkRPID {
			t.Errorf("cleo's identities = %+v; want her passkey", ids)
		}
		// The authenticator holds the account's ULID as its user handle.
		if stored, err := passkeys.Decode(ids[0].Credential); err != nil || len(stored.ID) == 0 {
			t.Errorf("stored credential: %v", err)
		}
		if sess, ok := e.srv.sessions.Get(context.Background(), sessionCookie(fin)); !ok || sess.UserULID != u.ULID {
			t.Errorf("session after signup %+v; want cleo's", sess)
		}
		var body struct{ Redirect string }
		_ = json.Unmarshal(fin.Body.Bytes(), &body)
		// The signup generated cleo's first recovery codes and holds them
		// for the page that shows them, which goes on to her namespace.
		// Nothing is stored until she confirms she saved them.
		if body.Redirect != "/settings/recovery-codes?next=%2Fcleo" {
			t.Errorf("redirect = %q", body.Redirect)
		}
		held, ok, _ := e.srv.recoveryCodes.Held(context.Background(), sessionCookie(fin))
		if !ok || len(held.Codes) != recoverycodes.SetSize || held.UserULID != u.ULID || !held.Signup {
			t.Errorf("held = %+v, %v; want cleo's signup set held for the new session", held, ok)
		}
		if st, err := e.srv.recoveryCodes.Status(context.Background(), u.ULID); err != nil || st.HasSet() {
			t.Errorf("cleo's stored codes = %+v, %v; want none before she confirms", st, err)
		}
		// The handle is cleo's now.
		begin, _ := signupWith(t, e, "cleo")
		if begin.Code != http.StatusConflict || pkErrCode(t, begin) != "handle_taken" {
			t.Errorf("a second cleo = %d %s; want 409 handle_taken", begin.Code, begin.Body.String())
		}
		begin, _ = signupWith(t, e, "admin")
		if pkErrCode(t, begin) != "handle_reserved" {
			t.Errorf("admin = %d %s; want handle_reserved", begin.Code, begin.Body.String())
		}
	})
	t.Run("closed", func(t *testing.T) {
		e := newPasskeyEnv(t, config.AuthConfig{SignupMode: "closed", PasskeySignup: true})
		if begin, _ := signupWith(t, e, "dora"); pkErrCode(t, begin) != "signup_closed" {
			t.Errorf("begin = %d %s; want signup_closed", begin.Code, begin.Body.String())
		}
	})
	t.Run("hosted admits without an invite", func(t *testing.T) {
		e := newPasskeyEnv(t, config.AuthConfig{SignupMode: "open", Hosted: true, PasskeySignup: true})
		if _, fin := signupWith(t, e, "cleo"); fin == nil || fin.Code != http.StatusOK {
			t.Fatalf("uninvited finish = %v; want an account", fin)
		}
		if u, ok := e.users.ByHandle(context.Background(), "cleo"); !ok || u.InvitedBy != "" {
			t.Errorf("cleo = %+v; want an uninvited account", u)
		}
	})
	t.Run("closed, an invite admits", func(t *testing.T) {
		e := newPasskeyEnv(t, config.AuthConfig{SignupMode: "closed", PasskeySignup: true})
		inv, token, err := e.invites.Create(context.Background(), e.ana, "")
		if err != nil {
			t.Fatal(err)
		}
		_, fin := signupWith(t, e, "dora", &http.Cookie{Name: inviteCookieName, Value: token})
		if fin == nil || fin.Code != http.StatusOK {
			t.Fatalf("invited finish = %v", fin)
		}
		u, ok := e.users.ByHandle(context.Background(), "dora")
		if !ok || u.InvitedBy != e.ana.ULID {
			t.Errorf("dora = %+v; want an account invited by ana", u)
		}
		if _, err := e.invites.Peek(context.Background(), token); err == nil {
			t.Errorf("invite %s is still claimable after the signup", inv.ULID)
		}
	})
}

// The signup page and the invite landing offer passkey signup only when it
// would admit the visitor.
func TestPasskeySignupPages(t *testing.T) {
	t.Parallel()
	get := func(t *testing.T, e *passkeyEnv, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = nextClientAddr()
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(w, req)
		return w
	}

	t.Run("no GitHub, passkey signup open", func(t *testing.T) {
		e := newPasskeyEnv(t, config.AuthConfig{SignupMode: "open", PasskeySignup: true})
		w := get(t, e, "/signup")
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, "data-passkey-signup") || strings.Contains(body, "data-signup-github") {
			t.Fatalf("/signup = %d; want the passkey button and no GitHub one:\n%s", w.Code, body)
		}
		if !strings.Contains(body, "data-passkey-signup-submit") {
			t.Error("the form's Enter does not make the passkey")
		}
		if !strings.Contains(body, `action="/signup"`) || strings.Contains(body, `action="/auth/github/start"`) {
			t.Error("the GitHub-less signup form still leaves for GitHub")
		}
	})
	t.Run("no GitHub, hosted, no invite", func(t *testing.T) {
		e := newPasskeyEnv(t, config.AuthConfig{SignupMode: "open", Hosted: true, PasskeySignup: true})
		w := get(t, e, "/signup")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-passkey-signup") {
			t.Errorf("uninvited /signup = %d; want the passkey button", w.Code)
		}
		// The invite landing offers Create account to an invited visitor.
		_, token, err := e.invites.Create(context.Background(), e.ana, "")
		if err != nil {
			t.Fatal(err)
		}
		w = get(t, e, "/invite/"+token)
		if !strings.Contains(w.Body.String(), "data-invite-create") {
			t.Errorf("invite landing lacks Create account:\n%s", w.Body.String())
		}
		w = get(t, e, "/signup", &http.Cookie{Name: inviteCookieName, Value: token})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-passkey-signup") {
			t.Errorf("invited /signup = %d; want the passkey button", w.Code)
		}
	})
	t.Run("passkey signup off", func(t *testing.T) {
		e := newPasskeyEnv(t, config.AuthConfig{SignupMode: "open"})
		if w := get(t, e, "/signup"); w.Code != http.StatusFound {
			t.Errorf("/signup with no way to sign up = %d; want a redirect", w.Code)
		}
		_, token, err := e.invites.Create(context.Background(), e.ana, "")
		if err != nil {
			t.Fatal(err)
		}
		if w := get(t, e, "/invite/"+token); strings.Contains(w.Body.String(), "data-invite-create") {
			t.Error("invite landing offers Create account with passkey signup off")
		}
	})
}

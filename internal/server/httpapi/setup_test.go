package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/setup"
)

const setupTestToken = "the-setup-token-the-setup-token-the-setup-token"

// newSetupEnv is a self-host with passkeys and no users, claimed with
// setupTestToken.
func newSetupEnv(t *testing.T) *passkeyEnv {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	srv, err := New(&config.Config{}, "", us, registry.NewPostgresStore(sqlDB), sess, devices.NewPostgresStore(sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	rp, err := passkeys.New(pkURL, "GitStack", nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithPasskeys(rp, false)
	audits := dbtest.Open(t)
	srv.WithAdminDB(audits)
	srv.WithRecoveryCodes(recoverycodes.NewStore(sqlDB))
	tok, err := setup.NewToken(setupTestToken)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithSetup(setup.New(tok, db.New(sqlDB).CountUsers))
	return &passkeyEnv{srv: srv, db: sqlDB, users: us, audits: audits}
}

func (e *passkeyEnv) setupGet(t *testing.T, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/setup", nil)
	req.Header.Set("Accept", "text/html")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

func (e *passkeyEnv) setupToken(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(url.Values{"token": {token}}.Encode()))
	req.RemoteAddr = nextClientAddr()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

// setupCookie is the setup token cookie w set.
func setupCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == setup.CookieName && c.MaxAge > 0 {
			return c
		}
	}
	t.Fatalf("no setup cookie; status %d", w.Code)
	return nil
}

// setupAdmin runs the admin ceremony for handle with the browser's
// cookies, and returns the begin and the finish (nil when begin refused).
func (e *passkeyEnv) setupAdmin(t *testing.T, handle string, cookies ...*http.Cookie) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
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
	begin := post("/auth/passkey/setup/begin", map[string]string{"handle": handle}, "")
	if begin.Code != http.StatusOK {
		return begin, nil
	}
	_, resp := newAuthenticator().create(t, begin)
	return begin, post("/auth/passkey/setup/finish", map[string]any{"credential": resp}, ceremonyKey(t, begin))
}

// POST /setup is refused cross-origin, as the setup ceremony's routes
// are: a page on another site cannot post the token form for a visitor
// (planting its own token cookie, or using the visitor's network to
// reach a server only they can), whatever the token.
func TestSetupTokenRefusesCrossOrigin(t *testing.T) {
	t.Parallel()
	e := newSetupEnv(t)
	for _, tc := range []struct {
		name   string
		header map[string]string
	}{
		{name: "Sec-Fetch-Site cross-site", header: map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{name: "an Origin of another site", header: map[string]string{"Origin": "https://evil.example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(url.Values{"token": {setupTestToken}}.Encode()))
			req.RemoteAddr = nextClientAddr()
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			e.srv.Handler().ServeHTTP(w, req)
			if w.Code != http.StatusForbidden {
				t.Fatalf("cross-origin POST /setup = %d; want 403", w.Code)
			}
			for _, c := range w.Result().Cookies() {
				if c.Name == setup.CookieName {
					t.Fatalf("cross-origin POST /setup set the setup cookie")
				}
			}
		})
	}
	// The same form from the server's own page still works.
	req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(url.Values{"token": {setupTestToken}}.Encode()))
	req.RemoteAddr = nextClientAddr()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("same-origin POST /setup = %d; want 303", w.Code)
	}
}

func TestSetupWizardMakesTheFirstAdmin(t *testing.T) {
	t.Parallel()
	e := newSetupEnv(t)
	ctx := context.Background()

	// The token step, then a wrong token.
	if w := e.setupGet(t); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-setup-token") {
		t.Fatalf("GET /setup = %d; want the token step\n%s", w.Code, w.Body.String())
	}
	if w := e.setupToken(t, "guess"); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "data-setup-bad-token") {
		t.Errorf("wrong token = %d; want 401 and the token step again", w.Code)
	}
	// The ceremony refuses a browser without the token.
	if begin, _ := e.setupAdmin(t, "root"); begin.Code != http.StatusNotFound {
		t.Errorf("begin without the token = %d; want 404", begin.Code)
	}

	tokenW := e.setupToken(t, " "+setupTestToken+" ")
	if tokenW.Code != http.StatusSeeOther || tokenW.Header().Get("Location") != setup.Path {
		t.Fatalf("right token = %d %q; want 303 to /setup", tokenW.Code, tokenW.Header().Get("Location"))
	}
	ck := setupCookie(t, tokenW)
	if w := e.setupGet(t, ck); !strings.Contains(w.Body.String(), "data-passkey-begin=\"/auth/passkey/setup/begin\"") {
		t.Fatalf("GET /setup with the token: want the admin step\n%s", w.Body.String())
	}

	_, fin := e.setupAdmin(t, "Root", ck)
	if fin == nil || fin.Code != http.StatusOK {
		t.Fatalf("finish = %v", fin)
	}
	var out struct{ Redirect string }
	if err := json.Unmarshal(fin.Body.Bytes(), &out); err != nil || !strings.HasPrefix(out.Redirect, signupRecoveryCodesPath) {
		t.Errorf("finish redirect = %q; want the recovery codes page", out.Redirect)
	}
	u, ok := e.users.ByHandle(ctx, "root")
	if !ok || !u.IsAdmin {
		t.Fatalf("root = %+v, %v; want an admin", u, ok)
	}
	if sess, ok := e.srv.sessions.Get(context.Background(), sessionCookie(fin)); !ok || sess.UserULID != u.ULID {
		t.Errorf("session after setup %+v; want root's", sess)
	}
	if !slices.Contains(e.actions(t), "auth.setup_admin") {
		t.Errorf("audit = %v; want auth.setup_admin", e.actions(t))
	}

	// Claimed: every setup route is gone, token or not.
	if w := e.setupGet(t, ck); w.Code != http.StatusNotFound {
		t.Errorf("GET /setup after = %d; want 404", w.Code)
	}
	if w := e.setupToken(t, setupTestToken); w.Code != http.StatusNotFound {
		t.Errorf("POST /setup after = %d; want 404", w.Code)
	}
	if begin, _ := e.setupAdmin(t, "second", ck); begin.Code != http.StatusNotFound {
		t.Errorf("begin after = %d; want 404", begin.Code)
	}
}

// A self-host whose GITSTACK_SETUP_TOKEN is too short starts, and its
// setup wizard refuses that token, saying why on the page: entering it
// never makes the first admin.
func TestSetupRefusesAShortEnvToken(t *testing.T) {
	t.Parallel()
	e := newSetupEnv(t)
	tok, err := setup.NewToken("letmein")
	if err != nil {
		t.Fatal(err)
	}
	e.srv.WithSetup(setup.New(tok, db.New(e.db).CountUsers))
	w := e.setupToken(t, "letmein")
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "data-setup-token-refused") {
		t.Fatalf("POST /setup with the short token = %d; want the refusal page:\n%s", w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == setup.CookieName && c.MaxAge > 0 {
			t.Fatal("the refused token set the setup cookie")
		}
	}
	if w := e.setupGet(t); !strings.Contains(w.Body.String(), "data-setup-token-refused") {
		t.Errorf("GET /setup = %d; want the refusal shown:\n%s", w.Code, w.Body)
	}
}

// A server that already has a user never shows setup, and a First create
// on it refuses.
func TestSetupClosedOnAServerWithUsers(t *testing.T) {
	t.Parallel()
	e := newSetupEnv(t)
	ctx := context.Background()
	if err := e.users.Add(ctx, users.User{ULID: "01HZAAAAAAAAAAAAAAAAAAAAAA", Handle: "ana", CreatedAt: "2026-11-08T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if w := e.setupGet(t); w.Code != http.StatusNotFound {
		t.Errorf("GET /setup = %d; want 404", w.Code)
	}
	_, err := e.users.Create(ctx, users.NewUser{Handle: "root", First: true, Identity: users.Identity{
		Method: users.MethodPasskey, Provider: pkRPID, Subject: "s", Credential: "c",
	}})
	if !errors.Is(err, users.ErrNotFirst) {
		t.Errorf("First create with a user = %v; want ErrNotFirst", err)
	}
	if _, ok := e.users.ByHandle(ctx, "root"); ok {
		t.Error("the refused create made an account")
	}
}

package httpapinode_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// buildCombinedHandler wires the server package's chi.Router (JSON API
// + cookie auth + csrf middleware) and ui.RegisterRoutes (HTML routes)
// onto the same router — i.e., what the httpserver graft node does in
// production. Returns the handler plus the seeded stores so tests can
// inspect/mutate them.
func buildCombinedHandler(t *testing.T) (http.Handler, *sessions.Store, users.Store) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	rps := registry.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	bus := events.New()
	// Hosted, as production is: the public site is mounted.
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: t.TempDir(), Hosted: true}
	ds := devices.NewPostgresStore(sqlDB)
	srv, err := httpapi.New(cfg, "", us, rps, sess, ds, bus)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Hosted:   true,
		Users:    us,
		Repos:    rps,
		RepoRoot: cfg.RepoRoot,
		Sessions: sess,
		Bus:      bus,
		Devices:  ds,
		Feedback: feedback.NewPostgresStore(sqlDB),
	}); err != nil {
		t.Fatalf("uiserver.RegisterRoutes: %v", err)
	}
	return srv.Handler(), sess, us
}

// TestRegisterRoutes_BothTreesMounted asserts that mounting
// ui.RegisterRoutes onto the same router as the JSON API tree does
// not shadow either side.
func TestRegisterRoutes_BothTreesMounted(t *testing.T) {
	h, _, _ := buildCombinedHandler(t)

	// /api/v1/health (no auth → 401, but the route exists; we just
	// want to confirm it isn't 404).
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/health", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusNotFound {
			t.Fatalf("/api/v1/health returned 404 - JSON route shadowed")
		}
	}

	// / answers with the homepage (ui/server site_home.go). Confirm it
	// isn't 404.
	{
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusNotFound {
			t.Fatalf("/ returned 404 - ui routes not mounted")
		}
	}

	// /login renders the form (200) even without a session.
	{
		req := httptest.NewRequest(http.MethodGet, "/login", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("/login status = %d, want 200", w.Code)
		}
	}
}

// TestRoot_SplitsOnSession: over the production router, / is the homepage
// for an anonymous visitor and a redirect to their namespace page for a
// signed-in one, while /marketing stays the homepage for both.
func TestRoot_SplitsOnSession(t *testing.T) {
	uid, _ := ulid.New()
	h, sess, usrs := buildCombinedHandler(t)
	if err := usrs.Add(context.Background(), users.User{ULID: uid, Handle: "joel", DisplayName: "Joel", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	sess.Put(context.Background(), "root-session", sessions.Session{UserULID: uid, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	get := func(path string, signedIn bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if signedIn {
			req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "root-session"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	if w := get("/", false); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-home") {
		t.Errorf("anonymous / = %d, want the homepage", w.Code)
	}
	if w := get("/", true); w.Code != http.StatusFound || w.Header().Get("Location") != "/joel" {
		t.Errorf("signed-in / = %d Location=%q, want 302 /joel", w.Code, w.Header().Get("Location"))
	}
	for _, signedIn := range []bool{false, true} {
		if w := get("/marketing", signedIn); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-home") {
			t.Errorf("/marketing (signed in: %v) = %d, want the homepage", signedIn, w.Code)
		}
	}
}

// TestE2E_CookieFlow simulates a full browser flow over the combined
// router: redirect → login form → minted session → cookie auth → CSRF
// gate on mutating verb → logout.
//
// Phase D removed POST /login (replaced by GitHub OAuth). The session
// is minted directly in this test so we still exercise the cookie-auth
// + CSRF + logout interaction without the OAuth round-trip.
func TestE2E_CookieFlow(t *testing.T) {
	plain := "E2ETOKEN1234567890"
	uid, _ := ulid.New()

	h, sess, usrs := buildCombinedHandler(t)
	if err := usrs.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "joel",
		DisplayName: "Joel",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	_ = plain // Phase G: plaintext is unused here; the cookie path below drives auth.

	// Step 1: unauth HTML route → 302 /login?next=...
	{
		req := httptest.NewRequest(http.MethodGet, "/joel/repo", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusFound {
			t.Fatalf("step 1: status = %d, want 302", w.Code)
		}
		if !strings.HasPrefix(w.Header().Get("Location"), "/login?next=") {
			t.Fatalf("step 1: Location = %q", w.Header().Get("Location"))
		}
	}

	// Step 2: login form renders.
	{
		req := httptest.NewRequest(http.MethodGet, "/login", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("step 2: status = %d, want 200", w.Code)
		}
	}

	// Step 3: mint a session directly (Phase D replaces POST /login with
	// the OAuth flow; that path is covered separately in
	// internal/server/httpapi/github_oauth_test.go).
	sid := "test-e2e-session-id"
	csrfTok := "test-e2e-csrf-token"
	sess.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: csrfTok,
		ExpiresAt: time.Now().Add(time.Hour),
	})

	// Step 4: authed GET /api/v1/me with cookie.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("step 4: status = %d, body=%s", w.Code, w.Body.String())
		}
	}

	// Step 5: cookie-authed mutating verb WITHOUT CSRF → 403.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/repos", strings.NewReader(`{"namespace":"joel","name":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("step 5: status = %d, want 403; body=%s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "csrf_invalid") {
			t.Fatalf("step 5: body missing csrf_invalid: %s", w.Body.String())
		}
	}

	// Step 6: cookie + correct CSRF header → reaches handler (no
	// csrf_invalid even if business logic still fails).
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/repos", strings.NewReader(`{"namespace":"joel","name":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrfTok)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "csrf_invalid") {
			t.Fatalf("step 6: still got csrf_invalid: %s", w.Body.String())
		}
	}

	// Step 7: logout.
	{
		req := httptest.NewRequest(http.MethodPost, "/logout", nil)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusFound {
			t.Fatalf("step 7: status = %d, want 302", w.Code)
		}
		if _, stillThere := sess.Get(context.Background(), sid); stillThere {
			t.Fatal("step 7: session still in store")
		}
	}
}

// TestAdminUserActionsNeedTheCSRFHeader pins the admin user page's actions
// behind the session's CSRF token on the combined router: a cookie-authed
// POST without the header is refused before the console sees it, and one
// with it reaches the console's handler.
func TestAdminUserActionsNeedTheCSRFHeader(t *testing.T) {
	h, sess, usrs := buildCombinedHandler(t)
	ctx := context.Background()
	adminID, _ := ulid.New()
	bobID, _ := ulid.New()
	for _, u := range []users.User{
		{ULID: adminID, Handle: "root", DisplayName: "Root", CreatedAt: "2026-11-09T00:00:00Z", IsAdmin: true},
		{ULID: bobID, Handle: "bob", DisplayName: "Bob", CreatedAt: "2026-11-09T00:00:00Z"},
	} {
		if err := usrs.Add(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	sess.Put(ctx, "admin-sid", sessions.Session{UserULID: adminID, CSRFToken: "admin-csrf", ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now()})
	post := func(csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/admin/users/bob/disable", nil)
		req.Header.Set("HX-Request", "true")
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "admin-sid"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for _, csrf := range []string{"", "wrong"} {
		if w := post(csrf); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "csrf_invalid") {
			t.Fatalf("csrf %q: %d %s; want 403 csrf_invalid", csrf, w.Code, w.Body.String())
		}
	}
	// This router wires no admin writes, so the console answers that the
	// change is unavailable: the request got past the CSRF check.
	if w := post("admin-csrf"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Account changes are unavailable on this server.") {
		t.Fatalf("with the token: %d %s", w.Code, w.Body.String())
	}
	if bob, _ := usrs.ByULID(ctx, bobID); bob.Disabled {
		t.Fatal("bob was disabled")
	}
}

package httpapi

import (
	"context"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// testServer bundles a *Server with the seeded user's ULID, the seeded
// device's ULID, and the plaintext token Bearer-authenticated tests
// should send. Helper shared by auth_cookie_test.go, csrf_test.go, and
// login_test.go.
type testServer struct {
	*Server
	testUserULID   string
	testDeviceULID string
	// testToken is the plaintext bearer token whose hash is stored in
	// the devices.Store. Send it as `Authorization: Bearer <testToken>`
	// in handler tests.
	testToken string
}

// newTestServerWithSeed returns a *testServer with one seeded user
// AND a matching device row in the devices.Store. The plaintext token
// is exposed on the returned *testServer as testToken.
func newTestServerWithSeed(t *testing.T) *testServer {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	uid, _ := ulid.New()
	plaintext := "test-bearer-token-aaaaaaaaaaaaaaaa"
	hash := auth.HashToken(plaintext)
	u := users.User{ULID: uid, Handle: "joel", DisplayName: "Joel",
		CreatedAt: "2026-05-22T00:00:00Z"}
	if err := us.Add(context.Background(), u); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	ds := devices.NewPostgresStore(sqlDB)
	dULID, _ := ulid.New()
	if err := ds.Create(context.Background(), devices.Device{
		ULID: dULID, UserULID: uid, Name: "test-device",
		TokenHash: hash, CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	rps := registry.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	srv, err := New(nil, "", us, rps, sess, ds, nil)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	return &testServer{Server: srv, testUserULID: uid, testDeviceULID: dULID, testToken: plaintext}
}

func TestAuth_CookieRouteRecognizesValidSession(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	sid := "sess-id-1"
	srv.sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  srv.testUserULID,
		CSRFToken: "csrf-1",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
}

// A session in use is renewed past its halfway mark, and the response
// carries the cookie's new lifetime; a fresh one is left alone.
func TestAuth_CookieSessionRenewsPastHalfway(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		left    time.Duration
		renewed bool
	}{
		{"fresh", sessions.TTL - time.Hour, false},
		{"past halfway", time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServerWithSeed(t)
			sid := "sess-id-1"
			srv.sessions.Put(context.Background(), sid, sessions.Session{
				UserULID: srv.testUserULID, CSRFToken: "csrf-1",
				ExpiresAt: time.Now().Add(tc.left),
			})

			req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
			req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
			}

			var got *http.Cookie
			for _, c := range w.Result().Cookies() {
				if c.Name == sessions.CookieName {
					got = c
				}
			}
			if !tc.renewed {
				if got != nil {
					t.Errorf("fresh session re-set its cookie: %v", got)
				}
				return
			}
			if got == nil || got.Value != sid || !got.HttpOnly {
				t.Fatalf("renewed cookie = %v; want %s=%s HttpOnly", got, sessions.CookieName, sid)
			}
			if min := int((sessions.TTL - time.Minute).Seconds()); got.MaxAge < min {
				t.Errorf("cookie MaxAge = %d; want about %d", got.MaxAge, int(sessions.TTL.Seconds()))
			}
			sess, ok := srv.sessions.Get(context.Background(), sid)
			if !ok || time.Until(sess.ExpiresAt) < sessions.TTL-time.Minute {
				t.Errorf("session expiry not renewed: %+v, %v", sess, ok)
			}
		})
	}
}

func TestAuth_HTMLRouteRedirectsToLogin(t *testing.T) {
	t.Parallel()
	owner := users.User{
		ULID:        mustULID(t),
		Handle:      "joel",
		DisplayName: "Joel",
		CreatedAt:   "2026-05-30T00:00:00Z",
	}
	h := newTestServerWithUIRoutes(t,
		[]users.User{owner},
		[]registry.Repo{{
			ID:        repotest.ID(owner.Handle, "repo"),
			Namespace: owner.Handle, Name: "repo", OwnerULID: owner.ULID,
			CreatedAt: "2026-05-30T00:00:00Z", Visibility: registry.VisibilityPrivate,
		}},
	)

	req := httptest.NewRequest(http.MethodGet, "/joel/repo", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Errorf("status = %d, want 302", w.Code)
	}
	loc := w.Header().Get("Location")
	wantLoc := "/login?next=%2Fjoel%2Frepo"
	if loc != wantLoc {
		t.Errorf("Location = %q, want %q", loc, wantLoc)
	}
}

func TestAuth_HTMLRouteAnonymousOnPublic200(t *testing.T) {
	t.Parallel()
	owner := users.User{
		ULID:        mustULID(t),
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-30T00:00:00Z",
	}
	h := newTestServerWithUIRoutes(t,
		[]users.User{owner},
		[]registry.Repo{{
			ID:        repotest.ID(owner.Handle, "site"),
			Namespace: owner.Handle, Name: "site", OwnerULID: owner.ULID,
			CreatedAt: "2026-05-30T00:00:00Z", Visibility: registry.VisibilityPublic,
		}},
	)
	req := httptest.NewRequest(http.MethodGet, "/"+owner.Handle+"/site", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code == http.StatusFound {
		t.Errorf("status = 302 to %q; want 200 (anonymous on public must NOT redirect)", w.Header().Get("Location"))
	}
}

// mustULID returns a fresh ULID or fails the test.
func mustULID(t *testing.T) string {
	t.Helper()
	uid, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	return uid
}

// newTestServerWithUIRoutes returns a chi-mounted combined handler: the
// httpapi.Server router plus uiserver.RegisterRoutes on top, seeded with
// the supplied users and repos.
func newTestServerWithUIRoutes(t *testing.T, us []users.User, rs []registry.Repo) http.Handler {
	t.Helper()
	h, _ := newTestServerWithUIRoutesRepos(t, us, rs)
	return h
}

// newTestServerWithUIRoutesAndSessions is newTestServerWithUIRoutes with no
// repos that also returns the session store, for tests that sign in.
func newTestServerWithUIRoutesAndSessions(t *testing.T, us []users.User) (http.Handler, *sessions.Store) {
	t.Helper()
	return newTestServerWithUIRoutesRepos(t, us, nil)
}

func newTestServerWithUIRoutesRepos(t *testing.T, us []users.User, rs []registry.Repo) (http.Handler, *sessions.Store) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	store := users.NewPostgresStore(sqlDB)
	for _, u := range us {
		if err := store.Add(context.Background(), u); err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	rps := registry.NewPostgresStore(sqlDB)
	for _, r := range rs {
		if err := rps.Create(context.Background(), r); err != nil {
			t.Fatalf("seed repo: %v", err)
		}
	}
	sess := sessions.NewStore(nil)
	bus := events.New()
	// Hosted, as production is: the public site is mounted.
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t), Hosted: true}
	ds := devices.NewPostgresStore(sqlDB)
	srv, err := New(cfg, "", store, rps, sess, ds, bus)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Hosted:   true,
		Users:    store,
		Repos:    rps,
		RepoRoot: cfg.RepoRoot,
		Sessions: sess,
		Bus:      bus,
		Devices:  ds,
		Feedback: feedback.NewPostgresStore(sqlDB),
		// Production wiring (nodes/httpapi): panics on page requests
		// render the UI's 500 page.
		InstallServerErrorPage: srv.WithServerErrorPage,
	}); err != nil {
		t.Fatalf("uiserver.RegisterRoutes: %v", err)
	}
	return srv.Handler(), sess
}

func TestAuth_APIRouteReturns401JSON(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

func TestAuth_LoginRouteIsExemptFromAuth(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code == http.StatusFound || w.Code == http.StatusUnauthorized {
		t.Errorf("status = %d, want anything but 302/401 for /login", w.Code)
	}
}

// A session the store could not read (the database did not answer) may be
// live: the request is anonymous, but the cookie stays, so the browser is
// still signed in once the database answers. A session the store knows is
// gone clears it.
func TestAuth_CookieSurvivesAFailedSessionRead(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	down := dbtest.Open(t)
	_ = down.Close()
	for _, tc := range []struct {
		name      string
		store     *sessions.Store
		wantClear bool
	}{
		{"the read failed", sessions.NewStore(down), false},
		{"no such session", sessions.NewStore(nil), true},
	} {
		srv.sessions = tc.store
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "sess-id-1"})
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", tc.name, w.Code)
		}
		cleared := false
		for _, c := range w.Result().Cookies() {
			if c.Name == sessions.CookieName && c.MaxAge < 0 {
				cleared = true
			}
		}
		if cleared != tc.wantClear {
			t.Errorf("%s: cookie cleared %v, want %v", tc.name, cleared, tc.wantClear)
		}
	}
}

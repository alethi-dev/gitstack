package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// sessionCookie is the last gs_session cookie w set, "" when none.
func sessionCookie(w *httptest.ResponseRecorder) string {
	var sid string
	for _, c := range w.Result().Cookies() {
		if c.Name == sessions.CookieName && c.MaxAge > 0 {
			sid = c.Value
		}
	}
	return sid
}

// TestMintSessionRotatesAndRecordsTheSignIn: the mint never reuses the
// browser's session id, revokes the session that id named, records when the
// user authenticated, and sends the event with sign_in_method.
func TestMintSessionRotatesAndRecordsTheSignIn(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	rec := captureAnalytics(t, srv.Server)
	u, ok := srv.users.ByULID(context.Background(), srv.testUserULID)
	if !ok {
		t.Fatal("seeded user missing")
	}
	const prev = "browser-old-session"
	srv.sessions.Put(context.Background(), prev, sessions.Session{UserULID: "someone-else", ExpiresAt: time.Now().Add(time.Hour)})

	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: prev})
	w := httptest.NewRecorder()
	before := time.Now().Add(-time.Second)
	got, err := srv.mintSession(w, req, sessionMint{User: u, Method: signInDev, Event: "login", Props: map[string]any{"method": "browser"}})
	if err != nil {
		t.Fatalf("mintSession: %v", err)
	}
	if got.ULID != u.ULID {
		t.Errorf("signed in %s, want %s", got.ULID, u.ULID)
	}
	sid := sessionCookie(w)
	if sid == "" || sid == prev {
		t.Fatalf("cookie = %q; want a fresh session id", sid)
	}
	if _, ok := srv.sessions.Get(context.Background(), prev); ok {
		t.Error("the browser's previous session survived the sign-in")
	}
	sess, ok := srv.sessions.Get(context.Background(), sid)
	if !ok || sess.UserULID != u.ULID {
		t.Fatalf("new session = %+v (ok %v)", sess, ok)
	}
	if sess.AuthedAt.Before(before) || !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		t.Errorf("AuthedAt = %v; want now", sess.AuthedAt)
	}

	events := rec.flush(t)
	if len(events) != 1 {
		t.Fatalf("events = %+v; want one login", events)
	}
	e := events[0]
	if e.name != "login" || e.props["sign_in_method"] != "dev" || e.props["method"] != "browser" || e.props["handle"] != "joel" {
		t.Errorf("event = %+v; want login with sign_in_method dev, method browser, handle joel", e)
	}
}

func TestMintSessionRefusesDisabledAccount(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	u := &users.User{ULID: srv.testUserULID, Handle: "joel", Disabled: true}
	w := httptest.NewRecorder()
	_, err := srv.mintSession(w, httptest.NewRequest(http.MethodGet, "/", nil), sessionMint{User: u, Method: signInGitHub})
	if !errors.Is(err, errAccountDisabled) {
		t.Errorf("err = %v; want errAccountDisabled", err)
	}
	if sessionCookie(w) != "" {
		t.Error("a disabled account got a session cookie")
	}
}

// TestMintSessionPromotesBootstrapAdmin: an account GITSTACK_ADMIN_ACCOUNTS
// names becomes an admin as it signs in, whatever the method; others do
// not.
func TestMintSessionPromotesBootstrapAdmin(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.cfg = &config.Config{}
	srv.cfg.Auth.AdminULIDs = []string{srv.testUserULID}
	ctx := context.Background()
	u, _ := srv.users.ByULID(ctx, srv.testUserULID)

	got, err := srv.mintSession(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), sessionMint{User: u, Method: signInDev})
	if err != nil {
		t.Fatalf("mintSession: %v", err)
	}
	if !got.IsAdmin {
		t.Error("listed account not promoted at sign-in")
	}
	if stored, _ := srv.users.ByULID(ctx, srv.testUserULID); !stored.IsAdmin {
		t.Error("promotion not persisted")
	}

	other := users.User{ULID: "01HZ" + strings.Repeat("M", 22), Handle: "mallory"}
	if err := srv.users.Add(ctx, other); err != nil {
		t.Fatal(err)
	}
	got, err = srv.mintSession(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), sessionMint{User: &other, Method: signInDev})
	if err != nil {
		t.Fatalf("mintSession: %v", err)
	}
	if got.IsAdmin {
		t.Error("unlisted account promoted")
	}
}

// TestDevLoginMintsThroughTheOneMint: dev login's session is the shared
// mint's, with a recorded sign-in time.
func TestDevLoginMintsThroughTheOneMint(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.WithDevAuth(true)
	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login", strings.NewReader(`{"handle":"joel"}`))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", w.Code, w.Body.String())
	}
	sess, ok := srv.sessions.Get(context.Background(), sessionCookie(w))
	if !ok || sess.UserULID != srv.testUserULID || !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		t.Errorf("session = %+v (ok %v); want joel's, authenticated now", sess, ok)
	}
}

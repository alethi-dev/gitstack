package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
)

// seedDeviceFor adds a second Device owned by srv.testUserULID to the
// server's existing devices.Store. The plaintext is irrelevant for
// these tests — they exercise the JSON surface, not auth.
func seedDeviceFor(t *testing.T, srv *testServer) (devices.Store, string) {
	t.Helper()
	ulid := "01J00000000000000000000DEF"
	if err := srv.devices.Create(context.Background(), devices.Device{
		ULID: ulid, UserULID: srv.testUserULID, Name: "joel-mbp",
		TokenHash: "sha256:placeholder",
		CreatedAt: "2026-05-31T12:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	return srv.devices, ulid
}

// authedCookieFor mints a session for srv.testUserULID and returns a
// (*http.Cookie, csrf string) the caller attaches to requests.
func authedCookieFor(t *testing.T, srv *testServer) *http.Cookie {
	t.Helper()
	sid := "sess-devices-test"
	srv.sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: srv.testUserULID, CSRFToken: "csrf-x",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	return &http.Cookie{Name: sessions.CookieName, Value: sid}
}

func TestDevicesListReturnsCallersDevices(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	_, _ = seedDeviceFor(t, srv)
	c := authedCookieFor(t, srv)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
	req.AddCookie(c)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200; body=%s", w.Code, w.Body.String())
	}
	var out []map[string]any
	if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	// newTestServerWithSeed seeds one device named "test-device";
	// seedDeviceFor adds a second named "joel-mbp" owned by the same
	// user. Both should be returned.
	found := map[string]bool{}
	for _, d := range out {
		if n, _ := d["name"].(string); n != "" {
			found[n] = true
		}
	}
	if len(out) != 2 || !found["joel-mbp"] || !found["test-device"] {
		t.Errorf("devices list = %+v; want two entries (test-device, joel-mbp)", out)
	}
}

func TestDevicesListRejectsAnonymous(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous status = %d; want 401", w.Code)
	}
}

func TestDeviceDeleteRevokesOwnDevice(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	ds, ulid := seedDeviceFor(t, srv)
	c := authedCookieFor(t, srv)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/devices/"+ulid, nil)
	req.AddCookie(c)
	req.Header.Set("X-CSRF-Token", "csrf-x")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Errorf("status = %d; want 204; body=%s", w.Code, w.Body.String())
	}
	if _, ok := ds.ByULID(req.Context(), ulid); ok {
		t.Errorf("device row still present after DELETE")
	}
}

func TestDeviceDeleteOnMissingReturns404(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	c := authedCookieFor(t, srv)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/devices/never-existed", nil)
	req.AddCookie(c)
	req.Header.Set("X-CSRF-Token", "csrf-x")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d; want 404", w.Code)
	}
}

func TestDeviceDeleteOnOthersDeviceReturns403(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	// Seed a device owned by a DIFFERENT user, into the server's
	// existing devices.Store.
	ds := srv.devices
	otherULID := "01J00000000000000000000DEF"
	if err := ds.Create(context.Background(), devices.Device{
		ULID: otherULID, UserULID: "01J00000000000000000000ZZZ",
		Name: "alice-mbp", TokenHash: "sha256:x",
		CreatedAt: "2026-05-31T12:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	c := authedCookieFor(t, srv)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/devices/"+otherULID, nil)
	req.AddCookie(c)
	req.Header.Set("X-CSRF-Token", "csrf-x")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("status = %d; want 403 (not owner, not admin)", w.Code)
	}
	if _, ok := ds.ByULID(req.Context(), otherULID); !ok {
		t.Errorf("other user's device deleted by non-owner")
	}
}

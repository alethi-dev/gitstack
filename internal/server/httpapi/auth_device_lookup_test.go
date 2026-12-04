package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/protocol"
)

// TestAuthBearerResolvesViaDevicesStore exercises the Task 1 happy path:
// a Bearer header whose token matches a row in the devices.Store
// resolves to the owning user via ByULID, and the request hits the
// downstream handler with the user attached to its context.
func TestAuthBearerResolvesViaDevicesStore(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+srv.testToken)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200; body=%s", w.Code, w.Body.String())
	}
}

// TestAuthBearerUnknownTokenIs401 pins the spec rule that a present-but-
// unknown Bearer token denies; we do NOT fall through to anonymous.
func TestAuthBearerUnknownTokenIs401(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer never-minted-token")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d; want 401; body=%s", w.Code, w.Body.String())
	}
}

// TestAuthBasicResolvesViaDevicesStore exercises the same happy path on
// the Basic branch — used by git smart-HTTP. The username is irrelevant;
// the password is the device token.
func TestAuthBasicResolvesViaDevicesStore(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.SetBasicAuth("anything", srv.testToken)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200; body=%s", w.Code, w.Body.String())
	}
}

// TestAuthTouchFiresOnSuccessfulBearer pins that the middleware calls
// devices.Store.Touch after a successful Bearer resolve. The TOML store's
// debounce window is 60s; two consecutive requests in the same test
// produce exactly one persisted Touch — assert via ByULID's LastSeenAt.
func TestAuthTouchFiresOnSuccessfulBearer(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)

	d, ok := srv.devices.ByULID(context.Background(), srv.testDeviceULID)
	if !ok {
		t.Fatal("seeded device missing")
	}
	if d.LastSeenAt != "" {
		t.Fatalf("LastSeenAt non-empty before any request: %q", d.LastSeenAt)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+srv.testToken)
	srv.Handler().ServeHTTP(httptest.NewRecorder(), req)

	d2, _ := srv.devices.ByULID(req.Context(), srv.testDeviceULID)
	if d2.LastSeenAt == "" {
		t.Errorf("LastSeenAt still empty after Bearer-auth'd request; Touch did not fire")
	}

	// Touch debounces within 60s — a second request should NOT advance
	// LastSeenAt.
	first := d2.LastSeenAt
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req2.Header.Set("Authorization", "Bearer "+srv.testToken)
	srv.Handler().ServeHTTP(httptest.NewRecorder(), req2)

	d3, _ := srv.devices.ByULID(req.Context(), srv.testDeviceULID)
	if d3.LastSeenAt != first {
		t.Errorf("LastSeenAt advanced inside debounce window: %q -> %q", first, d3.LastSeenAt)
	}
}

// TestAuthRecordsClientVersion pins that an authenticated gs request stores
// its X-GS-Client-Version on the device row, and that an unstamped "dev"
// build or a request without the header leaves the recorded one alone.
func TestAuthRecordsClientVersion(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	call := func(version string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.Header.Set("Authorization", "Bearer "+srv.testToken)
		if version != "" {
			req.Header.Set(protocol.HeaderClient, version)
		}
		srv.Handler().ServeHTTP(httptest.NewRecorder(), req)
		d, _ := srv.devices.ByULID(req.Context(), srv.testDeviceULID)
		return d.LastClientVersion
	}
	if got := call("0.9.1"); got != "0.9.1" {
		t.Fatalf("LastClientVersion = %q, want 0.9.1", got)
	}
	for _, v := range []string{"", "dev", "0.9.1; DROP TABLE"} {
		if got := call(v); got != "0.9.1" {
			t.Errorf("after header %q LastClientVersion = %q, want 0.9.1 kept", v, got)
		}
	}
	if got := call("0.10.0"); got != "0.10.0" {
		t.Errorf("after upgrade LastClientVersion = %q, want 0.10.0", got)
	}
	if got := srv.devices.LatestClientVersion(context.Background(), srv.testUserULID); got != "0.10.0" {
		t.Errorf("LatestClientVersion = %q, want 0.10.0", got)
	}
}

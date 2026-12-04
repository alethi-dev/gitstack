package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
)

func TestDevAuthRouteUnmountedWhenDisabled(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	// Server constructed without WithDevAuth(true). Route must 404.
	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login",
		strings.NewReader(`{"handle":"joel"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("dev_auth=false: status = %d; want 404 (route unmounted)", w.Code)
	}
}

func TestDevAuthRouteServedWhenEnabled(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.WithDevAuth(true)

	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login",
		strings.NewReader(`{"handle":"joel"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("dev_auth=true: status = %d; want 200; body=%s", w.Code, w.Body.String())
	}
	// Cookie was minted.
	var sid string
	for _, c := range w.Result().Cookies() {
		if c.Name == sessions.CookieName {
			sid = c.Value
		}
	}
	if sid == "" {
		t.Errorf("no %s cookie", sessions.CookieName)
	}
}

func TestDevAuthRouteBypassesAuthMiddleware(t *testing.T) {
	t.Parallel()
	// Anonymous POST must not be redirected by isLoginRoute / auth() —
	// the route IS the login entry point. The previous test already
	// proves this (200, not 302), but pin it explicitly so an
	// accidental gate addition fails CI.
	srv := newTestServerWithSeed(t)
	srv.WithDevAuth(true)
	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login",
		strings.NewReader(`{"handle":"joel"}`))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code == http.StatusFound {
		t.Errorf("status = 302; want 200 (route must bypass auth gate)")
	}
}

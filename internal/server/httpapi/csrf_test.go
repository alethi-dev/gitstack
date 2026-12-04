package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCSRF_SafeMethodsPass(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		req := httptest.NewRequest(m, "/", nil)
		ctx := context.WithValue(req.Context(), ctxKeyAuthVia, "cookie")
		ctx = context.WithValue(ctx, ctxKeyCSRFToken, "real-csrf")
		req = req.WithContext(ctx)
		w := httptest.NewRecorder()
		handlerCalled := false
		next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { handlerCalled = true })
		srv.csrf(next).ServeHTTP(w, req)
		if !handlerCalled {
			t.Errorf("method=%s: expected handler to be called", m)
		}
	}
}

func TestCSRF_BearerAuthExempt(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKeyAuthVia, "bearer"))
	w := httptest.NewRecorder()
	called := false
	srv.csrf(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).ServeHTTP(w, req)
	if !called {
		t.Error("bearer-authed POST should pass CSRF")
	}
}

func TestCSRF_BasicAuthExempt(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKeyAuthVia, "basic"))
	w := httptest.NewRecorder()
	called := false
	srv.csrf(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).ServeHTTP(w, req)
	if !called {
		t.Error("basic-authed POST should pass CSRF")
	}
}

func TestCSRF_CookieAuthRequiresHeaderMatch(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", nil)
	req.Header.Set("X-CSRF-Token", "real-csrf")
	ctx := context.WithValue(req.Context(), ctxKeyAuthVia, "cookie")
	ctx = context.WithValue(ctx, ctxKeyCSRFToken, "real-csrf")
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	called := false
	srv.csrf(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).ServeHTTP(w, req)
	if !called {
		t.Errorf("expected pass; got status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestCSRF_CookieAuthMismatchRejected(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", nil)
	req.Header.Set("X-CSRF-Token", "wrong")
	ctx := context.WithValue(req.Context(), ctxKeyAuthVia, "cookie")
	ctx = context.WithValue(ctx, ctxKeyCSRFToken, "real-csrf")
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	called := false
	srv.csrf(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).ServeHTTP(w, req)
	if called {
		t.Error("handler must not be called on mismatch")
	}
	if w.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", w.Code)
	}
}

func TestCSRF_CookieAuthMissingHeaderRejected(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", nil)
	ctx := context.WithValue(req.Context(), ctxKeyAuthVia, "cookie")
	ctx = context.WithValue(ctx, ctxKeyCSRFToken, "real-csrf")
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	srv.csrf(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", w.Code)
	}
}

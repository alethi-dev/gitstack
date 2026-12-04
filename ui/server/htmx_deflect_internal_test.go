package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestDeflectHTMX pins the answer an htmx request gets from an endpoint
// that serves stored bytes: no bytes, a 204 with HX-Redirect to the same
// path and query, never cached. Anything else passes through, and every
// answer varies on HX-Request.
func TestDeflectHTMX(t *testing.T) {
	t.Parallel()
	const path = "/api/v1/repos/acme/web/blob/main/a.txt?raw=1"

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("HX-Request", "true")
	if !DeflectHTMX(w, r) {
		t.Fatal("htmx request was not deflected")
	}
	if w.Code != http.StatusNoContent || w.Header().Get("HX-Redirect") != path || w.Body.Len() != 0 {
		t.Errorf("deflected = %d, HX-Redirect %q, %d body bytes; want 204 to %s, no body", w.Code, w.Header().Get("HX-Redirect"), w.Body.Len(), path)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := w.Header().Get("Vary"); got != "HX-Request" {
		t.Errorf("Vary = %q, want HX-Request", got)
	}

	w = httptest.NewRecorder()
	if DeflectHTMX(w, httptest.NewRequest(http.MethodGet, path, nil)) {
		t.Fatal("plain request was deflected")
	}
	if got := w.Header().Get("Vary"); got != "HX-Request" {
		t.Errorf("plain Vary = %q, want HX-Request", got)
	}
	if w.Header().Get("HX-Redirect") != "" {
		t.Error("plain request got HX-Redirect")
	}

	// A path a browser would read as another host is refused, not followed.
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.URL.Path = "//evil.example/x"
	r.Header.Set("HX-Request", "true")
	if !DeflectHTMX(w, r) || w.Code != http.StatusBadRequest || w.Header().Get("HX-Redirect") != "" {
		t.Errorf("protocol-relative path = %d, HX-Redirect %q; want 400 and none", w.Code, w.Header().Get("HX-Redirect"))
	}
}

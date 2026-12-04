package marketing

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Every site page is a templ page on the ui route tree (ui/server site*.go);
// the static handler answers none of them, nor anything else outside
// public/'s served paths.
func TestHandler_SitePagesNotServed(t *testing.T) {
	h := Handler()
	for _, path := range []string{"/", "/index.html", "/marketing", "/logos", "/docs", "/blog", "/terms", "/terms/changelog", "/privacy", "/dmca", "/changelog", "/changelog.xml", "/robots.txt"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", path, w.Code)
		}
	}
}

// The files under public/ are served as-is with their content type and
// cache policy.
func TestHandler_StaticFiles(t *testing.T) {
	h := Handler()
	for path, want := range map[string][2]string{
		"/install.sh":                        {"text/plain; charset=utf-8", "public, max-age=300"},
		"/favicon.svg":                       {"image/svg+xml", "public, max-age=3600"},
		"/og-default.png":                    {"image/png", "public, max-age=3600"},
		"/og/docs/getting-started.png":       {"image/png", "public, max-age=3600"},
		"/og/blog/introducing-gitstack.png":  {"image/png", "public, max-age=3600"},
		"/assets/brand/gitstack-mark.svg":    {"image/svg+xml", "public, max-age=3600"},
		"/assets/brand/gitstack-mark-80.png": {"image/png", "public, max-age=3600"},
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != want[0] || w.Header().Get("Cache-Control") != want[1] {
			t.Errorf("%s = %d %q %q; want 200 %q %q", path, w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"), want[0], want[1])
		}
		if w.Body.Len() == 0 {
			t.Errorf("%s: empty body", path)
		}
	}
	// A missing card is a 404, not the homepage or an empty 200.
	req := httptest.NewRequest(http.MethodGet, "/og/docs/no-such-doc.png", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("/og/docs/no-such-doc.png status = %d, want 404", w.Code)
	}
}

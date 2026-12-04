package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A path that misses a route only by its trailing slash is redirected to
// the path without it (ui/server/trailing_slash.go), on the full route
// tree: ui pages, site pages and console pages alike. A path that matches
// nothing either way is still the site's 404 page.
func TestTrailingSlashRedirect_FullRouter(t *testing.T) {
	t.Parallel()
	h := newTestServerWithUIRoutes(t, nil, nil)
	do := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for path, want := range map[string]string{
		"/alice/":                "/alice",
		"/alice/web/":            "/alice/web",
		"/alice/web/reviews/R1/": "/alice/web/reviews/R1",
		"/changelog/":            "/changelog",
		"/terms/":                "/terms",
		"/settings/":             "/settings",
		"/api/v1/me/":            "/api/v1/me",
		// The other way round: a tree root's URL ends in a slash.
		"/alice/web/tree/main":               "/alice/web/tree/main/",
		"/alice/web/tree/feature%2Fx?path=1": "/alice/web/tree/feature%2Fx/?path=1",
	} {
		if w := do(path); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != want {
			t.Errorf("%s = %d Location=%q, want a 301 to %q", path, w.Code, w.Header().Get("Location"), want)
		}
	}
	// No route either way, and paths whose redirect would start "//" (a
	// browser reads that as another host), are the site's 404 page.
	for _, path := range []string{"/a/b/c/d/e/f/", "//evil.com/", "//evil.com/x/", "//evil.com/tree/main"} {
		if w := do(path); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Page not found") {
			t.Errorf("%s = %d Location=%q, want the site's 404 page", path, w.Code, w.Header().Get("Location"))
		}
	}
}

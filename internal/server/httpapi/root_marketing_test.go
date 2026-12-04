package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The site's templ pages (ui/server/site.go) are registered as exact paths
// on the ui route tree, so they outrank its /{ns} and /{ns}/{name} patterns:
// /marketing and /changelog must not render the home of a namespace of that
// name, and
// /terms/changelog, the only legal page under a subpath, must not render a
// repo page, and /docs/<slug> and /blog/<slug> are pages, not repos. chi
// backtracks from the static /terms subtree to /{ns}/{name}, so a legal
// subpath without its own registration reaches the repo route; its namespace
// is reserved, so it answers 404.
func TestSitePages_BeatUIRoutes(t *testing.T) {
	t.Parallel()
	h := newTestServerWithUIRoutes(t, nil, nil)
	do := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// Control: an ordinary /{ns}/{name} path really is claimed by the ui
	// repo route, so the assertions below are a precedence test and not a
	// tautology.
	if w := do("/acme/changelog"); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
		t.Fatalf("/acme/changelog = %d Location=%q, want a 302 to /login from /{ns}/{name}; the ui route tree is not registered and this test proves nothing",
			w.Code, w.Header().Get("Location"))
	}
	// A legal subpath without its own page falls back to /{ns}/{name}, but
	// "privacy" is a reserved namespace, so it answers 404 rather than a repo
	// page or the login gate.
	if w := do("/privacy/changelog"); w.Code != http.StatusNotFound {
		t.Errorf("/privacy/changelog = %d Location=%q, want 404 for a reserved namespace", w.Code, w.Header().Get("Location"))
	}

	for path, want := range map[string]string{
		"/":                          `data-home`,
		"/marketing":                 `data-home`,
		"/logos":                     `data-home`,
		"/changelog":                 `data-changelog`,
		"/terms":                     `<h1>Terms of Service</h1>`,
		"/terms/changelog":           `<h1>Terms Changelog</h1>`,
		"/privacy":                   `<h1>Privacy Policy</h1>`,
		"/dmca":                      `<h1>DMCA Policy</h1>`,
		"/docs/getting-started":      `data-site-article`,
		"/blog":                      `<h1 class="rd-card-title">Posts</h1>`,
		"/blog/introducing-gitstack": `data-site-article`,
	} {
		w := do(path)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s = %d Location=%q, want the site page carrying %q", path, w.Code, w.Header().Get("Location"), want)
		}
	}
	for _, feed := range []string{"/changelog.xml", "/blog/rss.xml"} {
		if w := do(feed); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/rss+xml") {
			t.Errorf("%s = %d %q, want the RSS feed", feed, w.Code, w.Header().Get("Content-Type"))
		}
	}
	if w := do("/docs"); w.Code != http.StatusFound || w.Header().Get("Location") != "/docs/getting-started" {
		t.Errorf("/docs = %d Location=%q, want a 302 to the first doc", w.Code, w.Header().Get("Location"))
	}
	// Unknown docs and blog pages, one segment deep or more, are the site's
	// 404, not a repo route's login redirect.
	for _, path := range []string{"/docs/no-such-page", "/docs/a/b", "/blog/no-such-post", "/blog/a/b"} {
		if w := do(path); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Page not found") {
			t.Errorf("%s = %d Location=%q, want the site's 404 page", path, w.Code, w.Header().Get("Location"))
		}
	}
}

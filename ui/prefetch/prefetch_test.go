package prefetch

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// newRouter is a router with the gate in front and one page route plus
// one route that does something on GET; hits counts handler runs by
// route.
func newRouter(t *testing.T, page http.HandlerFunc) (http.Handler, map[string]int) {
	t.Helper()
	hits := map[string]int{}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", defaultCacheControl)
			next.ServeHTTP(w, r)
		})
	})
	r.Use(Gate(r))
	r.Get("/{ns}/{name}/reviews/{reviewId}", func(w http.ResponseWriter, r *http.Request) {
		hits["review"]++
		page(w, r)
	})
	r.Get("/{ns}/{name}/tree/{rev}/*", func(w http.ResponseWriter, r *http.Request) {
		hits["tree"]++
		page(w, r)
	})
	r.Get("/{ns}/{name}/settings", func(w http.ResponseWriter, r *http.Request) {
		hits["settings"]++
		page(w, r)
	})
	r.Get("/auth/github/start", func(w http.ResponseWriter, r *http.Request) {
		hits["oauth"]++
		http.Redirect(w, r, "https://github.com/login/oauth/authorize", http.StatusFound)
	})
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/me", func(w http.ResponseWriter, r *http.Request) {
			hits["api"]++
		})
	})
	return r, hits
}

func okPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<html><body>page</body></html>"))
}

func get(h http.Handler, path string, prefetch bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Boosted", "true")
	if prefetch {
		req.Header.Set(Header, "1")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestGateCachesPrefetchedPage(t *testing.T) {
	h, hits := newRouter(t, okPage)
	for _, path := range []string{"/acme/web/reviews/R12", "/acme/web/tree/main/docs/a%20b.md"} {
		w := get(h, path, true)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", path, w.Code)
		}
		if got := w.Header().Get("Cache-Control"); got != "private, max-age=10" {
			t.Errorf("%s: Cache-Control = %q, want private, max-age=10", path, got)
		}
		vary := strings.Join(w.Header().Values("Vary"), ", ")
		for _, want := range []string{"HX-Request", "HX-Boosted", "HX-Target", "HX-History-Restore-Request", "X-Cb-Expanded", "X-GS-Nav-Epoch"} {
			if !strings.Contains(vary, want) {
				t.Errorf("%s: Vary %q lacks %s", path, vary, want)
			}
		}
		if strings.Contains(vary, Header) {
			t.Errorf("%s: Vary %q names the prefetch marker, so the click could never reuse the response", path, vary)
		}
	}
	if hits["review"] != 1 || hits["tree"] != 1 {
		t.Errorf("hits = %v, want one per page", hits)
	}
}

func TestGateLeavesOrdinaryRequestsAlone(t *testing.T) {
	h, _ := newRouter(t, okPage)
	w := get(h, "/acme/web/reviews/R12", false)
	if got := w.Header().Get("Cache-Control"); got != defaultCacheControl {
		t.Errorf("Cache-Control = %q, want %q", got, defaultCacheControl)
	}
	if v := w.Header().Values("Vary"); len(v) != 0 {
		t.Errorf("Vary = %q, want none", v)
	}
}

// A prefetch of a route not in Pages is refused before its handler runs,
// with nothing the browser could reuse.
func TestGateRefusesOtherRoutes(t *testing.T) {
	h, hits := newRouter(t, okPage)
	for _, path := range []string{
		"/auth/github/start",
		"/acme/web/settings",
		"/api/v1/me",
		"/acme/web/reviews/R12?go-get=1",
		"/no/such/route/at/all/x",
	} {
		w := get(h, path, true)
		if w.Code != http.StatusNoContent {
			t.Errorf("%s: status %d, want 204", path, w.Code)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", path, got)
		}
		if w.Body.Len() != 0 {
			t.Errorf("%s: body %q, want empty", path, w.Body.String())
		}
	}
	if len(hits) != 0 {
		t.Errorf("handlers ran for refused prefetches: %v", hits)
	}

	req := httptest.NewRequest(http.MethodPost, "/acme/web/reviews/R12", nil)
	req.Header.Set(Header, "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || hits["review"] != 0 {
		t.Errorf("POST prefetch: status %d, hits %v; want 204 and no handler run", w.Code, hits)
	}
}

// Only a 200 with the default policy is kept: an error or a redirect is
// asked for again on the click, and a page's own policy wins.
func TestGateCachesOnlyPlainOK(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"not found": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "nope", http.StatusNotFound)
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		},
		"own policy": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			okPage(w, r)
		},
	}
	for name, page := range cases {
		h, _ := newRouter(t, page)
		w := get(h, "/acme/web/reviews/R12", true)
		if got := w.Header().Get("Cache-Control"); strings.Contains(got, "max-age") {
			t.Errorf("%s: Cache-Control = %q, want no max-age", name, got)
		}
	}
}

func TestRequested(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if Requested(req) {
		t.Fatal("Requested without the header")
	}
	req.Header.Set(Header, "1")
	if !Requested(req) {
		t.Fatal("not Requested with the header")
	}
}

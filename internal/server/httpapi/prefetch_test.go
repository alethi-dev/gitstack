package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/prefetch"
)

// Every page prefetch.Pages names is a GET route of the full router, so
// the allowlist cannot silently stop matching a renamed route.
func TestPrefetchPagesAreRoutes(t *testing.T) {
	t.Parallel()
	h, _ := newTestServerWithUIRoutesRepos(t, nil, nil)
	full, ok := h.(chi.Routes)
	if !ok {
		t.Fatalf("handler %T is not the router", h)
	}
	routes := map[string]bool{}
	if err := chi.Walk(full, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet {
			routes[route] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range prefetch.Pages {
		if !routes[p] {
			t.Errorf("prefetch.Pages names %s, which is no GET route", p)
		}
	}
}

func prefetchGet(h http.Handler, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Boosted", "true")
	req.Header.Set(prefetch.Header, "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// A prefetch of a page gets a short private lifetime; one of a GET that
// acts (an OAuth start, the CLI login page, a sign-in link) is refused
// before its handler runs.
func TestPrefetchThroughTheServer(t *testing.T) {
	t.Parallel()
	owner := users.User{
		ULID:        mustULID(t),
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-30T00:00:00Z",
	}
	h := newTestServerWithUIRoutes(t, []users.User{owner}, nil)

	w := prefetchGet(h, "/alice")
	if w.Code != http.StatusOK {
		t.Fatalf("/alice prefetch: status %d, want 200", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "private, max-age=10" {
		t.Errorf("/alice prefetch: Cache-Control = %q, want private, max-age=10", got)
	}
	if vary := strings.Join(w.Header().Values("Vary"), ", "); !strings.Contains(vary, "HX-Boosted") {
		t.Errorf("/alice prefetch: Vary = %q, want HX-Boosted among them", vary)
	}

	req := httptest.NewRequest(http.MethodGet, "/alice", nil)
	req.Header.Set("HX-Request", "true")
	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, req)
	if got := plain.Header().Get("Cache-Control"); got != cachePrivate {
		t.Errorf("/alice without the marker: Cache-Control = %q, want %q", got, cachePrivate)
	}

	for _, path := range []string{
		"/auth/github/start",
		"/login/continue",
		"/settings",
		"/alice/site/settings",
		"/api/v1/me",
		"/alice?go-get=1",
	} {
		w := prefetchGet(h, path)
		if w.Code != http.StatusNoContent {
			t.Errorf("%s prefetch: status %d (Location %q), want 204", path, w.Code, w.Header().Get("Location"))
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s prefetch: Cache-Control = %q, want no-store", path, got)
		}
		if c := w.Header().Values("Set-Cookie"); len(c) != 0 {
			t.Errorf("%s prefetch set cookies %q", path, c)
		}
	}
}

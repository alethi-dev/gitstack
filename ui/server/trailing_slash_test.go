package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestTrailingSlashRedirect(t *testing.T) {
	t.Parallel()
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	r := chi.NewRouter()
	r.Get("/{ns}", ok)
	r.Get("/{ns}/{name}", ok)
	r.Get("/{ns}/{name}/tree/{rev}/*", ok)
	r.Post("/{ns}/{name}/settings/policy", ok)
	r.Route("/api", func(r chi.Router) { r.Get("/repos", ok) })
	// Set on an inline router, as RegisterRoutes does, with a route added
	// after it.
	inline := r.With(func(next http.Handler) http.Handler { return next })
	inline.NotFound(trailingSlashRedirect(r, http.NotFound))
	inline.Get("/settings", ok)

	tests := []struct {
		name, method, path string
		wantStatus         int
		wantLocation       string
	}{
		{"namespace", http.MethodGet, "/alice/", http.StatusMovedPermanently, "/alice"},
		{"repo", http.MethodGet, "/alice/web/", http.StatusMovedPermanently, "/alice/web"},
		{"several slashes", http.MethodGet, "/alice///", http.StatusMovedPermanently, "/alice"},
		{"keeps query", http.MethodGet, "/alice/?tab=reviews", http.StatusMovedPermanently, "/alice?tab=reviews"},
		{"head", http.MethodHead, "/alice/", http.StatusMovedPermanently, "/alice"},
		{"route added later", http.MethodGet, "/settings/", http.StatusMovedPermanently, "/settings"},
		{"subrouter", http.MethodGet, "/api/repos/", http.StatusMovedPermanently, "/api/repos"},
		{"keeps escapes", http.MethodGet, "/al%20ice/", http.StatusMovedPermanently, "/al%20ice"},

		{"tree wildcard matches as is", http.MethodGet, "/alice/web/tree/main/", http.StatusOK, ""},
		{"exact route", http.MethodGet, "/alice", http.StatusOK, ""},
		{"no route without the slash", http.MethodGet, "/alice/web/nope/", http.StatusNotFound, ""},
		{"no route at all", http.MethodGet, "/alice/web/nope", http.StatusNotFound, ""},
		{"post is not redirected", http.MethodPost, "/alice/web/settings/policy/", http.StatusNotFound, ""},
		{"protocol-relative", http.MethodGet, "//evil.com/", http.StatusNotFound, ""},
		{"protocol-relative path", http.MethodGet, "//evil.com/x/", http.StatusNotFound, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
			if rec.Code != tt.wantStatus {
				t.Fatalf("%s %s: status %d, want %d", tt.method, tt.path, rec.Code, tt.wantStatus)
			}
			if got := rec.Header().Get("Location"); got != tt.wantLocation {
				t.Errorf("%s %s: Location %q, want %q", tt.method, tt.path, got, tt.wantLocation)
			}
		})
	}
}

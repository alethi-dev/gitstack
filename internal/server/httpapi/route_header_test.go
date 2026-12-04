package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestRouteHeaderNamesPatternOnHtmxResponses(t *testing.T) {
	t.Parallel()
	r := chi.NewRouter()
	r.Use(routeHeader)
	r.Route("/{ns}/{repo}", func(r chi.Router) {
		r.Get("/reviews/{id}", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("ok")) // implicit 200: the header still lands
		})
	})

	cases := []struct {
		name string
		hx   bool
		want string
	}{
		{"htmx request", true, "/{ns}/{repo}/reviews/{id}"},
		{"full page load", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/acme/web/reviews/R12", nil)
			if tc.hx {
				req.Header.Set("HX-Request", "true")
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if got := rec.Header().Get("X-GS-Route"); got != tc.want {
				t.Errorf("X-GS-Route = %q, want %q", got, tc.want)
			}
		})
	}
}

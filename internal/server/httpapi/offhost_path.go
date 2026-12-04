package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/nextpath"
)

// refuseOffHostPaths answers the router's 404 to a request whose path has
// an empty first segment: it starts with "//" or "/\" (a browser reads "\"
// as "/"), once the tabs and newlines a browser drops from a URL are
// removed. No route serves such a path, but a route that matches
// "/{ns}/..." with an empty ns and redirects within the repo would build a
// Location starting "//", which a browser follows to another host.
// Refusing them here, once, keeps every such redirect on this host. gs,
// git and the API clients never send one: they join the server URL and
// the path with one slash.
func (s *Server) refuseOffHostPaths(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offHostPath(r.URL.Path) {
			notFound(s.router).ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// notFound is the router's 404 handler: the site's page once the UI's
// routes set it, else the plain one.
func notFound(r chi.Router) http.Handler {
	if m, ok := r.(interface{ NotFoundHandler() http.HandlerFunc }); ok {
		return m.NotFoundHandler()
	}
	return http.NotFoundHandler()
}

// offHostPath reports whether a browser would read the path p, used as a
// redirect target, as a URL on another host.
func offHostPath(p string) bool {
	return nextpath.OffHost(p)
}

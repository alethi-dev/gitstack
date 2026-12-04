package server

import (
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/ui/views"
)

// notFoundPathMax caps how much of the request path the 404 page echoes
// back, so a garbage URL cannot bloat the terminal block.
const notFoundPathMax = 120

// renderNotFound is the styled replacement for http.NotFound on
// browser-facing page routes: it writes a 404 status with the full
// not-found page. It stamps the signed-in flag itself (rather than relying
// on the page wrapper) because some callers, like the router-level
// fallback's plain-404 sibling paths, are not wrapped in s.page.
func (s *Server) renderNotFound(w http.ResponseWriter, r *http.Request) {
	u, _, signedIn := s.currentUser(r)
	ctx := s.withAdminNav(views.WithSignedIn(r.Context(), signedIn), u, r.URL.Path)
	ctx = views.WithLoginNext(ctx, r.URL.RequestURI())
	path := r.URL.Path
	if len(path) > notFoundPathMax {
		path = strings.ToValidUTF8(path[:notFoundPathMax], "") + "..."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_ = views.NotFound(views.NotFoundData{Path: path}).Render(ctx, w)
}

// handleNotFound is the router-level fallback for paths no route claims.
// chi propagates it into subrouters mounted before it is set (including
// /api/v1 and the git transport tree), so it only renders HTML when the
// client says it wants HTML; git, API, and script clients keep the
// plain-text 404 they can parse.
func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.NotFound(w, r)
		return
	}
	s.renderNotFound(w, r)
}

package server

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/demoseed"
)

// frameAncestorsSelf relaxes the framing directive on the wrapped page routes
// (the branch view and the review view) from the global default of frame-ancestors 'none'
// (set by the httpapi security-header middleware) to 'self': same-origin
// embedding stays possible, other origins still cannot frame them
// (clickjacking protection).
//
// It amends the existing Content-Security-Policy value rather than setting the
// header outright, so the rest of the global policy (script-src nonce et al.)
// survives. The header is adjusted before the wrapped handler runs, so it is
// present even if the handler writes a non-200 status.
func (s *Server) frameAncestorsSelf(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		allowFramingSelf(w.Header())
		next(w, r)
	}
}

// allowFramingSelf amends the response's frame-ancestors to 'self'.
func allowFramingSelf(h http.Header) {
	if cur := h.Get("Content-Security-Policy"); strings.Contains(cur, "frame-ancestors 'none'") {
		h.Set("Content-Security-Policy", strings.Replace(cur, "frame-ancestors 'none'", "frame-ancestors 'self'", 1))
	} else {
		h.Set("Content-Security-Policy", "frame-ancestors 'self'")
	}
}

// demoFrameable relaxes frame-ancestors to 'self' on the wrapped route when
// it serves the demo repo, so the homepage can show the live demo in a frame
// and its tour can walk between the repo's pages: wrapped are the repo home,
// the tree and the blob pages, read-only pages a visitor sees signed out
// (the review and branch views allow same-origin framing for every repo,
// frameAncestorsSelf). Every other repo, and every other page of the demo
// (settings, admin, history), keeps the global 'none'.
func (s *Server) demoFrameable(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if demoseed.IsDemo(chi.URLParam(r, "ns"), chi.URLParam(r, "name")) {
			allowFramingSelf(w.Header())
		}
		next(w, r)
	}
}

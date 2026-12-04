package server

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

// trailingSlashRedirect wraps the router's not-found handler. A GET or
// HEAD for a path with a trailing slash that matches no route ("/alice/")
// is sent with a 301 to the same path without it ("/alice") when that path
// does match a route. Every route is registered without a trailing slash,
// and chi matches paths exactly, so without this a pasted or hand-typed
// "/alice/" is a 404. Anything else goes to notFound.
//
// It runs only after routing found nothing, so a route that matches the
// slashed path itself (the tree and blob wildcards) is never redirected.
// Other methods are not redirected: a redirected POST would lose its body.
func trailingSlashRedirect(routes chi.Routes, notFound http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if target, ok := trailingSlashTarget(routes, r); ok {
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}
		notFound(w, r)
	}
}

// trailingSlashTarget returns where trailingSlashRedirect sends r, and
// whether it does.
func trailingSlashTarget(routes chi.Routes, r *http.Request) (string, bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return "", false
	}
	// Match the path the way chi routed it: the escaped form when the
	// request has one, so "/a%2Fb/" is tried as "/a%2Fb", not "/a/b".
	path := r.URL.RawPath
	if path == "" {
		path = r.URL.Path
	}
	if len(path) < 2 || !strings.HasSuffix(path, "/") {
		return "", false
	}
	trimmed := strings.TrimRight(path, "/")
	// "//evil.com/" trims to "//evil.com", which a browser reads as another
	// host, and an empty first segment matches /{ns}/{name}. Never redirect
	// to anything but a single-slash path on this host.
	if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.Contains(trimmed, `\`) {
		return "", false
	}
	if !routes.Match(chi.NewRouteContext(), http.MethodGet, trimmed) {
		return "", false
	}
	target := strings.TrimRight(r.URL.EscapedPath(), "/")
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	return target, true
}

// handleTreeRootRedirect redirects /tree/{rev} to the tree root's URL,
// /tree/{rev}/ (treePathHref), which would otherwise be a 404. The path
// stays escaped, so a rev like "feature%2Fx" keeps its encoded slash. An
// empty namespace ("//x/tree/main") is a 404: the redirect would start
// "//", which a browser reads as another host.
func (s *Server) handleTreeRootRedirect(w http.ResponseWriter, r *http.Request) {
	target := r.URL.EscapedPath() + "/"
	if strings.HasPrefix(target, "//") {
		s.renderNotFound(w, r)
		return
	}
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

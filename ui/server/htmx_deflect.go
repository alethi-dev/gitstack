package server

import (
	"net/http"
	"strings"
)

// DeflectHTMX keeps an endpoint that serves stored bytes as they are (a
// raw file, a screenshot, a git ref advertisement) out of htmx's swap
// path. htmx swaps an answer into the page as markup whatever its
// Content-Type, so an htmx request (HX-Request: true) for such bytes,
// say from a boosted link, gets no bytes: it gets HX-Redirect to the same
// URL, which htmx follows as a full navigation, and the browser then
// shows the bytes under their own type. DeflectHTMX reports whether it
// answered; the handler stops when it did. Every answer varies on
// HX-Request, so a cache never hands the bytes to an htmx request.
func DeflectHTMX(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Add("Vary", "HX-Request")
	if !isHTMX(r) {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	// The request's own path and query, so the navigation stays on this
	// site; a path that a browser would read as another host gets none.
	to := r.URL.RequestURI()
	if !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.HasPrefix(to, `/\`) {
		http.Error(w, "not a page", http.StatusBadRequest)
		return true
	}
	w.Header().Set("HX-Redirect", to)
	w.WriteHeader(http.StatusNoContent)
	return true
}

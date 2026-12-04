package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// routeHeader names the matched chi route pattern (/{ns}/{repo}/reviews/{id},
// never the raw path) in an X-GS-Route header on htmx responses, so the
// browser's analytics can group navigations and fragment loads by page
// (ui/widgets/analytics/timing.ts). Full page loads carry the same pattern in
// the posthog-route meta tag instead, since a document can't read its own
// response headers. The pattern is only complete once routing has run, so the
// header is stamped when the handler starts writing.
func routeHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rctx := chi.RouteContext(r.Context())
		if rctx == nil || r.Header.Get("HX-Request") != "true" {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(&routeWriter{ResponseWriter: w, rctx: rctx}, r)
	})
}

type routeWriter struct {
	http.ResponseWriter
	rctx    *chi.Context
	stamped bool
}

func (w *routeWriter) stamp() {
	if w.stamped {
		return
	}
	w.stamped = true
	if p := w.rctx.RoutePattern(); p != "" {
		w.Header().Set("X-GS-Route", p)
	}
}

func (w *routeWriter) WriteHeader(code int) {
	w.stamp()
	w.ResponseWriter.WriteHeader(code)
}

func (w *routeWriter) Write(b []byte) (int, error) {
	w.stamp()
	return w.ResponseWriter.Write(b)
}

// Flush forwards to the underlying writer so SSE handlers keep working
// through the wrap (same reason as statusRecorder.Flush).
func (w *routeWriter) Flush() {
	w.stamp()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *routeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

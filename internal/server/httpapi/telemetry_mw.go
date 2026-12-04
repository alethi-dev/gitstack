package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/server/telemetry"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/tally"
)

// WithTelemetry wires the OpenTelemetry client used by telemetryMW and the
// deep-span instrumentation. Nil-safe: when never called (tests, telemetry
// disabled) the middleware is a transparent pass-through.
func (s *Server) WithTelemetry(t *telemetry.Telemetry) { s.tel = t }

// telemetryMW starts a server span per request and records the request-
// duration histogram, both tagged by the matched chi route pattern (never the
// raw path — that keeps metric cardinality bounded and, because redactedPath's
// secret segments like /invite/<token> are not part of a route template, keeps
// tokens out of telemetry). It sits first in the r.Use chain so the span wraps
// auth/CSRF/security middleware. No-op when telemetry is disabled.
//
// It also starts the request's memo of app lookups (reqmemo), telemetry
// or not, so everything after it reads the user, the repo and the plan
// once. An event stream gets none: it lives as long as the page that
// opened it.
func (s *Server) telemetryMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isEventStream(r) {
			r = r.WithContext(reqmemo.With(r.Context()))
		}
		if !s.tel.Enabled() {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		ctx, span := s.tel.Tracer().Start(r.Context(), r.Method) // renamed after routing
		defer span.End()
		ctx, totals := tally.With(ctx)

		rctx := chi.RouteContext(r.Context()) // chi injected this before user middleware
		rw := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, r.WithContext(ctx))

		route := "unmatched"
		if rctx != nil && rctx.RoutePattern() != "" {
			route = rctx.RoutePattern()
		}
		span.SetName(r.Method + " " + route)
		span.SetAttributes(
			attribute.String("http.request.method", r.Method),
			attribute.String("http.route", route),
			attribute.Int("http.response.status_code", rw.status),
		)
		span.SetAttributes(tracing.TotalsAttributes(totals)...)
		if rw.status >= 500 {
			span.SetStatus(codes.Error, http.StatusText(rw.status))
		}
		s.tel.RecordServerRequest(ctx, route, r.Method, rw.status, time.Since(start).Seconds())
	})
}

// isEventStream reports whether r opens a server-sent event stream: the
// EventSource the pages open asks for text/event-stream.
func isEventStream(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

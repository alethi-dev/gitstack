// Package tracing starts child spans from anywhere in the server, with no
// *telemetry.Telemetry handle: it uses the global tracer provider that
// telemetry.New installs, and is a no-op until then (tests, telemetry off).
//
// A span is recorded only under a parent span that is itself recording. So
// an unsampled request adds no children, and work outside a request (jobs,
// reconcile, the gc scan) adds no root spans, which would otherwise mix
// into the per-request latency queries over root spans. Root is the
// exception, for background work traced on purpose.
package tracing

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/alethi-dev/gitstack/internal/tally"
)

// tracerName names the instrumentation scope of every span started here.
const tracerName = "github.com/alethi-dev/gitstack/internal/server/tracing"

// Start starts a child span named name under ctx's span and returns the
// context carrying it and the func that ends it. Without a recording parent
// it returns ctx unchanged and a no-op.
func Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, func()) {
	if !trace.SpanFromContext(ctx).IsRecording() {
		return ctx, func() {}
	}
	ctx, span := otel.Tracer(tracerName).Start(ctx, name, trace.WithAttributes(attrs...))
	return ctx, func() { span.End() }
}

// Root starts a root span named name, a new trace whatever ctx carries,
// for background work worth tracing on its own: the storage jobs, so
// their bucket calls export from production. The sampler decides whether
// it records, and Start's children nest under it. A recording root has
// totals of its own, which it carries as attributes when it ends, as a
// request span does (gs.bucket.count, gs.pg.count, ...). It is an
// internal span with no HTTP status, so the per-request queries over root
// spans, which filter on one, leave it out.
func Root(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, func()) {
	ctx, span := otel.Tracer(tracerName).Start(ctx, name, trace.WithNewRoot(), trace.WithAttributes(attrs...))
	if !span.IsRecording() {
		return ctx, func() { span.End() }
	}
	ctx, totals := tally.With(ctx)
	return ctx, func() {
		span.SetAttributes(TotalsAttributes(totals)...)
		span.End()
	}
}

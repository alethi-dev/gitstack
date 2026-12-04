package tracing

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/alethi-dev/gitstack/internal/tally"
)

// Traceparent is ctx's span as a W3C traceparent value, for work another
// process hands back to this server (a push's git hooks); "" when the span
// is not recording.
func Traceparent(ctx context.Context) string {
	if !trace.SpanFromContext(ctx).IsRecording() {
		return ""
	}
	c := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, c)
	return c["traceparent"]
}

// StartRemote starts a span named name under the span traceparent names
// (Traceparent, passed through another process), with request totals of
// its own that it carries as attributes when it ends. Without a sampled
// parent it returns ctx unchanged and a no-op, as Start does.
func StartRemote(ctx context.Context, traceparent, name string, attrs ...attribute.KeyValue) (context.Context, func()) {
	if traceparent == "" {
		return ctx, func() {}
	}
	pctx := propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": traceparent})
	if sc := trace.SpanContextFromContext(pctx); !sc.IsValid() || !sc.IsSampled() {
		return ctx, func() {}
	}
	ctx, span := otel.Tracer(tracerName).Start(pctx, name, trace.WithAttributes(attrs...))
	ctx, totals := tally.With(ctx)
	return ctx, func() {
		span.SetAttributes(TotalsAttributes(totals)...)
		span.End()
	}
}

// Origin is the span and the request totals of the operation that began
// some work, for the parts of that work another context runs: the
// storage core's commit step, which git's hook asks for on a connection
// of its own, counts in the push or land that holds the write, under its
// span.
type Origin struct {
	span   trace.Span
	totals *tally.Totals
}

// OriginOf is ctx's span and totals.
func OriginOf(ctx context.Context) Origin {
	return Origin{span: trace.SpanFromContext(ctx), totals: tally.From(ctx)}
}

// Into returns ctx under o's span, counting into o's totals. A span that
// has ended no longer records, so work after its operation ended adds no
// spans.
func (o Origin) Into(ctx context.Context) context.Context {
	if o.span != nil {
		ctx = trace.ContextWithSpan(ctx, o.span)
	}
	return tally.Into(ctx, o.totals)
}

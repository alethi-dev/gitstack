package tracing

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alethi-dev/gitstack/internal/tally"
)

func TestStartRecordsOnlyUnderARecordingParent(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	// No parent: nothing recorded, ctx unchanged.
	ctx := context.Background()
	got, end := Start(ctx, "orphan")
	end()
	if got != ctx {
		t.Fatal("Start without a parent returned a new context")
	}

	parentCtx, parent := tp.Tracer("test").Start(ctx, "request")
	childCtx, endChild := Start(parentCtx, "child")
	_, endGrandchild := Start(childCtx, "grandchild")
	endGrandchild()
	endChild()
	parent.End()

	spans := rec.Ended()
	if len(spans) != 3 {
		t.Fatalf("recorded %d spans, want 3 (grandchild, child, request)", len(spans))
	}
	grandchild, child := spans[0], spans[1]
	if grandchild.Name() != "grandchild" || child.Name() != "child" {
		t.Fatalf("span names = %q, %q", grandchild.Name(), child.Name())
	}
	if grandchild.Parent().SpanID() != child.SpanContext().SpanID() {
		t.Fatal("grandchild is not nested under child")
	}
	if child.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Fatal("child is not nested under the request span")
	}
}

func TestStartRemoteContinuesTheTrace(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	if tpv := Traceparent(context.Background()); tpv != "" {
		t.Fatalf("Traceparent without a span = %q, want empty", tpv)
	}
	_, end := StartRemote(context.Background(), "", "hook") // no parent: a no-op
	end()

	reqCtx, req := tp.Tracer("test").Start(context.Background(), "request")
	tpv := Traceparent(reqCtx)
	if tpv == "" {
		t.Fatal("Traceparent of a recording span is empty")
	}
	// The hook runs in another process and reaches the server on a fresh
	// context: only the traceparent links it.
	hookCtx, endHook := StartRemote(context.Background(), tpv, "hook.pre_receive")
	tally.Add(hookCtx, tally.Postgres, 0)
	endHook()
	req.End()

	spans := rec.Ended()
	if len(spans) != 2 || spans[0].Name() != "hook.pre_receive" {
		t.Fatalf("recorded %v, want the hook span then the request", spans)
	}
	hook := spans[0]
	if hook.Parent().SpanID() != req.SpanContext().SpanID() || hook.SpanContext().TraceID() != req.SpanContext().TraceID() {
		t.Fatal("the hook span is not under the request span")
	}
	var pg int64 = -1
	for _, kv := range hook.Attributes() {
		if kv.Key == "gs.pg.count" {
			pg = kv.Value.AsInt64()
		}
	}
	if pg != 1 {
		t.Fatalf("hook span gs.pg.count = %d, want 1", pg)
	}
}

// Root starts a new trace even under a request's span, and Start's
// children nest under it.
func TestRootStartsATraceOfItsOwn(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	reqCtx, req := tp.Tracer("test").Start(context.Background(), "request")
	rootCtx, endRoot := Root(reqCtx, "job.copy")
	_, endChild := Start(rootCtx, "bucket.put")
	endChild()
	endRoot()
	req.End()

	spans := rec.Ended()
	if len(spans) != 3 {
		t.Fatalf("recorded %d spans, want 3", len(spans))
	}
	child, root := spans[0], spans[1]
	if root.Name() != "job.copy" || root.Parent().IsValid() {
		t.Fatalf("root %q has parent %v; want job.copy with none", root.Name(), root.Parent())
	}
	if root.SpanContext().TraceID() == req.SpanContext().TraceID() {
		t.Fatal("the root span joined the request's trace")
	}
	if child.Parent().SpanID() != root.SpanContext().SpanID() {
		t.Fatal("the child is not under the root span")
	}
}

// A recording root counts what runs under it, apart from the request
// that started it, and carries the totals when it ends; one the sampler
// drops starts no totals.
func TestRootCarriesItsOwnTotals(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	reqCtx, reqTotals := tally.With(context.Background())
	rootCtx, endRoot := Root(reqCtx, "job.copy")
	tally.Add(rootCtx, tally.Bucket, time.Millisecond)
	tally.Add(rootCtx, tally.Bucket, time.Millisecond)
	endRoot()
	if n := reqTotals.Count(tally.Bucket); n != 0 {
		t.Fatalf("the request counted %d bucket calls of the root's, want 0", n)
	}
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("recorded %d spans, want 1", len(spans))
	}
	var bucket int64 = -1
	for _, kv := range spans[0].Attributes() {
		if kv.Key == "gs.bucket.count" {
			bucket = kv.Value.AsInt64()
		}
	}
	if bucket != 2 {
		t.Fatalf("gs.bucket.count = %d, want 2", bucket)
	}

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())))
	dropped, endDropped := Root(context.Background(), "job.copy")
	defer endDropped()
	if tally.From(dropped) != nil {
		t.Fatal("a root the sampler dropped started totals")
	}
}

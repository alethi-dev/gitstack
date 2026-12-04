package objstore

import (
	"context"
	"io"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/tally"
)

// Every call through a Counted store counts once in the request's
// totals, failed ones too, and wrapping twice counts once.
func TestCountedCountsEachCall(t *testing.T) {
	dir, err := NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := Counted(Counted(dir))
	ctx, totals := tally.With(context.Background())
	body := []byte("pack bytes")
	if err := s.Put(ctx, "r/a.pack", strings.NewReader(string(body)), int64(len(body)), SumOf(body)); err != nil {
		t.Fatal(err)
	}
	rc, err := s.Get(ctx, "r/a.pack")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(rc); string(b) != string(body) {
		t.Fatalf("Get read %q", b)
	}
	rc.Close()
	rc, err = s.GetRange(ctx, "r/a.pack", 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if err := s.List(ctx, "r/", func(Object) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.First(ctx, "r/"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "r/missing.pack"); err == nil {
		t.Fatal("Get of a missing key succeeded")
	}
	if err := s.Delete(ctx, "r/a.pack"); err != nil {
		t.Fatal(err)
	}
	if got := totals.Count(tally.Bucket); got != 7 {
		t.Fatalf("counted %d bucket calls, want 7", got)
	}
	// Without a request nothing counts, and nothing fails.
	if err := s.Delete(context.Background(), "r/a.pack"); err != nil {
		t.Fatal(err)
	}
}

// Under a span, each call has its own, and a put's carries its size.
func TestCountedSpansCarryAPutsSize(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	dir, err := NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, end := tracing.Root(context.Background(), "job")
	body := []byte("pack bytes")
	if err := Counted(dir).Put(ctx, "r/a.pack", strings.NewReader(string(body)), int64(len(body)), SumOf(body)); err != nil {
		t.Fatal(err)
	}
	end()
	spans := rec.Ended()
	if len(spans) != 2 || spans[0].Name() != "bucket.put" {
		t.Fatalf("spans %v, want bucket.put then job", spans)
	}
	for _, a := range spans[0].Attributes() {
		if a.Key == "size" && a.Value.AsInt64() == int64(len(body)) {
			return
		}
	}
	t.Fatalf("bucket.put attributes %v, want size %d", spans[0].Attributes(), len(body))
}

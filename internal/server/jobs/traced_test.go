package jobs

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alethi-dev/gitstack/internal/tally"
)

// record installs a tracer provider that records every span, for the
// test's length.
func record(t *testing.T) *tracetest.SpanRecorder {
	rec := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return rec
}

// A traced job's pass runs under a root span named after the job, which
// carries what the pass counted.
func TestTracedRunsEachPassUnderARootSpan(t *testing.T) {
	rec := record(t)
	done := make(chan struct{})
	l := NewLocal()
	l.Start(t.Context(), Traced(Job{Name: "storage-x", Scope: PerServer, Run: func(ctx context.Context) {
		if name, ok := InJob(ctx); !ok || name != "storage-x" {
			t.Errorf("InJob = %q, %v; want storage-x", name, ok)
		}
		tally.Add(ctx, tally.Bucket, time.Millisecond)
		close(done)
	}}))
	<-done
	var spans []sdktrace.ReadOnlySpan
	deadline := time.Now().Add(wait)
	for len(spans) == 0 && time.Now().Before(deadline) {
		spans = rec.Ended()
		time.Sleep(time.Millisecond)
	}
	if len(spans) != 1 {
		t.Fatalf("recorded %d spans, want 1", len(spans))
	}
	s := spans[0]
	if s.Name() != "job.storage-x" || s.Parent().IsValid() {
		t.Fatalf("span %q with parent %v; want root job.storage-x", s.Name(), s.Parent())
	}
	var bucket int64 = -1
	for _, kv := range s.Attributes() {
		if kv.Key == "gs.bucket.count" {
			bucket = kv.Value.AsInt64()
		}
	}
	if bucket != 1 {
		t.Fatalf("gs.bucket.count = %d, want 1", bucket)
	}
}

// refusing is a Leases another holder always has.
type refusing struct{}

func (refusing) Take(context.Context, string, string, time.Duration) (bool, error) { return false, nil }
func (refusing) Release(context.Context, string, string) error                     { return nil }

// A cluster job's pass that a server skips, for want of the lease, adds
// no span: Traced wraps the job's own Run, inside the lease's.
func TestTracedAddsNoSpanForASkippedPass(t *testing.T) {
	rec := record(t)
	r := NewLeased(NewLocal(), refusing{}, "me")
	r.every = time.Millisecond
	ran := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(t.Context())
	r.Start(ctx, Traced(Job{Name: "storage-y", Scope: Cluster, Interval: time.Millisecond, Immediate: true,
		Run: func(context.Context) { ran <- struct{}{} }}))
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-ran:
		t.Fatal("the pass ran without the lease")
	default:
	}
	if spans := rec.Ended(); len(spans) != 0 {
		t.Fatalf("recorded %d spans for skipped passes, want 0", len(spans))
	}
}

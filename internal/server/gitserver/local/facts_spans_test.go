package local

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// TestRepoFactsStepSpans pins the facts trace: a computed repo gets a
// facts.compute span under gitserver.RepoFacts, naming the repo, with a
// facts.<step> child per read, so a slow dashboard reads as which repo
// waited on which step. An unchanged repo stops at the fingerprint and
// gets no span of its own.
func TestRepoFactsStepSpans(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	s, _, _ := newReviewFixture(t)
	ctx, req := tp.Tracer("test").Start(context.Background(), "request")
	got, err := s.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: fixtureRepo, BaseBranch: "main"}})
	req.End()
	if err != nil || got[0].Err != nil {
		t.Fatal(err, got[0].Err)
	}

	byName := spansByName(rec.Ended())
	facts, compute := one(t, byName, "gitserver.RepoFacts"), one(t, byName, "facts.compute")
	if facts == nil || compute == nil {
		return
	}
	if compute.Parent().SpanID() != facts.SpanContext().SpanID() {
		t.Error("facts.compute is not under gitserver.RepoFacts")
	}
	attrs := attrMap(compute.Attributes())
	if attrs["repo"] != attribute.StringValue(fixtureRepo.String()) || attrs["open_reviews"] != attribute.IntValue(3) {
		t.Errorf("facts.compute attrs = %v", attrs)
	}
	if attrs["refs"].AsInt64() <= attrs["gitstack_refs"].AsInt64() || attrs["gitstack_refs"].AsInt64() == 0 {
		t.Errorf("facts.compute ref counts = %v", attrs)
	}
	under := func(step string, parent sdktrace.ReadOnlySpan) {
		t.Helper()
		if sp := one(t, byName, step); sp != nil && parent != nil && sp.Parent().SpanID() != parent.SpanContext().SpanID() {
			t.Errorf("%s is not under %s", step, parent.Name())
		}
	}
	for _, step := range []string{
		"facts.last_push", "facts.blobs", "facts.uncovered", "facts.landing",
	} {
		under(step, compute)
	}
	// The open records and descriptions of every repo computed are read
	// for the whole batch, before any repo's compute.
	under("facts.prefetch", facts)
	landing := one(t, byName, "facts.landing")
	for _, step := range []string{"facts.config", "facts.touches_config"} {
		under(step, landing)
	}
	if u := one(t, byName, "facts.uncovered"); u != nil && attrMap(u.Attributes())["rev_lists"].AsInt64() == 0 {
		t.Error("uncovered span counted no rev-lists for a stack with uncovered commits")
	}

	rec.Reset()
	ctx, req = tp.Tracer("test").Start(context.Background(), "request")
	_, _ = s.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: fixtureRepo, Fingerprint: got[0].Fingerprint, BaseBranch: "main"}})
	req.End()
	byName = spansByName(rec.Ended())
	if facts := one(t, byName, "gitserver.RepoFacts"); facts != nil && attrMap(facts.Attributes())["unchanged"] != attribute.IntValue(1) {
		t.Error("unchanged repo not counted unchanged")
	}
	if n := len(byName["facts.compute"]) + len(byName["facts.open_reviews"]); n != 0 {
		t.Errorf("unchanged repo computed facts (%d spans)", n)
	}
}

func spansByName(spans []sdktrace.ReadOnlySpan) map[string][]sdktrace.ReadOnlySpan {
	byName := map[string][]sdktrace.ReadOnlySpan{}
	for _, sp := range spans {
		byName[sp.Name()] = append(byName[sp.Name()], sp)
	}
	return byName
}

func one(t *testing.T, byName map[string][]sdktrace.ReadOnlySpan, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	if len(byName[name]) != 1 {
		t.Errorf("%d %s spans, want 1", len(byName[name]), name)
		return nil
	}
	return byName[name][0]
}

func attrMap(kvs []attribute.KeyValue) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, kv := range kvs {
		m[kv.Key] = kv.Value
	}
	return m
}

package httpapi

import (
	"context"
	"slices"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Each repo a reconcile pass syncs gets a trace of its own: a root span
// named after the job and carrying the repo, so the repo's GitHub calls
// nest under it instead of each becoming a root of its own.
func TestReconcileOnceTracesEachRepo(t *testing.T) {
	defer noReconcileJitter(t)()
	old := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = old }()

	rec := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	s := &Server{
		repos: listOnlyRepos{repos: []registry.Repo{
			linkedRepo("acme", "one", 100), linkedRepo("acme", "two", 200),
		}},
		ghPoller: githubinbound.NewPoller(&recordingProvider{}, nopInboundStore{}),
	}
	s.reconcileOnce(context.Background())

	var repos []string
	traces := map[string]bool{}
	for _, sp := range rec.Ended() {
		if sp.Name() != "job.github-reconcile-poll" {
			continue
		}
		if sp.Parent().IsValid() {
			t.Fatalf("span %q has a parent; want a root", sp.Name())
		}
		traces[sp.SpanContext().TraceID().String()] = true
		for _, kv := range sp.Attributes() {
			if kv.Key == "repo" {
				repos = append(repos, kv.Value.AsString())
			}
		}
	}
	slices.Sort(repos)
	if !slices.Equal(repos, []string{"acme/one", "acme/two"}) || len(traces) != 2 {
		t.Fatalf("repo spans = %v in %d traces; want acme/one and acme/two in 2", repos, len(traces))
	}
}

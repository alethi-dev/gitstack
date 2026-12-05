package server

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestRepoHomeStepSpansHoldTheirGitReads pins the repo home's trace: each
// step is a repohome.<step> span under the request span, and the git side's
// spans sit under the step that made them, so a slow load reads as which
// step waited on which git read.
func TestRepoHomeStepSpansHoldTheirGitReads(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	s, fx, root := characterizeServer(t)
	s.opts.Git = local.New(root)
	ns, name := fx.Rec.Namespace, fx.Rec.Name
	ctx, req := tp.Tracer("test").Start(context.Background(), "request")
	agg, err := LoadOpenReviewsByBranch(ctx, s.reviews(), repotest.RepoID(ns, name))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadRepoHomeData(ctx, s.opts.Git, repotest.RepoID(ns, name), "private", "csrf", "", "", "main", agg,
		s.loadRepoHomeReviews(ctx, &fx.Rec, agg)); err != nil {
		t.Fatal(err)
	}
	req.End()

	byName := map[string][]sdktrace.ReadOnlySpan{}
	for _, sp := range rec.Ended() {
		byName[sp.Name()] = append(byName[sp.Name()], sp)
	}
	for _, step := range []string{"repohome.facts", "repohome.approvals", "repohome.refs", "repohome.branch_tips", "repohome.reviewable", "repohome.readme", "repohome.license"} {
		spans := byName[step]
		if len(spans) != 1 {
			t.Errorf("%d %s spans, want 1", len(spans), step)
			continue
		}
		if spans[0].Parent().SpanID() != req.SpanContext().SpanID() {
			t.Errorf("%s is not under the request span", step)
		}
	}
	for child, parent := range map[string]string{
		"gitserver.Refs":      "repohome.refs",
		"gitserver.RepoFacts": "repohome.facts",
	} {
		if len(byName[parent]) != 1 {
			t.Errorf("%d %s spans, want 1", len(byName[parent]), parent)
			continue
		}
		under := false
		for _, c := range byName[child] {
			under = under || c.Parent().SpanID() == byName[parent][0].SpanContext().SpanID()
		}
		if !under {
			t.Errorf("no %s span under %s", child, parent)
		}
	}
}

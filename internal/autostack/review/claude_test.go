package review

import (
	"context"
	"strings"
	"testing"
)

func TestClaudeReviewerParsesFindings(t *testing.T) {
	reply := "Here you go:\n```json\n" +
		`{"findings":[{"file":"a.go","line":12,"category":"bug","kind":"autofix","message":"check err","patch":"--- a/a.go\n+++ b/a.go\n"},` +
		`{"file":"b.go","line":3,"category":"intent","kind":"flag","message":"assumed 5/min?"}]}` +
		"\n```\n"
	r := ClaudeReviewer{run: func(_ context.Context, _ string) (string, error) { return reply, nil }}
	got, err := r.Review(context.Background(), EntryContext{Index: 1, Diff: "x"})
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 findings, got %d: %+v", len(got), got)
	}
	if got[0].Kind != AutoFix || got[0].File != "a.go" || !strings.Contains(got[0].Patch, "+++ b/a.go") {
		t.Fatalf("finding 0 wrong: %+v", got[0])
	}
	if got[1].Kind != Flag || got[1].Category != "intent" {
		t.Fatalf("finding 1 wrong: %+v", got[1])
	}
}

func TestClaudeReviewerRetriesThenSucceeds(t *testing.T) {
	calls := 0
	r := ClaudeReviewer{run: func(_ context.Context, _ string) (string, error) {
		calls++
		if calls == 1 {
			return "no json here", nil
		}
		return `{"findings":[{"file":"a.go","kind":"flag","message":"m"}]}`, nil
	}}
	got, err := r.Review(context.Background(), EntryContext{Index: 0})
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if calls != 2 || len(got) != 1 {
		t.Fatalf("calls=%d findings=%d", calls, len(got))
	}
}

func TestClaudeReviewerEmptyFindingsOK(t *testing.T) {
	r := ClaudeReviewer{run: func(_ context.Context, _ string) (string, error) {
		return `{"findings":[]}`, nil
	}}
	got, err := r.Review(context.Background(), EntryContext{Index: 0})
	if err != nil || len(got) != 0 {
		t.Fatalf("want clean empty, got err=%v findings=%+v", err, got)
	}
}

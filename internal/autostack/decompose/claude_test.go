package decompose

import (
	"context"
	"errors"
	"testing"
)

func TestClaudeProposerRetriesOnBadJSON(t *testing.T) {
	calls := 0
	p := ClaudeProposer{run: func(ctx context.Context, prompt string) (string, error) {
		calls++
		if calls == 1 {
			return "sorry, here's the plan: not-json", nil // first reply unparseable
		}
		return `{"units":[{"title":"t","files":["a.go"]}]}`, nil
	}}
	cut, err := p.Propose(context.Background(), ProposeRequest{Changed: []FileChange{{Path: "a.go", Status: Added}}})
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 attempts, got %d", calls)
	}
	if len(cut.Units) != 1 || cut.Units[0].Files[0] != "a.go" {
		t.Fatalf("bad cut: %+v", cut)
	}
}

func TestClaudeProposerGivesUpAfterRetries(t *testing.T) {
	p := ClaudeProposer{run: func(ctx context.Context, prompt string) (string, error) {
		return "never json", nil
	}}
	if _, err := p.Propose(context.Background(), ProposeRequest{}); err == nil {
		t.Fatal("expected error after exhausting retries")
	}
}

func TestClaudeProposerPropagatesRunError(t *testing.T) {
	p := ClaudeProposer{run: func(ctx context.Context, prompt string) (string, error) {
		return "", errors.New("boom")
	}}
	if _, err := p.Propose(context.Background(), ProposeRequest{}); err == nil {
		t.Fatal("expected run error")
	}
}

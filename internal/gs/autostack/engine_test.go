package autostack

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
)

func TestDecomposeBranch(t *testing.T) {
	dir := initRepoWithCommits(t) // adds a.txt then b.txt on feature branch
	base := gitFix(t, dir, "rev-parse", "main")
	head := gitFix(t, dir, "rev-parse", "HEAD")
	// Stub proposer: one unit per file, dependency order a then b.
	stub := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "add a", Files: []string{"a.txt"}},
		{Title: "add b", Files: []string{"b.txt"}},
	}}}
	res, err := decomposeBranch(context.Background(), dir, base, head, "intent", stub, []string{"true"})
	if err != nil {
		t.Fatalf("decomposeBranch: %v", err)
	}
	defer res.cleanup()
	if len(res.cut.Units) != 2 || len(res.stack.Commits) != 2 {
		t.Fatalf("expected 2 units/commits, got %d/%d", len(res.cut.Units), len(res.stack.Commits))
	}
	if !res.unionOK {
		t.Error("union should hold")
	}
}

package autostack

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
)

func TestCreateReviewsAndManifest(t *testing.T) {
	ctx := context.Background()
	dir := initRepoWithCommits(t)
	base := gitFix(t, dir, "rev-parse", "main")
	head := gitFix(t, dir, "rev-parse", "HEAD")
	stub := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "add a", Files: []string{"a.txt"}},
		{Title: "add b", Files: []string{"b.txt"}},
	}}}
	res, err := decomposeBranch(ctx, dir, base, head, "intent", stub, []string{"true"})
	if err != nil {
		t.Fatal(err)
	}
	if err := landInPlace(ctx, dir, "feature/add-rate-limit", res.stack); err != nil {
		t.Fatal(err)
	}
	commits := res.stack.Commits
	res.cleanup()

	sc := &stubClient{}
	m, err := createReviewsAndManifest(ctx, sc, "ns/repo", "feature/add-rate-limit", base, "", res.cut, commits)
	if err != nil {
		t.Fatalf("createReviewsAndManifest: %v", err)
	}
	if len(sc.created) != 2 {
		t.Fatalf("expected 2 reviews created, got %d", len(sc.created))
	}
	// First slice base = merge-base; second slice base = first slice tip.
	if sc.created[0].SliceBaseSHA != base || sc.created[0].SliceTipSHA != commits[0] {
		t.Errorf("slice 0 range wrong: %+v", sc.created[0])
	}
	if sc.created[1].SliceBaseSHA != commits[0] || sc.created[1].SliceTipSHA != commits[1] {
		t.Errorf("slice 1 range wrong: %+v", sc.created[1])
	}
	if sc.created[0].Title != "add a" || sc.created[1].Title != "add b" {
		t.Errorf("titles wrong: %q %q", sc.created[0].Title, sc.created[1].Title)
	}
	// Manifest reflects the allocated IDs + tips, bottom-up.
	if len(m.Reviews) != 2 || m.Reviews[0].ReviewID != "R1" || m.Reviews[1].TipSHA != commits[1] {
		t.Errorf("manifest wrong: %+v", m.Reviews)
	}
	if m.BranchTip != commits[len(commits)-1] {
		t.Errorf("branch tip = %s, want %s", m.BranchTip, commits[len(commits)-1])
	}
}

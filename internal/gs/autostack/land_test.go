package autostack

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
)

func TestLandInPlace(t *testing.T) {
	ctx := context.Background()
	dir := initRepoWithCommits(t)
	base := gitFix(t, dir, "rev-parse", "main")
	head := gitFix(t, dir, "rev-parse", "HEAD")
	origTip := head
	worktreeTree := gitFix(t, dir, "rev-parse", "HEAD^{tree}")

	stub := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "add a", Files: []string{"a.txt"}},
		{Title: "add b", Files: []string{"b.txt"}},
	}}}
	res, err := decomposeBranch(ctx, dir, base, head, "intent", stub, []string{"true"})
	if err != nil {
		t.Fatal(err)
	}
	if err := landInPlace(ctx, dir, "feature/add-rate-limit", res.stack); err != nil {
		t.Fatalf("landInPlace: %v", err)
	}
	res.cleanup()

	// backup ref points at the original tip
	if got := gitFix(t, dir, "rev-parse", "refs/autostack/backup/feature/add-rate-limit"); got != origTip {
		t.Errorf("backup ref = %s, want %s", got, origTip)
	}
	// branch now points at the stack tip (2 commits on base)
	newTip := gitFix(t, dir, "rev-parse", "HEAD")
	if newTip == origTip {
		t.Error("branch was not rewritten")
	}
	if got := gitFix(t, dir, "rev-list", "--count", base+".."+newTip); got != "2" {
		t.Errorf("expected 2 commits above base, got %s", got)
	}
	// working tree unchanged (tree identical to before)
	if got := gitFix(t, dir, "rev-parse", "HEAD^{tree}"); got != worktreeTree {
		t.Errorf("tree changed after land: %s != %s", got, worktreeTree)
	}
	if status := gitFix(t, dir, "status", "--porcelain"); status != "" {
		t.Errorf("working tree dirty after land: %q", status)
	}
}

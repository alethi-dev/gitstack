package server_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
)

func TestLoadOpenReviewsByBranchGroupsAndOrders(t *testing.T) {
	t.Parallel()
	bare := fixtures.RepoTwoBranchesThreeOpen(t)
	agg, err := server.LoadOpenReviewsByBranch(context.Background(), fixtures.ReviewReads(bare), repotest.RepoID("tester", "demo"))
	if err != nil {
		t.Fatalf("LoadOpenReviewsByBranch: %v", err)
	}
	if len(agg.Branches) != 2 {
		t.Fatalf("want 2 branches, got %d", len(agg.Branches))
	}
	if agg.Branches[0].BranchName != "feat-a" {
		t.Fatalf("want feat-a first (alphabetical), got %s", agg.Branches[0].BranchName)
	}
	got := []string{}
	for _, r := range agg.Branches[0].Reviews {
		got = append(got, r.ReviewID)
	}
	if len(got) != 2 || got[0] != "R1" || got[1] != "R2" {
		t.Fatalf("want [R1 R2], got %v", got)
	}
	if agg.Branches[0].Reviews[0].LatestPatchset != 1 {
		t.Fatalf("want LatestPatchset=1, got %d", agg.Branches[0].Reviews[0].LatestPatchset)
	}
	if agg.Branches[0].Reviews[0].StackSize != 2 {
		t.Fatalf("want StackSize=2, got %d", agg.Branches[0].Reviews[0].StackSize)
	}
	_ = store.StatusOpen // import sanity
}

func TestLoadBranchStackBottomUp(t *testing.T) {
	t.Parallel()
	bare := fixtures.RepoBranchStackThreeReviews(t)
	stack, err := server.LoadBranchStack(context.Background(), fixtures.ReviewReads(bare), fixtures.Local(bare), repotest.RepoID("tester", "demo"), "stack")
	if err != nil {
		t.Fatalf("LoadBranchStack: %v", err)
	}
	if !stack.HasManifest {
		t.Fatal("want HasManifest=true")
	}
	if stack.BranchName != "stack" {
		t.Fatalf("BranchName: want stack, got %s", stack.BranchName)
	}
	got := []string{}
	for _, r := range stack.Reviews {
		got = append(got, r.ReviewID)
	}
	want := []string{"R1", "R2", "R3"}
	if len(got) != len(want) {
		t.Fatalf("want %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("at %d want %s got %s", i, want[i], got[i])
		}
	}
	if stack.Reviews[0].StackSize != 3 {
		t.Fatalf("want StackSize=3, got %d", stack.Reviews[0].StackSize)
	}
}

func TestLoadBranchStackReportsUncoveredTipCommits(t *testing.T) {
	t.Parallel()
	bare := fixtures.RepoBranchStackWithUncoveredTip(t)
	stack, err := server.LoadBranchStack(context.Background(), fixtures.ReviewReads(bare), fixtures.Local(bare), repotest.RepoID("tester", "demo"), "stack")
	if err != nil {
		t.Fatalf("LoadBranchStack: %v", err)
	}
	if got := stack.Uncovered.CommitCount; got != 1 {
		t.Fatalf("Uncovered.CommitCount = %d, want 1", got)
	}
	if stack.Uncovered.LatestSubject != "uncovered sandbox tip" {
		t.Fatalf("LatestSubject = %q", stack.Uncovered.LatestSubject)
	}
	if len(stack.Uncovered.ShortSHA) != 7 {
		t.Fatalf("ShortSHA = %q, want 7 chars", stack.Uncovered.ShortSHA)
	}
	if len(stack.Reviews) != 2 || stack.Reviews[1].ReviewID != "R2" {
		t.Fatalf("reviews = %+v, want R1/R2 before uncovered segment", stack.Reviews)
	}
}

func TestLoadBranchStackNoManifestReturnsEmpty(t *testing.T) {
	t.Parallel()
	bare := fixtures.RepoTwoBranchesThreeOpen(t) // has no manifest blob
	stack, err := server.LoadBranchStack(context.Background(), fixtures.ReviewReads(bare), fixtures.Local(bare), repotest.RepoID("tester", "demo"), "feat-a")
	if err != nil {
		t.Fatalf("LoadBranchStack: %v", err)
	}
	if stack.HasManifest {
		t.Fatal("want HasManifest=false")
	}
	if len(stack.Reviews) != 0 {
		t.Fatalf("want 0 reviews, got %d", len(stack.Reviews))
	}
}

func TestLoadBranchStackSurfacesGitFailure(t *testing.T) {
	t.Parallel()
	// A bare path that is not a git repository must surface as an error, not
	// be silently rendered as an empty (no-manifest) stack — those two cases
	// were previously indistinguishable.
	bogus := repotest.Path(repocachetest.Root(t), "tester", "demo")
	if _, err := server.LoadBranchStack(context.Background(), fixtures.ReviewReads(bogus), fixtures.Local(bogus), repotest.RepoID("tester", "demo"), "stack"); err == nil {
		t.Fatal("want error for non-git bare path, got nil")
	}
}

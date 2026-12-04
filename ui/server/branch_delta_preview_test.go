package server

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestPreviewBranchDelta(t *testing.T) {
	t.Parallel()
	bare, _, _ := buildDeltaBare(t)
	got, err := previewBranchDelta(context.Background(), deltaLocal(bare), deltaRepo, "main", "main", "feature")
	if err != nil {
		t.Fatalf("previewBranchDelta: %v", err)
	}
	if got.Problem != "" {
		t.Fatalf("Problem = %q, want none", got.Problem)
	}
	if !got.HasStats || got.Commits != 1 || got.Files != 1 || got.Added != 1 || got.Removed != 0 {
		t.Errorf("stats = %+v, want 1 commit, 1 file, +1 -0", got)
	}
	// The placeholder must match what an empty title becomes on create.
	if got.DefaultTitle != "feature work" {
		t.Errorf("DefaultTitle = %q, want the tip subject %q", got.DefaultTitle, "feature work")
	}
}

func TestPreviewBranchDeltaProblems(t *testing.T) {
	t.Parallel()
	bare, _, featureTip := buildDeltaBare(t)
	gitRun(t, bare, "update-ref", "refs/heads/-x", featureTip)
	ctx := context.Background()
	for _, tc := range []struct {
		name, base, compare, want string
	}{
		{"same branch", "main", "main", "Pick two different branches."},
		{"no commits", "feature", "main", "No commits to review against this base."},
		{"missing branch", "main", "gone", "That branch no longer exists."},
		{"option-shaped name", "main", "-x", "That branch no longer exists."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := previewBranchDelta(ctx, deltaLocal(bare), deltaRepo, "main", tc.base, tc.compare)
			if err != nil {
				t.Fatalf("previewBranchDelta: %v", err)
			}
			if got.Problem != tc.want || got.HasStats {
				t.Errorf("preview = %+v, want Problem %q and no stats", got, tc.want)
			}
		})
	}
}

func TestPreviewBranchDeltaRefusesExistingStack(t *testing.T) {
	t.Parallel()
	bare, _, _ := buildDeltaBare(t)
	ctx := context.Background()
	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID:        "R1",
		Repo:            "alice/site",
		BranchName:      "feature",
		BaseBranch:      "main",
		PositionInStack: 1,
		Status:          store.StatusOpen,
		CreatedAt:       "2026-05-22T00:00:00Z",
		Patchsets: []store.Patchset{{
			Num:          1,
			Kind:         store.PatchsetKindInitial,
			TipSHA:       strings.Repeat("2", 40),
			BranchPushID: "p1",
			CreatedAt:    "2026-05-22T00:00:00Z",
		}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	got, err := previewBranchDelta(ctx, deltaLocal(bare), deltaRepo, "main", "main", "feature")
	if err != nil {
		t.Fatalf("previewBranchDelta: %v", err)
	}
	if !strings.Contains(got.Problem, "already has a stack") {
		t.Errorf("Problem = %q, want the existing-stack refusal", got.Problem)
	}
}

func TestRepoHomeReviewableBranches(t *testing.T) {
	t.Parallel()
	bare, mainTip, featureTip := buildDeltaBare(t)
	// even: points at main, nothing to review. stacked: ahead of main but its
	// manifest lists a review. open: ahead of main with an open review.
	gitRun(t, bare, "update-ref", "refs/heads/even", mainTip)
	gitRun(t, bare, "update-ref", "refs/heads/stacked", featureTip)
	gitRun(t, bare, "update-ref", "refs/heads/open", featureTip)
	branches := []string{"even", "feature", "main", "open", "stacked"}
	git, repo := readsFor(t, bare)

	got := repoHomeReviewableBranches(context.Background(), git, repo, "main", branches,
		map[string]int{"open": 1}, map[string]bool{"stacked": true})
	if len(got) != 1 {
		t.Fatalf("reviewable = %+v, want only feature", got)
	}
	if got[0].Name != "feature" || got[0].CommitCount != 1 || got[0].DefaultTitle != "feature work" || got[0].LastPush == "" {
		t.Errorf("feature row = %+v, want 1 commit, title %q, a last-push label", got[0], "feature work")
	}

	if got := repoHomeReviewableBranches(context.Background(), git, repo, "", branches, nil, nil); got != nil {
		t.Errorf("no default branch: got %+v, want nil", got)
	}
}

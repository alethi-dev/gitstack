package autostack

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestAlreadyStacked(t *testing.T) {
	dir := initRepoWithCommits(t)
	// No manifest yet → not stacked.
	if alreadyStacked(dir, "feature/add-rate-limit") {
		t.Fatal("should not be stacked before any manifest")
	}
	// Write a manifest for the branch → stacked.
	if err := manifest.Save(dir, &manifest.Manifest{
		Branch: "feature/add-rate-limit", BranchTip: gitFix(t, dir, "rev-parse", "HEAD"),
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: gitFix(t, dir, "rev-parse", "HEAD")}},
	}); err != nil {
		t.Fatal(err)
	}
	if !alreadyStacked(dir, "feature/add-rate-limit") {
		t.Fatal("should be stacked after manifest written")
	}
}

func TestResetBranchAbandonsAndRestores(t *testing.T) {
	ctx := context.Background()
	dir := initRepoWithCommits(t)
	branch := "feature/add-rate-limit"
	orig := gitFix(t, dir, "rev-parse", "HEAD")
	// Simulate a prior autostack: a backup ref + a manifest with two reviews.
	gitFix(t, dir, "update-ref", "refs/autostack/backup/"+branch, orig)
	if err := manifest.Save(dir, &manifest.Manifest{
		Branch: branch, BranchTip: orig,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: orig}, {ReviewID: "R2", TipSHA: orig}},
	}); err != nil {
		t.Fatal(err)
	}
	sc := &stubClient{}
	if err := resetBranch(ctx, sc, "ns/repo", dir, branch); err != nil {
		t.Fatalf("resetBranch: %v", err)
	}
	if len(sc.abandoned) != 2 {
		t.Errorf("expected 2 reviews abandoned, got %v", sc.abandoned)
	}
	if got := gitFix(t, dir, "rev-parse", "HEAD"); got != orig {
		t.Errorf("branch not restored to backup: %s != %s", got, orig)
	}
	// Reset must clear the stacked state so the branch is genuinely un-stacked.
	if alreadyStacked(dir, branch) {
		t.Error("branch should not be stacked after reset")
	}
}

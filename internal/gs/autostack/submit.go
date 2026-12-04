package autostack

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// createReviewsAndManifest creates one review per unit (slice i spans
// base_i..commit_i, where base_0 = the branch base and base_i = commit_{i-1})
// and returns the manifest describing the stack. stackBase is the branch the
// stack lands into when it is not the default ("" otherwise). It does not
// write or push.
func createReviewsAndManifest(ctx context.Context, rc ReviewClient, repo, branch, branchBase, stackBase string, cut decompose.Cut, commits []string) (*manifest.Manifest, error) {
	if len(cut.Units) != len(commits) {
		return nil, fmt.Errorf("cut has %d units but stack has %d commits", len(cut.Units), len(commits))
	}
	m := &manifest.Manifest{Branch: branch, BranchTip: commits[len(commits)-1], Base: stackBase}
	prevTip := branchBase
	for i, unit := range cut.Units {
		res, err := rc.CreateReview(ctx, CreateReviewRequest{
			Repo:         repo,
			Branch:       branch,
			Title:        unit.Title,
			MergeKind:    "squash",
			SliceBaseSHA: prevTip,
			SliceTipSHA:  commits[i],
			Base:         stackBase,
		})
		if err != nil {
			return nil, fmt.Errorf("create review %d/%d: %w", i+1, len(cut.Units), err)
		}
		m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: res.ReviewID, TipSHA: commits[i]})
		prevTip = commits[i]
	}
	return m, nil
}

package server

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ErrUnknownReviewDiffBase is a compare base the review patchset does not
// offer (the git side's gitserver.ErrUnknownDiffBase).
var ErrUnknownReviewDiffBase = gitserver.ErrUnknownDiffBase

// ReviewDiffBase is a concrete compare base for a review patchset (the git
// side's gitserver.DiffBase).
type ReviewDiffBase = gitserver.DiffBase

// ResolveReviewDiffTarget resolves the patchset tip and the selected compare
// base for review diff rendering. Empty requestedBase chooses the product
// default: parent review tip when the review is mid-stack, otherwise the
// review's base branch. The git side reads the review and its branch
// manifest itself.
func ResolveReviewDiffTarget(
	ctx context.Context,
	diffs gitserver.Diffs,
	repo gitserver.RepoID,
	reviewID string,
	patchsetNum int,
	requestedBase string,
) (aggregate.PatchsetRef, ReviewDiffBase, []ReviewDiffBase, error) {
	return resolveReviewDiffTarget(ctx, diffs, gitserver.ReviewDiffBaseRequest{
		Repo: repo, ReviewID: reviewID, Patchset: patchsetNum, Base: requestedBase,
	})
}

// ResolveReviewDiffTargetFromAggregate resolves the same compare target as
// ResolveReviewDiffTarget, but hands the git side the review aggregate
// already loaded for the page, so it neither reopens the review store nor
// rereads the branch manifest while rendering the review screen.
func ResolveReviewDiffTargetFromAggregate(
	ctx context.Context,
	diffs gitserver.Diffs,
	repo gitserver.RepoID,
	agg *aggregate.Aggregate,
	patchsetNum int,
	requestedBase string,
) (aggregate.PatchsetRef, ReviewDiffBase, []ReviewDiffBase, error) {
	if agg == nil {
		return aggregate.PatchsetRef{}, ReviewDiffBase{}, nil, aggregate.ErrUnknownReview
	}
	rev := &gitserver.DiffReview{
		BranchName:      agg.BranchName,
		BaseBranch:      agg.BaseBranch,
		Origin:          agg.Origin,
		PositionInStack: agg.PositionInStack,
		LandedBaseSHA:   agg.LandedBaseSHA,
		Manifest:        agg.Manifest,
		Patchsets:       make([]store.Patchset, 0, len(agg.Patchsets)),
	}
	for _, ps := range agg.Patchsets {
		rev.Patchsets = append(rev.Patchsets, store.Patchset{
			Num:         ps.Num,
			Kind:        ps.Kind,
			TipSHA:      ps.TipSHA,
			TipTreeSHA:  ps.TipTreeSHA,
			BaseSHA:     ps.BaseSHA,
			BaseTreeSHA: ps.BaseTreeSHA,
		})
	}
	return resolveReviewDiffTarget(ctx, diffs, gitserver.ReviewDiffBaseRequest{
		Repo: repo, ReviewID: agg.ReviewID, Patchset: patchsetNum, Base: requestedBase, Review: rev,
	})
}

func resolveReviewDiffTarget(ctx context.Context, diffs gitserver.Diffs, req gitserver.ReviewDiffBaseRequest) (aggregate.PatchsetRef, ReviewDiffBase, []ReviewDiffBase, error) {
	t, err := diffs.ReviewDiffBase(ctx, req)
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		return aggregate.PatchsetRef{}, ReviewDiffBase{}, nil, aggregate.ErrUnknownReview
	case errors.Is(err, gitserver.ErrPatchsetNotFound):
		return aggregate.PatchsetRef{}, ReviewDiffBase{}, nil, aggregate.ErrUnknownPatchset
	case err != nil:
		return aggregate.PatchsetRef{}, ReviewDiffBase{}, nil, err
	}
	return aggregate.PatchsetRef{
		BaseSHA:     t.BaseSHA,
		TipSHA:      t.TipSHA,
		BaseTreeSHA: t.BaseTreeSHA,
		TipTreeSHA:  t.TipTreeSHA,
		BaseBranch:  t.BaseBranch,
	}, t.Selected, t.Options, nil
}

// oldSideBase is the diff viewer's OldSideBase: the selected base's commit
// when it is the patchset's default base, the one old-side comments are
// placed on, and "" for any other compare base.
func oldSideBase(b ReviewDiffBase) string {
	if !b.IsDefault {
		return ""
	}
	return b.BaseSHA
}

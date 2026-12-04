package local

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// PatchsetDiff implements gitserver.Diffs.
func (s *Server) PatchsetDiff(ctx context.Context, req gitserver.PatchsetDiffRequest) (gitserver.PatchsetDiff, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.PatchsetDiff", attribute.String("repo", req.Repo.String()))
	defer endSpan()
	return readBare(ctx, s, req.Repo, func(bare string) (gitserver.PatchsetDiff, error) {
		rev := req.Review
		if rev == nil {
			var err error
			if rev, err = loadPatchsetReview(ctx, req.Repo, bare, req.ReviewID); err != nil {
				return gitserver.PatchsetDiff{}, err
			}
		}
		ps, ok := pickPatchset(rev.Patchsets, req.Patchset)
		if !ok {
			return gitserver.PatchsetDiff{}, gitserver.ErrPatchsetNotFound
		}
		base, err := patchsetOwnBase(ctx, bare, rev.Origin, rev.BaseBranch, rev.LandedBaseSHA, ps)
		if err != nil {
			return gitserver.PatchsetDiff{}, err
		}
		out := gitserver.PatchsetDiff{Patchset: ps.Num, Base: base, Tip: ps.TipSHA}
		if req.Stat {
			st, err := cachedDiffStat(ctx, bare, base, ps.TipSHA)
			if err != nil {
				return gitserver.PatchsetDiff{}, err
			}
			out.Stat = &st
		}
		return out, nil
	})
}

// loadPatchsetReview reads the parts of a review record PatchsetDiff
// needs; unlike loadDiffReview it reads no manifest.
func loadPatchsetReview(ctx context.Context, repo gitserver.RepoID, bare, reviewID string) (*gitserver.DiffReview, error) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return nil, err
	}
	rec, _, err := h.LoadReview(ctx, reviewID)
	h.Close()
	if errors.Is(err, store.ErrNotFound) {
		return nil, gitserver.ErrReviewNotFound
	}
	if err != nil {
		return nil, err
	}
	return &gitserver.DiffReview{
		BranchName:      rec.BranchName,
		BaseBranch:      rec.BaseBranch,
		Origin:          rec.Origin,
		PositionInStack: rec.PositionInStack,
		LandedBaseSHA:   rec.LandedBaseSHA,
		Patchsets:       rec.Patchsets,
	}, nil
}

// pickPatchset is the patchset numbered num, or the latest for 0.
func pickPatchset(patchsets []store.Patchset, num int) (store.Patchset, bool) {
	if num == 0 {
		if len(patchsets) == 0 {
			return store.Patchset{}, false
		}
		return patchsets[len(patchsets)-1], true
	}
	return diffPatchset(patchsets, num)
}

// patchsetOwnBase is the commit a patchset's own diff starts from: its
// recorded base, or for a bottom review recorded with none, the merge-base
// of its tip with the base branch (resolveBase). A review synced from a
// GitHub pull request records the base branch's tip at sync time, so its
// diff starts where the PR branched from that tip, the way GitHub shows a
// PR (three dots); the recorded base stands in when that merge-base
// cannot be computed. The review page's base-branch compare base on a
// bottom review is this commit (branchDiffBase), and gs review diff
// resolves the same one locally. A bottom review that landed by
// fast-forward has its tip on the base branch, so its diff starts at the
// recorded landed base.
func patchsetOwnBase(ctx context.Context, bare, origin, baseBranch, landedBase string, ps store.Patchset) (string, error) {
	var base string
	if ps.BaseSHA != "" && origin == originGitHubPR {
		base = ps.BaseSHA
		if mb, err := mergeBase(ctx, bare, ps.BaseSHA, ps.TipSHA); err == nil && mb != "" {
			base = mb
		}
	} else {
		var err error
		if base, err = resolveBase(ctx, bare, ps.BaseSHA, ps.TipSHA, baseBranch); err != nil {
			return "", err
		}
	}
	if base == ps.TipSHA && landedBase != "" && landedBase != ps.TipSHA {
		if ok, err := isAncestor(ctx, bare, landedBase, ps.TipSHA); err == nil && ok {
			return landedBase, nil
		}
	}
	return base, nil
}

// cachedDiffStat sizes base..tip from its file list (cachedFileList),
// which the review page's file list of the same diff shares, so a new
// patchset's diff is listed once for both.
func cachedDiffStat(ctx context.Context, bare, base, tip string) (gitserver.DiffStat, error) {
	files, err := cachedFileList(ctx, bare, base, tip)
	if err != nil {
		return gitserver.DiffStat{}, err
	}
	return statOfFiles(files), nil
}

// statOfFiles sizes a diff from its file list: one changed file per row
// and the rows' lines summed.
func statOfFiles(files []gitserver.FileChange) gitserver.DiffStat {
	var st gitserver.DiffStat
	for _, f := range files {
		st.Files++
		st.Added += f.Added
		st.Removed += f.Removed
	}
	return st
}

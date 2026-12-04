package local

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// branchDeltaPair is a base/compare pair that passed every rule a
// branch-delta review needs: two different, existing branches, no reviews
// on the compare branch, and at least one commit in compare-but-not-base.
// Only the resolved ids are kept; later git calls never see the
// form-supplied names.
type branchDeltaPair struct {
	tipSHA     string
	mergeBase  string
	commitSHAs []string
	// manifestBlob is the compare branch's manifest blob to CAS against,
	// or "" when the branch has none yet.
	manifestBlob string
}

// resolveBranchDeltaPair checks base/compare (trimmed) against the
// branch-delta rules. The create runs it under the repo lock; the preview
// runs it unlocked, so the preview's verdict is advisory until the create
// re-checks. The records are read through h.
func resolveBranchDeltaPair(ctx context.Context, h *store.Handle, bare, repoQual, defaultBranch, base, compare string) (branchDeltaPair, error) {
	if base == "" || compare == "" || base == compare {
		return branchDeltaPair{}, errSameBranch
	}
	baseTipSHA, err := branchTipSHA(ctx, bare, base)
	if err != nil {
		return branchDeltaPair{}, err
	}
	tipSHA, err := branchTipSHA(ctx, bare, compare)
	if err != nil {
		return branchDeltaPair{}, err
	}
	// Refuse when the compare branch already has open reviews (a stack).
	openOnCompare, err := store.ListReviews(ctx, h, store.Filter{
		Repo: repoQual, Branch: compare, Status: store.StatusOpen,
	})
	if err != nil {
		return branchDeltaPair{}, err
	}
	if len(openOnCompare) > 0 {
		return branchDeltaPair{}, errCompareHasReviews
	}
	// The pair is held to the push path's rules: the compare branch must not
	// be what other stacks land into, and a base other than the repo default
	// must not be another stack's branch (landing moves the base's ref).
	if err := store.CheckStackHome(ctx, h, compare); err != nil {
		return branchDeltaPair{}, err
	}
	if base != defaultBranch {
		if err := store.CheckStackBase(ctx, h, bare, compare, base, reviewpolicy.ManagedChecker(ctx, bare, defaultBranch)); err != nil {
			return branchDeltaPair{}, err
		}
	}
	mergeOut, err := gitCommand(ctx, bare, "merge-base", "--end-of-options", baseTipSHA, tipSHA).Output()
	if err != nil {
		return branchDeltaPair{}, fmt.Errorf("merge-base(%s, %s): %w", baseTipSHA, tipSHA, err)
	}
	mergeBase := strings.TrimSpace(string(mergeOut))
	commitBody, err := gitBytes(ctx, bare, "rev-list", "--reverse", mergeBase+".."+tipSHA)
	if err != nil {
		return branchDeltaPair{}, err
	}
	commitSHAs := nonEmptyLines(string(commitBody))
	if len(commitSHAs) == 0 {
		return branchDeltaPair{}, errNoDeltaCommits
	}
	// The push refuses a merge in a review (a replay would carry in what
	// the diff hides); the form's create writes the review itself, so it
	// refuses one here. Past the base tip, as the push's check is: the
	// merge-base is its ancestor, and the base's own merges are not the
	// review's.
	if merge, err := landing.SliceMerge(ctx, bare, tipSHA, baseTipSHA); err != nil {
		return branchDeltaPair{}, err
	} else if merge != "" {
		return branchDeltaPair{}, &mergeInSliceError{Merge: merge}
	}
	// Resolve the compare manifest ref and the value to CAS against. Refuse if
	// it already lists reviews (defensive: the ListReviews guard above is the
	// primary check).
	manifestRef, err := refs.ManifestRef(compare)
	if err != nil {
		return branchDeltaPair{}, err
	}
	oldBlob, err := refs.ReadTip(ctx, bare, manifestRef)
	switch {
	case errors.Is(err, refs.ErrNoSuchRef):
		oldBlob = ""
	case err != nil:
		return branchDeltaPair{}, err
	default:
		body, err := gitBytes(ctx, bare, "cat-file", "-p", oldBlob)
		if err != nil {
			return branchDeltaPair{}, err
		}
		existing, err := manifest.UnmarshalBlob(body)
		if err != nil {
			return branchDeltaPair{}, err
		}
		if len(existing.Reviews) > 0 {
			return branchDeltaPair{}, errCompareHasReviews
		}
	}
	return branchDeltaPair{tipSHA: tipSHA, mergeBase: mergeBase, commitSHAs: commitSHAs, manifestBlob: oldBlob}, nil
}

// PreviewBranchDelta implements gitserver.Diffs: the create's own rules
// (resolveBranchDeltaPair), then the default title and the delta's line
// counts.
func (s *Server) PreviewBranchDelta(ctx context.Context, req gitserver.BranchDeltaRequest) (gitserver.BranchDeltaPreview, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.PreviewBranchDelta")
	defer endSpan()
	return readBare(ctx, s, req.Repo, func(bare string) (gitserver.BranchDeltaPreview, error) {
		base, compare := strings.TrimSpace(req.Base), strings.TrimSpace(req.Compare)
		h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
		if err != nil {
			return gitserver.BranchDeltaPreview{}, err
		}
		defer h.Close()
		pair, err := resolveBranchDeltaPair(ctx, h, bare, req.Repo.String(), req.DefaultBranch, base, compare)
		if err != nil {
			return gitserver.BranchDeltaPreview{}, createErr(err)
		}
		out := gitserver.BranchDeltaPreview{Commits: len(pair.commitSHAs), DefaultTitle: compare + " → " + base}
		if subj, err := gitBytes(ctx, bare, "show", "-s", "--format=%s", pair.tipSHA); err == nil {
			if title := strings.TrimSpace(string(subj)); title != "" {
				out.DefaultTitle = title
			}
		}
		numstat, err := gitBytes(ctx, bare, "diff", "--no-ext-diff", "--no-textconv", "-M", "--numstat", "-z", pair.mergeBase, pair.tipSHA)
		if err != nil {
			return gitserver.BranchDeltaPreview{}, err
		}
		rows, err := gitcmd.ParseNumstatZ(numstat)
		if err != nil {
			return gitserver.BranchDeltaPreview{}, err
		}
		for _, r := range rows {
			out.Files++
			out.Added += r.Added
			out.Removed += r.Removed
		}
		return out, nil
	})
}

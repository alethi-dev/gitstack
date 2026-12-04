package socket

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TreeOracle is the minimal git surface classify needs from the bare repo.
// Tests inject fakes; production uses gitTreeOracle.
type TreeOracle interface {
	// SliceDiff returns a deterministic byte representation of the patch
	// series between baseSHA and tipSHA, stable under commit-SHA rewrites
	// that preserve content. Byte equality approximates content-delta
	// equality with two deliberate deviations:
	//   - binary file sections keep their blob-id index lines, so a
	//     content-identical binary delta compares unequal when a lower
	//     review rewrote the base blob (conservative: force_push, never a
	//     silently kept LGTM);
	//   - hunk offsets are normalized away, so an identical hunk body
	//     applied at a different position in the file compares equal;
	//     Classify therefore confirms equality via ReplayedTreeMatches
	//     before reporting a rebase.
	SliceDiff(ctx context.Context, baseSHA, tipSHA string) ([]byte, error)
	// IsAncestor reports whether ancestorSHA is reachable from descendantSHA.
	IsAncestor(ctx context.Context, ancestorSHA, descendantSHA string) (bool, error)
	// ReplayedTreeMatches reports whether replaying the oldBase..oldTip patch
	// onto newBase reproduces newTip's tree. It confirms a rebase
	// classification when normalized slice diffs compare byte-equal but the
	// tip SHA moved (equal normalized bytes are necessary, not sufficient:
	// offsets are normalized away, so an identical hunk body applied at a
	// different position in the file also compares equal). false means the
	// replay could not confirm content identity (including apply conflicts)
	// and the caller must not classify rebase.
	ReplayedTreeMatches(ctx context.Context, oldBaseSHA, oldTipSHA, newBaseSHA, newTipSHA string) (bool, error)
}

// rowInManifest is a small projection: just review_id + tip + base.
type rowInManifest struct {
	ReviewID string
	TipSHA   string
	BaseSHA  string // the previous review's tip; merge-base(branch, base_branch) for R1
}

// Classify implements the design §7 classify(...) rules plus the §11 #2
// mid-stack-abandon edge case. r_old may be nil (the review is new).
//
// Returns one of store.PatchsetKind* constants.
func Classify(ctx context.Context, rOld, rNew rowInManifest, oracle TreeOracle) (string, error) {
	if rOld == (rowInManifest{}) {
		return store.PatchsetKindInitial, nil
	}

	tipChanged := rOld.TipSHA != rNew.TipSHA
	baseChanged := rOld.BaseSHA != rNew.BaseSHA

	// Compute slice-diffs. The semantic "T_new == T_old" check (design §7) is
	// implemented as byte equality of the diff bytes between base and tip,
	// which is stable under SHA rewrites that preserve content.
	if tipChanged {
		newDiff, err := oracle.SliceDiff(ctx, rNew.BaseSHA, rNew.TipSHA)
		if err != nil {
			return "", fmt.Errorf("slice diff new: %w", err)
		}
		oldDiff, err := oracle.SliceDiff(ctx, rOld.BaseSHA, rOld.TipSHA)
		if err != nil {
			return "", fmt.Errorf("slice diff old: %w", err)
		}
		if bytes.Equal(newDiff, oldDiff) {
			// Equal normalized bytes are necessary but not sufficient for
			// content identity (offsets are normalized away); confirm at
			// tree level before reporting a rebase. On false, fall through:
			// a moved-edit append with the same base is legitimately
			// fast_forward.
			ok, err := oracle.ReplayedTreeMatches(ctx, rOld.BaseSHA, rOld.TipSHA, rNew.BaseSHA, rNew.TipSHA)
			if err != nil {
				return "", fmt.Errorf("replay confirm: %w", err)
			}
			if ok {
				return store.PatchsetKindRebase, nil
			}
		}
		// Content changed (or the replay could not confirm identity).
		// Determine whether the tip is a descendant of the old tip
		// (fast-forward = append) or not (force-push = rewrite).
		isDesc, err := oracle.IsAncestor(ctx, rOld.TipSHA, rNew.TipSHA)
		if err != nil {
			return "", fmt.Errorf("is-ancestor: %w", err)
		}
		if isDesc && !baseChanged {
			return store.PatchsetKindFastForward, nil
		}
		return store.PatchsetKindForcePush, nil
	}

	// Mid-stack abandon edge (plan §11 #2): tip unchanged but base moved.
	// The slice content grew because the lower review's commits folded into
	// this one. force_push reflects the content-change semantics.
	if baseChanged {
		newDiff, err := oracle.SliceDiff(ctx, rNew.BaseSHA, rNew.TipSHA)
		if err != nil {
			return "", fmt.Errorf("slice diff new: %w", err)
		}
		oldDiff, err := oracle.SliceDiff(ctx, rOld.BaseSHA, rOld.TipSHA)
		if err != nil {
			return "", fmt.Errorf("slice diff old: %w", err)
		}
		if bytes.Equal(newDiff, oldDiff) {
			// Should have been caught by the upstream "no patchset" check.
			// Defensive: confirm at tree level, then emit rebase rather than
			// skipping silently; an unconfirmed replay is a force_push.
			ok, err := oracle.ReplayedTreeMatches(ctx, rOld.BaseSHA, rOld.TipSHA, rNew.BaseSHA, rNew.TipSHA)
			if err != nil {
				return "", fmt.Errorf("replay confirm: %w", err)
			}
			if ok {
				return store.PatchsetKindRebase, nil
			}
			return store.PatchsetKindForcePush, nil
		}
		return store.PatchsetKindForcePush, nil
	}

	// Nothing changed; the caller should have skipped this review.
	return "", errors.New("classify: r_old == r_new (caller should have continued)")
}

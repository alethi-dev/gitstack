package store

import (
	"errors"
	"fmt"
	"slices"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

// ResetsLGTMs reports whether a patchset of kind withdraws its review's
// LGTMs when it is recorded (design D15): fast_forward and force_push
// change what reviewers approved, initial and rebase do not.
func ResetsLGTMs(kind string) bool {
	return kind == PatchsetKindFastForward || kind == PatchsetKindForcePush
}

// SameDiffTips are the tips of rev's patchsets before the one at sha whose
// diff every patchset since kept: only rebases followed, by the rule LGTMs
// follow (ResetsLGTMs), newest first. A per-review check request made on
// one still counts at sha, so a rebase keeps its result. The check
// planner, the script's r.checks and the checks gate all read this one
// definition. Nil when sha is no patchset's tip or the first one's.
func SameDiffTips(rev *Review, sha string) []string {
	if rev == nil {
		return nil
	}
	i := slices.IndexFunc(rev.Patchsets, func(p Patchset) bool { return p.TipSHA == sha })
	var out []string
	for k := i; k > 0; k-- {
		if ResetsLGTMs(rev.Patchsets[k].Kind) {
			break
		}
		out = append(out, rev.Patchsets[k-1].TipSHA)
	}
	return out
}

// ErrLGTMOutdated refuses an LGTM given on a patchset that a later
// patchset of a kind that resets LGTMs already replaced
// (docs/design/2026-10-20-review-data-in-postgres.md, Comments, LGTMs and
// threads). Postgres's AppendOps checks it in the same transaction that
// appends the LGTM, so an LGTM either lands before a push's reset, which
// withdraws it, or after the resetting patchset, which refuses it.
var ErrLGTMOutdated = errors.New("the LGTM is for an outdated patchset")

// CheckLGTMCurrent returns ErrLGTMOutdated (wrapped, naming both patchsets)
// when a patchset after patchset on rev resets LGTMs. An LGTM on an older
// patchset followed only by rebases stays allowed, as does one on a review
// with no record (nil). An LGTM that names no patchset (below 1) is
// refused (ops.ErrInvalidLGTMOp), so leaving the patchset out cannot skip
// the check.
func CheckLGTMCurrent(rev *Review, patchset int) error {
	if patchset < 1 {
		return fmt.Errorf("%w: an LGTM must name a patchset, 1 or more, not %d", ops.ErrInvalidLGTMOp, patchset)
	}
	if rev == nil {
		return nil
	}
	for _, p := range rev.Patchsets {
		if p.Num > patchset && ResetsLGTMs(p.Kind) {
			return fmt.Errorf("%w: patchset %d of %s changed the code after patchset %d; review the latest patchset and approve again",
				ErrLGTMOutdated, p.Num, rev.ReviewID, patchset)
		}
	}
	return nil
}

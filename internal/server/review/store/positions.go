package store

import (
	"context"
)

// CompactOpenPositions renumbers a branch's open reviews 1..n in their
// current stack order. Positions are an order, but the land gates require
// them to run exactly 1..n; a stack left with gaps (an abandon after a
// partial land once numbered the survivors 6, 7, 8) would otherwise stay
// unlandable. Two reviews sharing a position is a real ordering conflict, so
// that stack is left untouched for the gates to refuse. Strays hold no
// position (see isStray): they are neither renumbered nor counted, so one
// sharing a slot with a stack review cannot block the compaction (issue
// #301). The manifest is read from the git repo at bare first; then the
// records are read and renumbered through h in one unit of work, so on
// Postgres a stack is renumbered whole or not at all. The caller must hold
// the repo lock.
func CompactOpenPositions(ctx context.Context, h *Handle, bare, repo, branch string) error {
	rows, err := ManifestRows(ctx, bare, branch)
	if err != nil {
		return err
	}
	return Apply(ctx, h, func(w Writer) error {
		return CompactOpenPositionsIn(ctx, w, rows, repo, branch)
	})
}

// CompactOpenPositionsIn is CompactOpenPositions inside a unit of work
// that does more: rows are the branch's manifest rows as ManifestRows read
// them before the unit began (no git runs inside a unit).
func CompactOpenPositionsIn(ctx context.Context, w Writer, rows []string, repo, branch string) error {
	open, err := numberedOpen(ctx, w, rows, repo, branch)
	if err != nil {
		return err
	}
	for i := 1; i < len(open); i++ {
		if open[i].PositionInStack == open[i-1].PositionInStack {
			return nil
		}
	}
	for i, r := range open {
		want := i + 1
		if r.PositionInStack == want {
			continue
		}
		if _, _, err := MutateIn(ctx, w, r.ReviewID, func(rec *Review) error {
			rec.PositionInStack = want
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

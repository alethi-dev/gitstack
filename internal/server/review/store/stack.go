package store

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// OpenStack returns branch's stack: its open reviews in the order the branch
// manifest (refs/gitstack/branches/<branch>/manifest) lists them, bottom-up.
// The manifest is the source of truth for stack membership and order, so an
// open review on the branch that it does not list is not in the stack: a
// carve still waiting for its first push, or a stray left over from an
// earlier stack whose row a push dropped. Land plans and "the
// top of the stack" read the stack from here, so a stray is never landed
// with it or taken for its top.
//
// hasManifest is false when the branch has no manifest ref (reviews made
// outside a gs push, such as seeded fixtures or stacks from before the
// manifest existed). The stack is then every open review on the branch in
// PositionInStack order, the rule before the manifest decided membership.
//
// The records are read through rd (a Handle, or a unit of work's Writer);
// the manifest is read from the git repo at bare.
func OpenStack(ctx context.Context, rd Reader, bare, repo, branch string) (stack []*Review, hasManifest bool, err error) {
	recs, hasManifest, err := OpenStackRecords(ctx, rd, bare, repo, branch)
	if err != nil {
		return nil, false, err
	}
	return Reviews(recs), hasManifest, nil
}

// OpenStackRecords is OpenStack with each record's version, from the same
// read: a land plans from the records and compares their versions when it
// commits, so the two must be one snapshot.
func OpenStackRecords(ctx context.Context, rd Reader, bare, repo, branch string) (stack []Record, hasManifest bool, err error) {
	open, err := rd.ListReviewRecords(ctx, Filter{Repo: repo, Branch: branch, Status: StatusOpen})
	if err != nil {
		return nil, false, err
	}
	rows, err := manifestRows(ctx, bare, branch)
	if err != nil {
		return nil, false, err
	}
	if rows == nil {
		sort.SliceStable(open, func(i, j int) bool { return open[i].Review.PositionInStack < open[j].Review.PositionInStack })
		return open, false, nil
	}
	byID := make(map[string]Record, len(open))
	for _, r := range open {
		byID[r.Review.ReviewID] = r
	}
	stack = make([]Record, 0, len(rows))
	for _, id := range rows {
		if r, ok := byID[id]; ok {
			stack = append(stack, r)
		}
	}
	return stack, true, nil
}

// Reviews is recs' reviews, in order.
func Reviews(recs []Record) []*Review {
	if recs == nil {
		return nil
	}
	out := make([]*Review, len(recs))
	for i, r := range recs {
		out[i] = r.Review
	}
	return out
}

// ManifestTips returns the tip branch's manifest ref gives each review it
// lists, by review id; nil when the branch has no manifest. A land checks
// the records it plans from against it (landing.BuildPlan).
func ManifestTips(ctx context.Context, bare, branch string) (map[string]string, error) {
	m, err := branchManifest(ctx, bare, branch)
	if m == nil || err != nil {
		return nil, err
	}
	tips := make(map[string]string, len(m.Reviews))
	for _, row := range m.Reviews {
		tips[row.ReviewID] = row.TipSHA
	}
	return tips, nil
}

// branchManifest reads branch's manifest from the git repo at bare; nil
// when it has none.
func branchManifest(ctx context.Context, bare, branch string) (*manifest.Manifest, error) {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, err
	}
	blob, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read manifest ref: %w", err)
	}
	body, err := catBlob(ctx, bare, blob)
	if err != nil {
		return nil, err
	}
	return manifest.UnmarshalBlob(body)
}

// isStray reports whether open review r is a stray of a branch whose manifest
// lists rows: it was pushed at some point (it has a patchset) but the
// manifest no longer lists it. A review with no patchset and no row is a
// carve waiting for its first push, which still takes a position above the
// stack. rows is nil when the branch has no manifest; nothing is a stray then.
func isStray(r *Review, rows map[string]bool) bool {
	return rows != nil && !rows[r.ReviewID] && len(r.Patchsets) > 0
}

// numberedOpenReviews returns the open reviews on branch that hold a stack
// position, in PositionInStack order: every open review but the strays.
func numberedOpenReviews(ctx context.Context, rd Reader, bare, repo, branch string) ([]*Review, error) {
	open, err := ListReviews(ctx, rd, Filter{Repo: repo, Branch: branch, Status: StatusOpen})
	if err != nil {
		return nil, err
	}
	ids, err := manifestRows(ctx, bare, branch)
	if err != nil {
		return nil, err
	}
	return numbered(open, ids), nil
}

// numberedOpen is numberedOpenReviews with the manifest rows already read
// (ManifestRows), for a unit of work.
func numberedOpen(ctx context.Context, rd Reader, ids []string, repo, branch string) ([]*Review, error) {
	open, err := ListReviews(ctx, rd, Filter{Repo: repo, Branch: branch, Status: StatusOpen})
	if err != nil {
		return nil, err
	}
	return numbered(open, ids), nil
}

// numbered is open without the strays of a branch whose manifest lists
// ids (nil: no manifest), in PositionInStack order.
func numbered(open []*Review, ids []string) []*Review {
	var rows map[string]bool
	if ids != nil {
		rows = make(map[string]bool, len(ids))
		for _, id := range ids {
			rows[id] = true
		}
	}
	out := open[:0]
	for _, r := range open {
		if !isStray(r, rows) {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].PositionInStack < out[j].PositionInStack })
	return out
}

// NextOpenPosition returns the position a review created on top of branch's
// stack takes: one above the highest position among the open reviews that
// hold one (strays do not). The maximum, not the count, keeps a new review
// above the stack even when a position conflict left the numbering
// uncompacted. The caller holds the repo lock.
func NextOpenPosition(ctx context.Context, rd Reader, bare, repo, branch string) (int, error) {
	numbered, err := numberedOpenReviews(ctx, rd, bare, repo, branch)
	if err != nil {
		return 0, err
	}
	return nextPosition(numbered), nil
}

// NextOpenPositionIn is NextOpenPosition inside a unit of work: rows are
// the branch's manifest rows as ManifestRows read them before the unit.
func NextOpenPositionIn(ctx context.Context, rd Reader, rows []string, repo, branch string) (int, error) {
	numbered, err := numberedOpen(ctx, rd, rows, repo, branch)
	if err != nil {
		return 0, err
	}
	return nextPosition(numbered), nil
}

// nextPosition is one above the highest position in numbered, 1 for none.
func nextPosition(numbered []*Review) int {
	next := 1
	for _, r := range numbered {
		if r.PositionInStack >= next {
			next = r.PositionInStack + 1
		}
	}
	return next
}

// ManifestRows returns the review ids branch's manifest in the git repo at
// bare lists, in row order, or nil when the branch has no manifest ref:
// what a unit of work that needs the stack's membership reads before it
// begins (CompactOpenPositionsIn, NextOpenPositionIn).
func ManifestRows(ctx context.Context, bare, branch string) ([]string, error) {
	return manifestRows(ctx, bare, branch)
}

// manifestRows returns the review ids branch's manifest lists, in row order,
// or nil when the branch has no manifest ref. A manifest with no rows yields
// an empty, non-nil slice.
func manifestRows(ctx context.Context, bare, branch string) ([]string, error) {
	m, err := branchManifest(ctx, bare, branch)
	if m == nil || err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(m.Reviews))
	for _, row := range m.Reviews {
		ids = append(ids, row.ReviewID)
	}
	return ids, nil
}

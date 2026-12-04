package store

import (
	"context"
	"sort"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// MissingRowError is a manifest row naming a review that has no record.
type MissingRowError struct{ ReviewID string }

func (e *MissingRowError) Error() string {
	return "manifest lists review " + e.ReviewID + " but it has no record"
}

// CanonicalManifest derives the manifest a client holds after gs sync from
// the stored blob m and the live review records: rows whose record is no
// longer open drop out; kept rows take their latest patchset tip and are
// ordered by the record's PositionInStack; branch_tip is the top kept tip;
// transient resolves are stripped (the hook already consumed them). A client
// pushing this manifest back records no patchset, so it is also the shape the
// server writes when it moves review tips itself (a land or a server rebase
// syncing the manifest). In the common no-restack case the result is the blob
// minus its resolves.
//
// It returns a new manifest (m is not mutated) and the loaded record of every
// row, in row order; the manifest is nil when no open review remains (whole
// stack landed). A row without a record is a *MissingRowError. The records
// are read through rd, in one read however many rows there are.
func CanonicalManifest(ctx context.Context, rd Reader, m *manifest.Manifest) (*manifest.Manifest, []*Review, error) {
	ids := make([]string, len(m.Reviews))
	for i, row := range m.Reviews {
		ids[i] = row.ReviewID
	}
	byID := map[string]*Review{}
	if len(ids) > 0 {
		all, err := rd.ListReviewRecords(ctx, Filter{ReviewIDs: ids})
		if err != nil {
			return nil, nil, err
		}
		for _, r := range all {
			byID[r.Review.ReviewID] = r.Review
		}
	}
	var recs []*Review
	type keptRow struct {
		row      manifest.ManifestRow
		position int
	}
	var kept []keptRow
	for _, row := range m.Reviews {
		rev := byID[row.ReviewID]
		if rev == nil {
			return nil, nil, &MissingRowError{ReviewID: row.ReviewID}
		}
		recs = append(recs, rev)
		if rev.Status != StatusOpen {
			continue
		}
		tip := row.TipSHA
		if n := len(rev.Patchsets); n > 0 {
			tip = rev.Patchsets[n-1].TipSHA
		}
		kept = append(kept, keptRow{
			row:      manifest.ManifestRow{ReviewID: row.ReviewID, TipSHA: tip},
			position: rev.PositionInStack,
		})
	}
	if len(kept) == 0 {
		return nil, recs, nil
	}
	sort.SliceStable(kept, func(i, j int) bool {
		return kept[i].position < kept[j].position
	})
	out := *m
	out.Reviews = make([]manifest.ManifestRow, len(kept))
	for i, k := range kept {
		out.Reviews[i] = k.row
	}
	// Top-of-stack is the highest PositionInStack, i.e. the last row after the
	// position sort above, so its tip is the branch tip.
	out.BranchTip = out.Reviews[len(out.Reviews)-1].TipSHA
	// The stored blob is the manifest as pushed, so it may carry transient
	// resolves the hook already consumed. Echoing them back makes clients
	// persist and re-push them (duplicate thread_resolved ops) — the response
	// is persistent content only.
	out.Resolves = nil
	return &out, recs, nil
}

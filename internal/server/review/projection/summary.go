package projection

import (
	"context"
	"sort"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Summaries (docs/design/2026-10-24-storage-performance.md, The review
// data schema): the review data store keeps each review's signals, its
// LGTM state and open-thread count, beside its op log, recomputed with
// Summarize in the transaction of every op append. SignalStates,
// LGTMStates, LGTMState and OpenThreadCounts read those rows; the folds
// here are what writes them, and ReplaySignalStates is the same fold over
// the op log itself, for the check that compares the two.

// SummaryOpFilter is the op read Summarize needs: the kinds the signals
// fold reads, without comment bodies.
var SummaryOpFilter = store.OpFilter{Kinds: signalOpKinds, NoBodies: true}

// Summarize folds one review's ops, read with SummaryOpFilter (or a read
// that keeps more), into its summary.
func Summarize(ctx context.Context, reviewID string, rows []store.AuthorOps) store.Summary {
	return summaryOf(foldSignals(decodeRows(ctx, reviewID, rows)))
}

// ReplaySignalStates is SignalStates folded from the reviews' op logs, not
// read from their stored summaries: the answer a summary must equal.
func ReplaySignalStates(ctx context.Context, r store.Reader, reviewIDs []string) (map[string]Signals, error) {
	return batchReviewStates(ctx, r, reviewIDs, SummaryOpFilter,
		func() Signals { return Signals{LGTMs: map[string]LGTM{}} }, foldSignals)
}

// foldSignals is a review's LGTM state and open-thread count from its ops.
func foldSignals(rows []userRefOps) Signals {
	var lgtm, resolution []rawOp
	for _, row := range rows {
		lgtm = append(lgtm, filterLGTMOps(row.ops)...)
		resolution = append(resolution, filterResolutionOps(row.ops)...)
	}
	return Signals{
		LGTMs:       collapseLGTMOps(lgtm),
		OpenThreads: OpenThreads(mergeCommentRefs(rows), collapseResolutionOps(resolution)),
	}
}

// summaryOf is s as the store keeps it.
func summaryOf(s Signals) store.Summary {
	out := store.Summary{OpenThreads: s.OpenThreads}
	for _, l := range s.LGTMs {
		out.LGTMs = append(out.LGTMs, store.SummaryLGTM{
			Reviewer: l.Reviewer, Withdrawn: l.Withdrawn, Patchset: l.GrantedAtPatchset,
			At: l.LatestCreatedAt, OpID: l.OpID, ClientKind: l.ClientKind,
		})
	}
	sort.Slice(out.LGTMs, func(i, j int) bool { return out.LGTMs[i].Reviewer < out.LGTMs[j].Reviewer })
	return out
}

// signalsOf is a stored summary as the folds return it.
func signalsOf(s store.Summary) Signals {
	return Signals{LGTMs: lgtmsOf(s), OpenThreads: s.OpenThreads}
}

func lgtmsOf(s store.Summary) map[string]LGTM {
	out := make(map[string]LGTM, len(s.LGTMs))
	for _, l := range s.LGTMs {
		status := "active"
		if l.Withdrawn {
			status = "withdrawn"
		}
		out[l.Reviewer] = LGTM{
			Reviewer: l.Reviewer, Status: status, Withdrawn: l.Withdrawn, GrantedAtPatchset: l.Patchset,
			LatestCreatedAt: l.At, OpID: l.OpID, ClientKind: l.ClientKind,
		}
	}
	return out
}

// summaries reads the stored summary of each of reviewIDs (each once) and
// maps it through conv; a review with none maps to conv of the empty
// summary.
func summaries[T any](ctx context.Context, r store.Reader, reviewIDs []string, conv func(store.Summary) T) (map[string]T, error) {
	wanted := make([]string, 0, len(reviewIDs))
	seen := map[string]bool{}
	for _, id := range reviewIDs {
		if !seen[id] {
			seen[id] = true
			wanted = append(wanted, id)
		}
	}
	out := make(map[string]T, len(wanted))
	if len(wanted) == 0 {
		return out, nil
	}
	sums, err := r.ReviewSummaries(ctx, wanted)
	if err != nil {
		return nil, err
	}
	for _, id := range wanted {
		out[id] = conv(sums[id])
	}
	return out, nil
}

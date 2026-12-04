package projection

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The batch reads: a page that lists many reviews asks for their LGTMs
// or open threads in one read. They read the summaries the store keeps
// beside each op log (summary.go), not the ops: on Postgres one query for
// the reviews asked.

// Signals is a review's LGTM state and open-thread count.
type Signals struct {
	LGTMs       map[string]LGTM
	OpenThreads int
}

// SignalStates returns the LGTM state and open-thread count of each of
// reviewIDs, from their stored summaries in one read. Reviews with no ops
// map to empty signals.
func SignalStates(ctx context.Context, r store.Reader, reviewIDs []string) (map[string]Signals, error) {
	return summaries(ctx, r, reviewIDs, signalsOf)
}

// SummarySignals is SignalStates over summaries read already, by review
// id (store.RepoAdmin.ReviewSummariesOf, many repos in one read).
func SummarySignals(sums map[string]store.Summary) map[string]Signals {
	out := make(map[string]Signals, len(sums))
	for id, s := range sums {
		out[id] = signalsOf(s)
	}
	return out
}

// LGTMStates returns LGTMState for each of reviewIDs, from one read of
// their summaries. Reviews with no ops map to an empty state.
func LGTMStates(ctx context.Context, r store.Reader, reviewIDs []string) (map[string]map[string]LGTM, error) {
	return summaries(ctx, r, reviewIDs, lgtmsOf)
}

// OpenThreadCounts returns, for each of reviewIDs, how many of its threads
// are open: the count the review page and the stack view show (OpenThreads),
// from one read of their summaries.
func OpenThreadCounts(ctx context.Context, r store.Reader, reviewIDs []string) (map[string]int, error) {
	return summaries(ctx, r, reviewIDs, func(s store.Summary) int { return s.OpenThreads })
}

// OpenThreads counts the thread roots among comments whose effective
// resolution is unresolved, with auto-unresolve applied: the rule the review
// page and gs review show use.
func OpenThreads(comments []Comment, resolution map[string]ThreadResolution) int {
	effective := ApplyAutoUnresolve(comments, resolution)
	n := 0
	for _, c := range comments {
		if c.ParentID != "" {
			continue
		}
		if t, ok := effective[c.ID]; ok && t.Resolved {
			continue
		}
		n++
	}
	return n
}

// The op kinds each batch fold reads. The folds filter by kind themselves;
// naming the kinds lets the store skip the rest. A thread count needs no
// comment_edited: an edit changes a comment's text, which no count reads.
var (
	lgtmOpKinds   = []string{"lgtm_given", "lgtm_withdrawn"}
	threadOpKinds = []string{"comment_created", "comment_deleted", "thread_resolved", "thread_unresolved"}
	signalOpKinds = append(append([]string{}, lgtmOpKinds...), threadOpKinds...)
)

// batchReviewStates folds each review's ops, read through f in one batch,
// into a T. A review with no such ops maps to empty().
func batchReviewStates[T any](ctx context.Context, r store.Reader, reviewIDs []string, f store.OpFilter, empty func() T, fold func([]userRefOps) T) (map[string]T, error) {
	wanted := make([]string, 0, len(reviewIDs))
	seen := map[string]bool{}
	for _, id := range reviewIDs {
		if !seen[id] {
			seen[id] = true
			wanted = append(wanted, id)
		}
	}
	states := make(map[string]T, len(wanted))
	if len(wanted) == 0 {
		return states, nil
	}
	rows, err := r.ReviewsOps(ctx, wanted, f)
	if err != nil {
		return nil, err
	}
	for _, id := range wanted {
		if ops, ok := rows[id]; ok {
			states[id] = fold(decodeRows(ctx, id, ops))
		} else {
			states[id] = empty()
		}
	}
	return states, nil
}

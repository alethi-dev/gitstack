package projection

import (
	"context"
	"sort"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ThreadResolution captures the latest-known resolution state for one thread
// before auto-unresolve is applied.
type ThreadResolution struct {
	Resolved        bool
	LatestCreatedAt string
	LatestAuthor    string
	LatestOpID      string
}

// ResolutionState reads every author's ops on reviewID through r,
// collects all thread_resolved/thread_unresolved ops, and returns the
// per-thread latest-wins state map (keyed by thread_id == root comment_id).
// Latest wins by (created_at, author, op_id) lex order.
func ResolutionState(ctx context.Context, r store.Reader, reviewID string) (map[string]ThreadResolution, error) {
	rows, err := readReviewUserOps(ctx, r, reviewID)
	var ops []rawOp
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		ops = append(ops, filterResolutionOps(row.ops)...)
	}
	return collapseResolutionOps(ops), nil
}

// collapseResolutionOps sorts ops by (created_at, author, op_id) and folds
// them into the per-thread latest-wins state map. Split out from
// ResolutionState so it is directly unit-testable without a git fixture.
func collapseResolutionOps(ops []rawOp) map[string]ThreadResolution {
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].CreatedAt != ops[j].CreatedAt {
			return ops[i].CreatedAt < ops[j].CreatedAt
		}
		if ops[i].Author != ops[j].Author {
			return ops[i].Author < ops[j].Author
		}
		return ops[i].OpID < ops[j].OpID
	})
	state := map[string]ThreadResolution{}
	for _, o := range ops {
		cur := state[o.ThreadID]
		switch o.Op {
		case "thread_resolved":
			cur.Resolved = true
			cur.LatestCreatedAt = o.CreatedAt
			cur.LatestAuthor = o.Author
			cur.LatestOpID = o.OpID
		case "thread_unresolved":
			cur.Resolved = false
			cur.LatestCreatedAt = o.CreatedAt
			cur.LatestAuthor = o.Author
			cur.LatestOpID = o.OpID
		}
		state[o.ThreadID] = cur
	}
	return state
}

func filterResolutionOps(ops []rawOp) []rawOp {
	var out []rawOp
	for _, o := range ops {
		if o.Op != "thread_resolved" &&
			o.Op != "thread_unresolved" {
			continue
		}
		out = append(out, o)
	}
	return out
}

// ApplyAutoUnresolve enforces the auto-unresolve rule: if a reply was posted
// on a thread after the latest thread_resolved op, the thread is treated as
// unresolved going forward, without writing a synthetic op.
//
// The returned map is a fresh copy; the input is unmodified.
func ApplyAutoUnresolve(comments []Comment, state map[string]ThreadResolution) map[string]ThreadResolution {
	out := make(map[string]ThreadResolution, len(state))
	for k, v := range state {
		out[k] = v
	}
	for _, c := range comments {
		if c.ParentID == "" {
			continue
		}
		r, ok := out[c.ParentID]
		if !ok || !r.Resolved {
			continue
		}
		// Reply newer than the resolution → auto-unresolve. Same sort key
		// as ResolutionState's collapse: (created_at, author, op_id).
		if isNewer(c.CreatedAt, c.Author, c.ID, r.LatestCreatedAt, r.LatestAuthor, r.LatestOpID) {
			r.Resolved = false
			out[c.ParentID] = r
		}
	}
	return out
}

// isNewer reports whether (at1, id1) sorts strictly after (at2, id2). The
// op_id tiebreaker uses ULIDs' embedded millisecond ordering, which is
// chronologically meaningful within a single RFC3339 second (the granularity
// of CreatedAt). Authors aren't a chronological signal, so they aren't part
// of this comparison even though ResolutionState's collapse sort includes
// them for *determinism*.
func isNewer(at1, _, id1, at2, _, id2 string) bool {
	if at1 != at2 {
		return at1 > at2
	}
	return id1 > id2
}

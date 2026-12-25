// Package projection — re-review request state.
//
// request_re_review ops live only on the change-author's ref (the
// only-change-author permission check at the handler ensures this).
// Computing per-addressee state requires reading just that one ref.
package projection

import "sort"

// ReReviewRequest captures the latest outstanding re-review ping from the
// change author to one addressee.
type ReReviewRequest struct {
	Addressee string
	Author    string // == change author
	Message   string // optional
	CreatedAt string // RFC3339
	OpID      string
}

// collapseReReviewOps keeps the latest request to each addressee.
func collapseReReviewOps(ops []rawOp) map[string]ReReviewRequest {
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].CreatedAt != ops[j].CreatedAt {
			return ops[i].CreatedAt < ops[j].CreatedAt
		}
		return ops[i].OpID < ops[j].OpID
	})
	state := map[string]ReReviewRequest{}
	for _, o := range ops {
		state[o.Addressee] = ReReviewRequest{
			Addressee: o.Addressee,
			Author:    o.Author,
			Message:   o.Message,
			CreatedAt: o.CreatedAt,
			OpID:      o.OpID,
		}
	}
	return state
}

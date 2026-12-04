// Package projection — re-review request state.
//
// request_re_review ops live only on the change-author's ref (the
// only-change-author permission check at the handler ensures this).
// Computing per-addressee state requires reading just that one ref.
package projection

import (
	"context"
	"fmt"
	"sort"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ReReviewRequest captures the latest outstanding re-review ping from the
// change author to one addressee.
type ReReviewRequest struct {
	Addressee string
	Author    string // == change author
	Message   string // optional
	CreatedAt string // RFC3339
	OpID      string
}

// ReReviewRequests reads the review author's own op log on the review,
// collects request_re_review ops, and returns the latest-per-addressee map.
// Empty reviewAuthorULID OR an empty log returns an empty map (no error).
func ReReviewRequests(ctx context.Context, r store.Reader, reviewID, reviewAuthorULID string) (map[string]ReReviewRequest, error) {
	if reviewAuthorULID == "" {
		return map[string]ReReviewRequest{}, nil
	}
	if err := store.CheckOpAuthor(reviewID, reviewAuthorULID); err != nil {
		return nil, fmt.Errorf("user_ref: %w", err)
	}
	ops, err := readUserOps(ctx, r, reviewID, reviewAuthorULID)
	if err != nil {
		return nil, err
	}
	return collapseReReviewOps(filterReReviewOps(ops)), nil
}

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

func filterReReviewOps(ops []rawOp) []rawOp {
	var out []rawOp
	for _, o := range ops {
		if o.Op == "request_re_review" {
			out = append(out, o)
		}
	}
	return out
}

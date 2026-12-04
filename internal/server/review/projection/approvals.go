package projection

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Approval is one lgtm_given op a user wrote on a review: every approval
// ever given, where LGTMStates keeps only each reviewer's latest state.
type Approval struct {
	Reviewer  string
	CreatedAt string // RFC3339
	OpID      string
}

// Approvals returns, for each of reviewIDs, every LGTM a user gave on it,
// withdrawn or not, deduplicated by op id (a retried submit appends its
// ops again). The server's own ops are left out. One read of the reviews'
// lgtm_given ops alone, like LGTMStates.
func Approvals(ctx context.Context, r store.Reader, reviewIDs []string) (map[string][]Approval, error) {
	return batchReviewStates(ctx, r, reviewIDs, store.OpFilter{Kinds: []string{"lgtm_given"}},
		func() []Approval { return nil },
		func(rows []userRefOps) []Approval {
			seen := map[string]bool{}
			var out []Approval
			for _, row := range rows {
				for _, o := range row.ops {
					if o.Op != "lgtm_given" || o.ClientKind == "system" {
						continue
					}
					if o.OpID != "" {
						if seen[o.OpID] {
							continue
						}
						seen[o.OpID] = true
					}
					out = append(out, Approval{Reviewer: o.Author, CreatedAt: o.CreatedAt, OpID: o.OpID})
				}
			}
			return out
		})
}

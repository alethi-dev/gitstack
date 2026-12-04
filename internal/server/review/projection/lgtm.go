// Package projection — LGTM state.
//
// LGTM ops (lgtm_given / lgtm_withdrawn) live on the actor's own ref (the
// LGTM author is the only one who can write them).
// Computing per-author state requires reading every per-user ref under the
// change and applying latest-wins by (created_at, author, op_id).
// GrantedAtPatchset is preserved through a withdrawal so audit trail
// readability is intact ("Alice approved at ps1, withdrew at ps3").
package projection

import (
	"context"
	"sort"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// LGTM is the post-merge view of one reviewer's LGTM history on a change.
type LGTM struct {
	Reviewer          string `json:"reviewer"`
	Status            string `json:"status"`              // "active" | "withdrawn"
	Withdrawn         bool   `json:"withdrawn"`           // convenience mirror of Status == "withdrawn"
	GrantedAtPatchset int    `json:"granted_at_patchset"` // from latest lgtm_given (preserved through withdrawal)
	LatestCreatedAt   string `json:"latest_created_at"`   // RFC3339 of the latest event
	OpID              string `json:"op_id"`               // op_id of the latest event
	ClientKind        string `json:"client_kind,omitempty"`
}

// LGTMState returns the latest-wins LGTM state per reviewer on reviewID:
// its stored summary (summary.go), which every op append recomputes from
// all its lgtm_given / lgtm_withdrawn ops. Through a unit of work's Writer
// it sees the unit's own appends.
func LGTMState(ctx context.Context, r store.Reader, reviewID string) (map[string]LGTM, error) {
	states, err := LGTMStates(ctx, r, []string{reviewID})
	if err != nil {
		return nil, err
	}
	return states[reviewID], nil
}

func collapseLGTMOps(ops []rawOp) map[string]LGTM {
	// Tiebreak chain: CreatedAt → OpID → Author.
	//
	// CreatedAt is RFC3339 (second precision) so same-second writes collide.
	// OpID is a fresh ULID whose first 48 bits encode the op's millisecond
	// timestamp; sorting by OpID after CreatedAt restores chronological
	// order within a single second. The Author tiebreaker is kept last for
	// determinism in the (vanishingly unlikely) duplicate-OpID case.
	//
	// Do NOT promote Author above OpID: the system actor's ULID
	// ("00000000000000000000SYSTEM") sorts before every real ULID, so an
	// Author-as-secondary sort would always apply a same-second system
	// `lgtm_withdrawn` before a user's `lgtm_given` and revive withdrawn
	// LGTMs. This caused TestLGTMResetByRevisedPatchset to flake ~40% of
	// runs prior to the reorder.
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].CreatedAt != ops[j].CreatedAt {
			return ops[i].CreatedAt < ops[j].CreatedAt
		}
		if ops[i].OpID != ops[j].OpID {
			return ops[i].OpID < ops[j].OpID
		}
		return ops[i].Author < ops[j].Author
	})
	state := map[string]LGTM{}
	for _, o := range ops {
		// System-authored ops carry the target reviewer in o.Reviewer; user
		// ops record the LGTMer in o.Author (the user is acting on their
		// own ref). Design D15.
		reviewerKey := o.Author
		if o.ClientKind == "system" && o.Reviewer != "" {
			reviewerKey = o.Reviewer
		}
		cur := state[reviewerKey]
		cur.Reviewer = reviewerKey
		cur.LatestCreatedAt = o.CreatedAt
		cur.OpID = o.OpID
		cur.ClientKind = o.ClientKind
		switch o.Op {
		case "lgtm_given":
			cur.Status = "active"
			cur.Withdrawn = false
			cur.GrantedAtPatchset = o.Patchset
		case "lgtm_withdrawn":
			cur.Status = "withdrawn"
			cur.Withdrawn = true
			// GrantedAtPatchset intentionally preserved (sticky audit).
		}
		state[reviewerKey] = cur
	}
	return state
}

func filterLGTMOps(ops []rawOp) []rawOp {
	var out []rawOp
	for _, o := range ops {
		if o.Op != "lgtm_given" && o.Op != "lgtm_withdrawn" {
			continue
		}
		out = append(out, o)
	}
	return out
}

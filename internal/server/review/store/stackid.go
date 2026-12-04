package store

import (
	"sort"
	"time"
)

// StackIDs names the stack each review belongs to: the id of the review
// that opened it. A stack opens when a review is created on a branch with
// no open review on it, that is, when every earlier review of the branch
// (by number) had landed or been abandoned at or before the new review's
// creation. Every later review created while the stack still has an open
// review joins it.
//
// Nothing about a stack is stored, so this reads it back from the records'
// timestamps. The answer is stable: it depends only on which reviews were
// open when each review was created, which landing, abandoning or adding
// reviews later never changes. Landing the bottom review keeps the id, and
// a branch name reused after a stack closed starts a new id. A review
// whose record does not date its creation joins the stack before it.
//
// revs may span branches; each is read apart. Reviews whose branch holds
// no other review are their own stack.
func StackIDs(revs []*Review) map[string]string {
	byBranch := map[string][]*Review{}
	for _, r := range revs {
		byBranch[r.BranchName] = append(byBranch[r.BranchName], r)
	}
	out := make(map[string]string, len(revs))
	for _, branch := range byBranch {
		sort.SliceStable(branch, func(i, j int) bool {
			return reviewIDNumber(branch[i].ReviewID) < reviewIDNumber(branch[j].ReviewID)
		})
		var (
			current string
			// openUntil is the latest any earlier review stayed open;
			// stillOpen means one of them never closed.
			openUntil time.Time
			stillOpen bool
		)
		for _, r := range branch {
			created, err := time.Parse(time.RFC3339Nano, r.CreatedAt)
			if current == "" || (err == nil && !stillOpen && !openUntil.After(created)) {
				current = r.ReviewID
			}
			out[r.ReviewID] = current
			switch closed, ok := r.closedAt(); {
			case !ok:
				stillOpen = true
			case closed.After(openUntil):
				openUntil = closed
			}
		}
	}
	return out
}

// closedAt is when the review landed or was abandoned; ok is false while
// it is open. A closed record that does not date its close reads as closed
// at its last dated event.
func (r *Review) closedAt() (time.Time, bool) {
	var at string
	switch r.Status {
	case StatusLanded:
		at = r.LandedAt
	case StatusAbandoned:
		at = r.AbandonedAt
	default:
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
		return t, true
	}
	t, _ := time.Parse(time.RFC3339Nano, r.UpdatedAt())
	return t, true
}

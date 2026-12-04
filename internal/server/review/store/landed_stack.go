package store

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

// LandedStack picks reviewID's stack out of the landed reviews of its
// branch, base first. Review records outlive their branch, so a reused
// branch name also holds earlier stacks' reviews; a review joins only
// through a link to a member: the same land (LandID), or the open reviews
// above one of them when it landed (UppersAtLand), which chains a stack
// landed over several batches. Nil when reviewID is not among revs.
func LandedStack(revs []*Review, reviewID string) []*Review {
	if !slices.ContainsFunc(revs, func(r *Review) bool { return r.ReviewID == reviewID }) {
		return nil
	}
	member := map[string]bool{reviewID: true}
	lands := map[string]bool{}
	isMember := func(id string) bool { return member[id] }
	var out []*Review
	taken := make([]bool, len(revs))
	for grew := true; grew; {
		grew = false
		for i, r := range revs {
			if taken[i] || !(member[r.ReviewID] || (r.LandID != "" && lands[r.LandID]) || slices.ContainsFunc(r.UppersAtLand, isMember)) {
				continue
			}
			taken[i], member[r.ReviewID], grew = true, true, true
			if r.LandID != "" {
				lands[r.LandID] = true
			}
			for _, id := range r.UppersAtLand {
				member[id] = true
			}
			out = append(out, r)
		}
	}
	// Landed records keep the position they held when they landed, so the
	// land time orders batches and the position orders reviews within one.
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.LandedAt != b.LandedAt {
			return a.LandedAt < b.LandedAt
		}
		if a.PositionInStack != b.PositionInStack {
			return a.PositionInStack < b.PositionInStack
		}
		return reviewIDNumber(a.ReviewID) < reviewIDNumber(b.ReviewID)
	})
	return out
}

// reviewIDNumber is the number in an R<n> id, or -1.
func reviewIDNumber(id string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "R"))
	if err != nil {
		return -1
	}
	return n
}

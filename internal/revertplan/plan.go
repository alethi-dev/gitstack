// Package revertplan is the plan half of reverting landed reviews, shared by
// the gs CLI (gs revert, which reverts in the user's checkout) and the
// server (the review page's Revert, which reverts on the git side): which
// reviews may be reverted, in what order their landed commits come off the
// base, and the default name of the revert branch.
package revertplan

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Target is a landed review to revert.
type Target struct {
	ReviewID  string
	Title     string
	Status    string // "open" | "landed" | "abandoned"
	MergeKind string // landed_merge_kind: "squash" | "merge" | "rebase"
	LandedSHA string // landed_commit_sha on the base branch
	// LandedBaseSHA is, for a rebase land, the commit its landed commits
	// sit on: the range LandedBaseSHA..LandedSHA is what the land put on
	// the base. The server records it at land time and derives it for
	// rebase lands recorded before that (landing.RebaseBase). Unused for
	// the other kinds.
	LandedBaseSHA string
	LandedAt      string
}

// IsRange reports whether t's revert undoes a range of commits (a rebase
// land) rather than one commit.
func (t Target) IsRange() bool { return t.MergeKind == "rebase" }

// ErrBaseUnknown marks a rebase land whose range on the base is not known:
// it was not recorded, and the commits below its top do not match the
// review's own, so where its commits start cannot be told.
var ErrBaseUnknown = errors.New("rebase land's base is unknown")

// Order returns targets in the order their landed commits should be
// reverted: newest-on-base first. rank maps a landed SHA to its index in the
// base branch history (0 = tip, larger = older), so the smallest rank reverts
// first. Reverting from the top peels changes off cleanly, mirroring the
// reverse of how the stack landed. Targets whose SHA is absent from rank sort
// last, ordered deterministically by descending review-id number so the result
// never depends on input order.
func Order(targets []Target, rank map[string]int) []Target {
	out := make([]Target, len(targets))
	copy(out, targets)
	sort.SliceStable(out, func(i, j int) bool {
		ri, iok := rank[out[i].LandedSHA]
		rj, jok := rank[out[j].LandedSHA]
		switch {
		case iok && jok:
			if ri != rj {
				return ri < rj
			}
		case iok != jok:
			return iok // ranked targets before unranked ones
		}
		return ReviewIDNum(out[i].ReviewID) > ReviewIDNum(out[j].ReviewID)
	})
	return out
}

// Validate rejects a set that cannot be forward-reverted: an empty set, a
// review that has not landed, or a rebase land whose range on the base is
// unknown (ErrBaseUnknown). The error names the first offending review.
func Validate(targets []Target) error {
	if len(targets) == 0 {
		return fmt.Errorf("no landed reviews to revert")
	}
	for _, t := range targets {
		if t.Status != "landed" || t.LandedSHA == "" {
			return fmt.Errorf("%s is not landed (status %q); only landed reviews can be reverted", t.ReviewID, t.Status)
		}
		if t.IsRange() && t.LandedBaseSHA == "" {
			return baseUnknownError{fmt.Sprintf("%s landed via rebase, and the commits below its landed commit %s do not match the review's own "+
				"(a commit may have been dropped when it landed), so where its change starts is unknown - revert it manually",
				t.ReviewID, shortSHA(t.LandedSHA))}
		}
	}
	return nil
}

// baseUnknownError is Validate's refusal of a rebase land with an unknown
// base: it reads as its sentence alone and matches ErrBaseUnknown.
type baseUnknownError struct{ msg string }

func (e baseUnknownError) Error() string { return e.msg }
func (e baseUnknownError) Unwrap() error { return ErrBaseUnknown }

// RangeMessage is the message of the one commit that reverts a rebase
// land's range, worded like git's own revert of a squash commit, whose
// subject is the review's title.
func RangeMessage(t Target) string {
	return fmt.Sprintf("Revert \"%s\"\n\nThis reverts commits %s..%s.\n", t.Title, t.LandedBaseSHA, t.LandedSHA)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// BranchName builds the default revert branch name from the target review
// ids: "revert-" followed by the ids lowercased, sorted ascending, and joined
// with dashes. Sorting makes the name independent of revert order.
func BranchName(targets []Target) string {
	ids := make([]string, 0, len(targets))
	for _, t := range targets {
		ids = append(ids, strings.ToLower(t.ReviewID))
	}
	sort.Slice(ids, func(i, j int) bool {
		return ReviewIDNum(ids[i]) < ReviewIDNum(ids[j])
	})
	return "revert-" + strings.Join(ids, "-")
}

// ReviewTitle is the title of the review that reverts a review titled
// title.
func ReviewTitle(title string) string { return "Revert: " + title }

// ReviewIDNum extracts the numeric part of an "R<n>" id, or -1 when it doesn't
// match, so ordering degrades deterministically instead of panicking.
func ReviewIDNum(id string) int {
	digits := strings.TrimLeft(strings.ToUpper(id), "R")
	n, err := strconv.Atoi(digits)
	if err != nil {
		return -1
	}
	return n
}

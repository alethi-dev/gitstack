package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Requested reviewers (docs/design/2026-12-09-review-reviewers.md, Stacks).
//
// A stack has a reviewer list (stack_reviewers), and each review may
// override it: an add requests someone on that review only, a remove
// leaves out someone the stack's list names. A review's reviewers are the
// stack's list, minus its removes, plus its adds. The record keeps that
// result in ReviewerULIDs (people) and ReviewerGroups (groups), so every
// reader of a review's reviewers reads it as before, and keeps its
// overrides in ReviewerOverrides.
//
// The lists change by edits, never by recomputing them from scratch: a
// record's list also holds entries from before the stack list existed and
// the reviewers a GitHub pull request requested, and an edit leaves those
// alone.

// Reviewer keys name a requested reviewer: a user's ULID, or a group key.
const (
	// GroupKeyOwners is the repo's owners: its owner, owner collaborators
	// and, on an organization's repo, the org's owners and admins.
	GroupKeyOwners = "owners"
	// policyGroupPrefix starts the key of a named group() in the repo's
	// policy.star.
	policyGroupPrefix = "policy:"
)

// Override ops (Review.ReviewerOverrides).
const (
	OverrideAdd    = "add"
	OverrideRemove = "remove"
)

// Reviewer edit scopes.
const (
	ScopeStack  = "stack"
	ScopeReview = "review"
)

// maxGroupName caps a policy group's name in a key.
const maxGroupName = 100

// PolicyGroupKey is the key of the policy.star group() named name.
func PolicyGroupKey(name string) string {
	return policyGroupPrefix + name
}

// PolicyGroupName is the group() name a policy group key names; ok is
// false for any other key.
func PolicyGroupName(key string) (string, bool) {
	name, ok := strings.CutPrefix(key, policyGroupPrefix)
	return name, ok && name != ""
}

// ValidGroupKey reports whether key is a group key: GroupKeyOwners, or a
// policy group's key with a name of printable text.
func ValidGroupKey(key string) bool {
	if key == GroupKeyOwners {
		return true
	}
	name, ok := PolicyGroupName(key)
	if !ok || len(name) > maxGroupName {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// IsGroupKey reports whether key names a group rather than a person.
func IsGroupKey(key string) bool {
	return ValidGroupKey(key)
}

// ValidReviewerKey reports whether key may be stored as a reviewer key: a
// user's ULID or a group key.
func ValidReviewerKey(key string) bool {
	return ulid.Valid(key) || ValidGroupKey(key)
}

// StackReviewer is one entry of a stack's reviewer list.
type StackReviewer struct {
	Key     string
	AddedBy string // "" for an entry the server added
	AddedAt time.Time
}

// StackReviewerKeys is the key of each of list, in order.
func StackReviewerKeys(list []StackReviewer) []string {
	out := make([]string, len(list))
	for i, r := range list {
		out[i] = r.Key
	}
	return out
}

// HasReviewer reports whether r requests key: a group in ReviewerGroups,
// a person among ReviewerULIDs, spelled as key or as one of spellings.
func (r *Review) HasReviewer(key string, spellings ...string) bool {
	if IsGroupKey(key) {
		return slices.Contains(r.ReviewerGroups, key)
	}
	for _, e := range r.ReviewerULIDs {
		if e == key || slices.Contains(spellings, e) {
			return true
		}
	}
	return false
}

// addReviewer requests key on r, noting when; it reports whether r
// changed.
func (r *Review) addReviewer(key string, spellings []string, at time.Time) bool {
	if r.HasReviewer(key, spellings...) {
		return false
	}
	if IsGroupKey(key) {
		r.ReviewerGroups = append(r.ReviewerGroups, key)
	} else {
		r.ReviewerULIDs = append(r.ReviewerULIDs, key)
	}
	if r.ReviewerRequestedAt == nil {
		r.ReviewerRequestedAt = map[string]string{}
	}
	r.ReviewerRequestedAt[key] = at.UTC().Format(time.RFC3339)
	return true
}

// removeReviewer drops key, and every other spelling of the same person,
// from r; it reports whether r changed.
func (r *Review) removeReviewer(key string, spellings []string) bool {
	changed := false
	if IsGroupKey(key) {
		n := len(r.ReviewerGroups)
		r.ReviewerGroups = slices.DeleteFunc(r.ReviewerGroups, func(g string) bool { return g == key })
		changed = len(r.ReviewerGroups) != n
	} else {
		n := len(r.ReviewerULIDs)
		r.ReviewerULIDs = slices.DeleteFunc(r.ReviewerULIDs, func(e string) bool { return e == key || slices.Contains(spellings, e) })
		changed = len(r.ReviewerULIDs) != n
	}
	if len(r.ReviewerULIDs) == 0 {
		r.ReviewerULIDs = nil
	}
	if len(r.ReviewerGroups) == 0 {
		r.ReviewerGroups = nil
	}
	delete(r.ReviewerRequestedAt, key)
	for _, s := range spellings {
		delete(r.ReviewerRequestedAt, s)
	}
	if len(r.ReviewerRequestedAt) == 0 {
		r.ReviewerRequestedAt = nil
	}
	return changed
}

// setOverride sets r's override of key to op, "" to clear it; it reports
// whether r changed.
func (r *Review) setOverride(key, op string) bool {
	if r.ReviewerOverrides[key] == op {
		return false
	}
	if op == "" {
		delete(r.ReviewerOverrides, key)
		if len(r.ReviewerOverrides) == 0 {
			r.ReviewerOverrides = nil
		}
		return true
	}
	if r.ReviewerOverrides == nil {
		r.ReviewerOverrides = map[string]string{}
	}
	r.ReviewerOverrides[key] = op
	return true
}

// ReviewerEdit is one change to the reviewers of a stack or a review.
type ReviewerEdit struct {
	// ReviewID is the review the change was made on.
	ReviewID string
	// Scope is ScopeStack (the stack's list, and every open review of the
	// stack that does not override the key) or ScopeReview (ReviewID
	// alone, as an override).
	Scope string
	// Add and Remove are reviewer keys: ULIDs and group keys.
	Add, Remove []string
	// Spellings are, per person key of Remove, the other entries naming
	// the same person (a handle stored before entries were ULIDs), which
	// a removal drops too.
	Spellings map[string][]string
	// Reset drops ReviewID's overrides, putting it back on the stack's
	// list.
	Reset bool
	// ActorULID is who made the change.
	ActorULID string
	// MayRemove reports whether the actor may take reviewers off rev; nil
	// allows every removal.
	MayRemove func(rev *Review) bool
}

// Reasons a reviewer edit skipped a review (SkippedReviewer.Reason).
const (
	// SkipReviewersPolicy: the review's policy returns reviewers(), and
	// the actor may not remove its reviewers.
	SkipReviewersPolicy = "reviewers_policy"
	// SkipGitHub: GitHub requested the reviewer on the pull request; it
	// is removed there.
	SkipGitHub = "github"
	// SkipOverride: the review overrides the key, so a stack change
	// leaves it as it is.
	SkipOverride = "override"
)

// SkippedReviewer is a review a reviewer edit left as it was for one key.
type SkippedReviewer struct {
	ReviewID string `json:"review_id"`
	Key      string `json:"reviewer"`
	Reason   string `json:"reason"`
}

// ReviewerEditResult is what a reviewer edit did: the reviews whose
// reviewers changed, and those it left as they were, each with why.
type ReviewerEditResult struct {
	Changed []string
	Skipped []SkippedReviewer
	// Review is the record of the review the change was made on, as it
	// stands after the change.
	Review *Review
}

// ErrReviewNotOpen refuses a reviewer change on a review that landed or
// was abandoned: its reviewers are history.
var ErrReviewNotOpen = errors.New("reviewstore: the review is not open")

// ErrRemoveRefused refuses a review-scope removal the actor may not
// make, or one of a reviewer GitHub requested.
type ErrRemoveRefused struct {
	Key, Reason string
}

func (e *ErrRemoveRefused) Error() string {
	if e.Reason == SkipGitHub {
		return "GitHub requested " + e.Key + " on the pull request; remove them there"
	}
	return "the review's policy requires its requested reviewers, so only a repo admin removes them"
}

// EditReviewers applies e in w's unit of work: the stack's list and the
// records of the stack's open reviews (stack, bottom first, as OpenStack
// reads it; ReviewID must be among them). Every record it changes is
// saved, compared on its version.
func EditReviewers(ctx context.Context, w Writer, stack []Record, e ReviewerEdit) (ReviewerEditResult, error) {
	var res ReviewerEditResult
	at := -1
	for i := range stack {
		if stack[i].Review.ReviewID == e.ReviewID {
			at = i
		}
	}
	if at < 0 {
		return res, ErrReviewNotOpen
	}
	branch := stack[at].Review.BranchName
	list, err := w.StackReviewers(ctx, branch)
	if err != nil {
		return res, err
	}
	inList := StackReviewerKeys(list)
	now := time.Now()
	changed := make([]bool, len(stack))
	mayRemove := func(r *Review) bool { return e.MayRemove == nil || e.MayRemove(r) }
	skip := func(r *Review, key, reason string) {
		res.Skipped = append(res.Skipped, SkippedReviewer{ReviewID: r.ReviewID, Key: key, Reason: reason})
	}
	// remove takes key off r, or says why it can't: GitHub's reviewers
	// stay, and so do the reviewers of a review the actor may not edit
	// that way.
	remove := func(r *Review, key string) (string, bool) {
		spellings := e.Spellings[key]
		if !r.HasReviewer(key, spellings...) {
			return "", true
		}
		if slices.Contains(r.GitHubReviewerULIDs, key) || slices.ContainsFunc(spellings, func(s string) bool { return slices.Contains(r.GitHubReviewerULIDs, s) }) {
			return SkipGitHub, false
		}
		if !mayRemove(r) {
			return SkipReviewersPolicy, false
		}
		r.removeReviewer(key, spellings)
		return "", true
	}
	self := stack[at].Review
	switch e.Scope {
	case ScopeStack:
		for _, key := range e.Add {
			if !slices.Contains(inList, key) {
				if err := w.AddStackReviewer(ctx, branch, key, e.ActorULID); err != nil {
					return res, err
				}
				inList = append(inList, key)
			}
			changed[at] = self.setOverride(key, "") || changed[at]
			for i := range stack {
				r := stack[i].Review
				if r.ReviewerOverrides[key] == OverrideRemove {
					skip(r, key, SkipOverride)
					continue
				}
				changed[i] = r.addReviewer(key, nil, now) || changed[i]
			}
		}
		for _, key := range e.Remove {
			if slices.Contains(inList, key) {
				if err := w.RemoveStackReviewer(ctx, branch, key); err != nil {
					return res, err
				}
				inList = slices.DeleteFunc(inList, func(k string) bool { return k == key })
			}
			changed[at] = self.setOverride(key, "") || changed[at]
			for i := range stack {
				r := stack[i].Review
				if r.ReviewerOverrides[key] == OverrideAdd {
					skip(r, key, SkipOverride)
					continue
				}
				had := r.HasReviewer(key, e.Spellings[key]...)
				reason, ok := remove(r, key)
				if !ok {
					// It stays on this review only, so the review's list
					// still reads as the stack's plus its overrides.
					r.setOverride(key, OverrideAdd)
					changed[i] = true
					skip(r, key, reason)
					continue
				}
				changed[i] = had || changed[i]
			}
		}
	case ScopeReview:
		for _, key := range e.Add {
			c := false
			switch {
			case self.ReviewerOverrides[key] == OverrideRemove:
				c = self.setOverride(key, "")
			case !slices.Contains(inList, key):
				c = self.setOverride(key, OverrideAdd)
			}
			c = self.addReviewer(key, nil, now) || c
			changed[at] = c || changed[at]
		}
		for _, key := range e.Remove {
			c := self.HasReviewer(key, e.Spellings[key]...)
			if reason, ok := remove(self, key); !ok {
				return res, &ErrRemoveRefused{Key: key, Reason: reason}
			}
			switch {
			case self.ReviewerOverrides[key] == OverrideAdd:
				c = self.setOverride(key, "") || c
			case slices.Contains(inList, key):
				c = self.setOverride(key, OverrideRemove) || c
			}
			changed[at] = c || changed[at]
		}
	default:
		return res, errors.New("reviewstore: unknown reviewer scope " + e.Scope)
	}
	if e.Reset {
		keys := make([]string, 0, len(self.ReviewerOverrides))
		for k := range self.ReviewerOverrides {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, key := range keys {
			switch self.ReviewerOverrides[key] {
			case OverrideAdd:
				if reason, ok := remove(self, key); !ok {
					skip(self, key, reason)
					continue
				}
			case OverrideRemove:
				if slices.Contains(inList, key) {
					self.addReviewer(key, nil, now)
				}
			}
			self.setOverride(key, "")
			changed[at] = true
		}
	}
	for i := range stack {
		if !changed[i] {
			continue
		}
		r := stack[i].Review
		r.MarkEdited(now)
		v, err := w.SaveReview(ctx, r, stack[i].Version)
		if err != nil {
			return res, err
		}
		stack[i].Version = v
		res.Changed = append(res.Changed, r.ReviewID)
	}
	res.Review = self
	return res, nil
}

// SeedReviewers requests the reviewers of rev's stack's list on rev, a
// review about to be created: a review carved later starts from the
// stack's list, without any other review's overrides.
func SeedReviewers(ctx context.Context, rd Reader, rev *Review) error {
	list, err := rd.StackReviewers(ctx, rev.BranchName)
	if err != nil {
		return err
	}
	now := time.Now()
	for _, r := range list {
		rev.addReviewer(r.Key, nil, now)
	}
	return nil
}

// FrequentReviewers is who approved an author's recent reviews
// (Reader.FrequentReviewers).
type FrequentReviewers struct {
	// Reviews is how many of the author's reviews were read.
	Reviews int
	// LGTMs is, per reviewer, on how many of them they hold an LGTM.
	LGTMs map[string]int
}

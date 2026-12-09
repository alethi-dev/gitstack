package policy

import (
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Self-approval of agent work (docs/design/2026-12-08-agent-authored-reviews.md):
// an agent's token is its person's account, so the person is the author
// of every review their agent pushes, and an author's LGTM never counts.
// A policy.star requirement that says lgtms(..., by = HUMANS, self = True)
// counts it anyway when the person approved as a person (not with the
// agent's token) and every content patchset their account pushed came
// from an agent token.

// AgentOnlyAuthors lists the accounts that pushed content to rev only
// with an agent's token: each pushed at least one content patchset (as
// ReviewAuthors counts them: no rebase, no abandon's absorb), every one
// of them with an agent token. An account in prAuthors (a pull request's
// author, or an author of a review an abandon absorbed, whose pushes
// GitStack does not judge here) is never one; nor is an AuthorULID that
// pushed no content.
func AgentOnlyAuthors(rev *store.Review, prAuthors []string) []string {
	if rev == nil {
		return nil
	}
	var order []string
	byHand := map[string]bool{}
	for _, ps := range rev.Patchsets {
		if ps.Kind == store.PatchsetKindRebase || strings.HasPrefix(ps.BranchPushID, AbandonAbsorbPushIDPrefix) || ps.PushedByULID == "" {
			continue
		}
		if _, seen := byHand[ps.PushedByULID]; !seen {
			order = append(order, ps.PushedByULID)
		}
		byHand[ps.PushedByULID] = byHand[ps.PushedByULID] || !ps.PushedByAgent
	}
	var out []string
	for _, ulid := range order {
		if !byHand[ulid] && !containsULID(prAuthors, ulid) {
			out = append(out, ulid)
		}
	}
	return out
}

// selfApproves reports whether reviewer's LGTM l counts as a
// self-approval: they are an agent-only author of the review and gave it
// as a person, in the browser or with a person's CLI token, never with an
// agent's token (or as the system).
func (j *scriptJudge) selfApproves(reviewer string, l *projection.LGTM) bool {
	return containsULID(j.agentOnly, reviewer) && (l == nil || (l.ClientKind != clientKindAgent && l.ClientKind != clientKindSystem))
}

// excluded reports whether reviewer's LGTM (l, nil for one they could
// still give) is left out as an author's for a requirement, self being
// its self = True.
func (j *scriptJudge) excluded(reviewer string, l *projection.LGTM, self bool) bool {
	return containsULID(j.authors, reviewer) && (!self || !j.selfApproves(reviewer, l))
}

// SelfApprovedHandles is st.SelfApproved as handles, for the review page
// and gs stack, through resolve (ApprovalInput.ResolveUser); an account
// resolve can't name, or a nil resolve, keeps its ULID.
func SelfApprovedHandles(st ApprovalStatus, resolve func(string) (string, string, bool)) []string {
	if len(st.SelfApproved) == 0 {
		return nil
	}
	out := make([]string, len(st.SelfApproved))
	for i, ulid := range st.SelfApproved {
		out[i] = ulid
		if resolve == nil {
			continue
		}
		if _, handle, ok := resolve(ulid); ok && handle != "" {
			out[i] = handle
		}
	}
	return out
}

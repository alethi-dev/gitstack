package stack

import (
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// signalCount is a per-review count (LGTMs, open threads) that may be unknown
// because the server did not report it. Zero and unknown are different facts:
// "no LGTMs yet" and "we were never told" must never render the same way. The
// zero value is unknown, so any path that forgets to set a count degrades to
// "?" instead of asserting a confident 0.
type signalCount struct {
	value int
	ok    bool
}

// fetched reports a successfully fetched count.
func fetched(n int) signalCount { return signalCount{value: n, ok: true} }

// unknownCount is the count of a signal whose fetch failed.
var unknownCount = signalCount{}

// Unknown reports whether the fetch behind this count failed.
func (c signalCount) Unknown() bool { return !c.ok }

// Value is the fetched count; it is meaningless when Unknown.
func (c signalCount) Value() int { return c.value }

type signals struct {
	ServerStatus    string // "open" | "landed" | "abandoned"
	HasLocalPending bool
	OpenThreads     signalCount
	LGTMs           signalCount
	// Approval is the server's approval-policy verdict; nil from a server
	// that does not send one, where one LGTM means ready.
	Approval *reviewclient.Approval
}

// unknownTag is the state of a review whose signals are unknown. It is
// deliberately not one of the confident tags: labelling a review [draft] on the
// strength of a count that never arrived is how the stack view ends up lying
// about state it never learned.
const unknownTag = "unknown"

// deriveTag follows the precedence locked in the plan vocabulary section.
//
// Facts that hold regardless of the fetched signals still win: a landed or
// abandoned review, unpushed local work, and a known-positive open thread
// count all decide the tag on their own. Only when the answer genuinely turns
// on a count we failed to fetch does the tag degrade to [unknown].
func deriveTag(s signals) string {
	switch s.ServerStatus {
	case "landed":
		return "merged"
	case "abandoned":
		return "abandoned"
	}
	if s.HasLocalPending {
		return "draft"
	}
	if !s.OpenThreads.Unknown() && s.OpenThreads.Value() > 0 {
		return "draft"
	}
	if s.OpenThreads.Unknown() || s.LGTMs.Unknown() {
		return unknownTag
	}
	if s.Approval != nil {
		if s.Approval.Approved {
			return "approved"
		}
		return "review"
	}
	if s.LGTMs.Value() >= 1 {
		return "approved"
	}
	return "review"
}

// approvalNote is what the row says an unapproved review still needs, when
// that is more than the plain one LGTM a row's empty metric already implies:
// "needs 1 more LGTM (1 of 2)", "waiting on dev2", "needs an owner's LGTM",
// one LGTM of a kind ("needs an LGTM (humans)"), or a pull
// request no LGTM can approve because its pusher is unknown.
func approvalNote(a *reviewclient.Approval) string {
	const plainLGTMNeeded = "needs an LGTM"
	if a == nil || a.Approved {
		return ""
	}
	if a.UnknownPusher {
		return a.Summary
	}
	// Listed one per line under the row: the row says what kind.
	if needs := policyNeeds(a); needs != nil {
		if slices.ContainsFunc(needs, func(n reviewclient.Need) bool { return n.Block }) {
			return "blocked by policy"
		}
		return "not approved"
	}
	// Judged by the server's words, not its counts: a policy.star review
	// can need one LGTM and still more ("needs an LGTM (humans)").
	if a.Summary == plainLGTMNeeded {
		return ""
	}
	return a.Summary
}

// policyNeeds is what an unapproved review lacks, for a line each under its
// row: only when it lacks more than one thing or a policy.star block stops
// it, which one note can't say; nil otherwise.
func policyNeeds(a *reviewclient.Approval) []reviewclient.Need {
	if a == nil || a.Approved {
		return nil
	}
	if len(a.Needs) > 1 || slices.ContainsFunc(a.Needs, func(n reviewclient.Need) bool { return n.Block }) {
		return a.Needs
	}
	return nil
}

// ownerLands reports whether the caller can land a review no one else can
// approve: the server says only its author could give what it lacks, and
// that the caller may land past the policy as an owner.
func ownerLands(a *reviewclient.Approval) bool {
	return a != nil && !a.Approved && a.Unmeetable && a.OwnerBypass
}

// approvedBy reports whether a review with lgtms meets the approval
// policy: a's verdict, or one LGTM from a server that sends none.
func approvedBy(lgtms signalCount, a *reviewclient.Approval) bool {
	if a != nil {
		return a.Approved
	}
	return lgtms.Value() >= 1
}

// approveHint is the next step for review id, which a's verdict says is
// not approved: who to ask for the LGTM it lacks, in the words a refused
// gs submit uses. "" when no LGTM would approve it: a policy.star block,
// a broken policy, a pull request whose pusher is unknown, or a review
// only its author could approve, such as the only owner's change to the
// policy (SoleOwnerFix), which they land themselves. A server with no verdict (nil) counts one
// LGTM from a writer or owner.
func approveHint(id string, a *reviewclient.Approval) string {
	if a == nil {
		return "ask a writer or owner to run gs review approve " + id
	}
	if a.Approved || a.Unmeetable || a.UnknownPusher || a.SoleOwnerFix {
		return ""
	}
	switch a.BlockedBy {
	case "no_lgtm":
		return "ask a writer or owner to run gs review approve " + id
	case "reviewers_pending":
		who := "the requested reviewers"
		if len(a.WaitingOn) > 0 {
			who = strings.Join(a.WaitingOn, ", ")
		}
		return "ask " + who + " to run gs review approve " + id
	case "owners_approval_required":
		return "ask a repo owner to run gs review approve " + id
	}
	return ""
}

// soleOwnerLands reports whether the caller, the repo's only owner, can
// land the review, their own change to an owner-controlled file, without
// another owner's LGTM: the server says so.
func soleOwnerLands(a *reviewclient.Approval) bool {
	return a != nil && !a.Approved && a.SoleOwnerFix
}

// openStateTag is the coarse tag for views that deliberately do not fetch the
// per-review signals. It reports only what the server status already says: an
// open review is in review. Callers must not use it where draft/approved matters.
func openStateTag(serverStatus string) string {
	switch serverStatus {
	case "landed":
		return "merged"
	case "abandoned":
		return "abandoned"
	}
	return "review"
}

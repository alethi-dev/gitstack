package server

import (
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// reviewChipState is the review header's status chip (views.reviewChip)
// for the first paint: the state the review bar's status button names,
// computed from the same aggregate by the same chain as reviewStatus in
// ui/widgets/action-panel/status.ts (its chip), so the chip and the bar
// never disagree. Once the action-panel island mounts it stamps the chip
// from its own status (headerChip.ts). The two are held together by
// ui/widgets/action-panel/fixtures/chip-states.json, which both test
// suites read: change one, change the other and the fixtures.
//
// The chain, as the bar's headline: landed; abandoned; a required check
// no builder can run (broken); per-review checks the policy waits on
// (provisional); the stack blocks the land (rebase, or blocked); the
// landing policy blocks it or is invalid (blocked); a required check
// fails (failing), or errored (errored); required checks expected but not
// reported (neutral), unless the review is a draft none of whose checks
// reported (they start when it is ready); the lane's CLA waits on its
// contributor (cla); approvals wait (need); the stack names no issue the
// policy needs, which the viewer may land past (blocked); checks run
// (running), wait for GitHub (syncing) or are held by a failing CLA
// (cla); a lane's CI waits on a maintainer's approval (approval); checks
// not run yet (neutral); else ready. A landed review the server reverted
// is "reverted", which only the server knows (reviewChipStateFor).
func reviewChipState(agg *aggregate.Aggregate) string {
	switch agg.Status {
	case store.StatusLanded:
		return "landed"
	case store.StatusAbandoned:
		return "abandoned"
	}
	caps := agg.Capabilities
	checks := chipChecksTone(agg)
	switch {
	case chipBroken(agg):
		return "broken"
	case agg.Approval != nil && len(agg.Approval.Pending) > 0:
		return "provisional"
	case !caps.IsPRSynced && chipStackBlocked(caps.LandBlockedBy):
		if *caps.LandBlockedBy == "needs_rebase" {
			return "rebase"
		}
		return "blocked"
	case chipPolicyBlocked(agg):
		return "blocked"
	case checks == "bad":
		if chipErrored(agg) > 0 {
			return "errored"
		}
		return "failing"
	case checks == "missing":
		return "neutral"
	case agg.CLA != nil && agg.CLA.Waiting:
		return "cla"
	case chipApprovalsWait(agg):
		return "need"
	case agg.IssueRequired:
		// The stack names no issue the policy needs; the viewer's owner
		// bypass may land it anyway (else the land is blocked above).
		return "blocked"
	case checks == "wait":
		return "running"
	case checks == "syncing":
		return "syncing"
	case checks == "claHeld":
		return "cla"
	case checks == "approval":
		return "approval"
	case checks == "idle":
		return "neutral"
	}
	return "ready"
}

// chipBroken mirrors status.ts's broken rows: a required check with a
// reason no builder can run it ("no builder named triage-bot").
func chipBroken(agg *aggregate.Aggregate) bool {
	if agg.Checks == nil {
		return false
	}
	for _, r := range agg.Checks.Required {
		if r.Reason != "" {
			return true
		}
	}
	return false
}

// chipErrored is how many required checks errored or timed out.
func chipErrored(agg *aggregate.Aggregate) int {
	n := 0
	if agg.Checks != nil {
		for _, r := range agg.Checks.Required {
			if r.State == "errored" {
				n++
			}
		}
	}
	return n
}

// reviewChipWord is the chip's word when it is the bar's headline (status.ts
// chipWord): how many checks errored, Policy broken, or what the verdict
// waits on; "" for the states whose word is fixed (views.reviewChipWords).
func reviewChipWord(agg *aggregate.Aggregate, state string) string {
	switch state {
	case "errored":
		if n := chipErrored(agg); n != 1 {
			return strconv.Itoa(n) + " checks errored"
		}
		return "1 check errored"
	case "broken":
		return "Policy broken"
	case "provisional":
		if agg.Verdict != "" {
			return agg.Verdict
		}
		return "Waiting on " + chipJoinNames(agg.Approval.Pending)
	}
	return ""
}

// chipJoinNames mirrors status.ts joinNames: "triage and lint".
func chipJoinNames(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// reviewChipStateFor is the chip for the page: the bar's state, or
// "reverted" for a landed review the server reverted.
func reviewChipStateFor(agg *aggregate.Aggregate, reverted bool) string {
	state := reviewChipState(agg)
	if state == "landed" && reverted {
		return "reverted"
	}
	return state
}

// chipStackBlocked mirrors status.ts stackBlocker: the land codes about
// the stack.
func chipStackBlocked(code *string) bool {
	if code == nil {
		return false
	}
	switch *code {
	case "needs_rebase", "behind_base_branch", "dependency_not_landed", "not_in_stack", "issue_required":
		return true
	}
	return false
}

// chipPolicyBlocked mirrors status.ts approvalsOf's blocked tone: the
// landing policy is invalid, the repo's policy.star blocks this review, or
// the review below that blocks the land.
func chipPolicyBlocked(agg *aggregate.Aggregate) bool {
	if agg.Approval != nil && agg.Approval.PolicyBlocked {
		return true
	}
	code := agg.Capabilities.LandBlockedBy
	return code != nil && (*code == reviewpolicy.CodePolicyBlocked || *code == reviewpolicy.CodePolicyInvalid)
}

// chipOpenStack mirrors status.ts openStack: the stack's open reviews
// bottom first (the manifest rows the aggregate judges), else just this
// review.
func chipOpenStack(agg *aggregate.Aggregate) []string {
	var rows []string
	if agg.Manifest != nil {
		for _, r := range agg.Manifest.Reviews {
			if _, judged := agg.StackApproved[r.ReviewID]; judged || r.ReviewID == agg.ReviewID {
				rows = append(rows, r.ReviewID)
			}
		}
	}
	if len(rows) == 0 {
		return []string{agg.ReviewID}
	}
	return rows
}

// chipApprovalsWait mirrors status.ts approvalsOf's tone for an open
// review: waiting unless it and every open review below it are approved.
func chipApprovalsWait(agg *aggregate.Aggregate) bool {
	stack := chipOpenStack(agg)
	if i := slices.Index(stack, agg.ReviewID); i >= 0 {
		for _, id := range stack[:i] {
			if approved, judged := agg.StackApproved[id]; judged && !approved {
				return true
			}
		}
	}
	return agg.Approval != nil && !agg.Approval.Approved
}

// chipChecksTone mirrors status.ts checksOf's tone, with withCLA's: "ok",
// "bad", "wait", "missing", "idle", and the flags status.ts sets beside a
// tone: "syncing" (wait for GitHub), "approval" (idle until a maintainer
// approves a lane's CI) and "claHeld" (green checks held by a failing CLA).
func chipChecksTone(agg *aggregate.Aggregate) string {
	tone := chipRequiredChecksTone(agg)
	// A failing CLA check holds otherwise green checks at waiting.
	if tone == "ok" && agg.CLA != nil && agg.CLA.State == "failing" {
		return "claHeld"
	}
	if chipDraftCollapsed(agg, tone) {
		return "idle"
	}
	return tone
}

// chipDraftCollapsed mirrors status.ts draftChecks: an open review above
// its stack's ready line whose required checks have none reported has
// them start when it is ready (idle), unless they wait on a maintainer's
// approval of a lane's CI.
func chipDraftCollapsed(agg *aggregate.Aggregate, tone string) bool {
	if agg.Status != store.StatusOpen || agg.Ready || agg.Checks == nil || len(agg.Checks.Required) == 0 ||
		tone == "approval" {
		return false
	}
	for _, r := range agg.Checks.Required {
		if r.State != "missing" {
			return false
		}
	}
	return true
}

func chipRequiredChecksTone(agg *aggregate.Aggregate) string {
	c := agg.Checks
	if c == nil || c.State == "disabled" || c.State == "success" {
		return "ok"
	}
	switch c.State {
	case "failure":
		return "bad"
	case "pending":
		return "wait"
	}
	caps := agg.Capabilities
	if caps.MirrorPending {
		return "syncing"
	}
	var ciRequested bool
	for _, t := range caps.LandTargets {
		if t.ReviewID == agg.ReviewID {
			ciRequested = t.CIRequested
			break
		}
	}
	lane, live, cancelled := chipLaneCI(agg)
	stack := chipOpenStack(agg)
	top := stack[len(stack)-1]
	unapproved := lane && top == agg.ReviewID && !live && (cancelled || !ciRequested)
	switch {
	case unapproved && (caps.CanApproveCI || !caps.CanWrite):
		return "approval"
	case ciRequested, caps.ChecksStarted, live:
		return "idle"
	}
	var missing, reported int
	for _, r := range c.Required {
		switch r.State {
		case "missing":
			missing++
		case "passing", "failing", "running":
			reported++
		}
	}
	if (caps.CanRunChecks || caps.LaneStartsCI) && missing == len(c.Required) {
		return "idle"
	}
	if top != agg.ReviewID && reported == 0 {
		return "idle"
	}
	return "missing"
}

// chipLaneCI mirrors laneCI.ts laneCIOf: whether the review is on a
// contributor's lane or is a pull request's, and whether its CI approval
// stands on (live) or was
// cancelled on the latest tip.
func chipLaneCI(agg *aggregate.Aggregate) (lane, live, cancelled bool) {
	lane = strings.HasPrefix(agg.BranchName, "@") || agg.Origin == "github-pr"
	a := agg.Capabilities.CIApproval
	if a == nil || len(agg.Patchsets) == 0 {
		return lane, false, false
	}
	tip := agg.Patchsets[len(agg.Patchsets)-1].TipSHA
	if tip == "" || a.Tip != tip {
		return lane, false, false
	}
	return lane, a.CancelledBy == "", a.CancelledBy != ""
}

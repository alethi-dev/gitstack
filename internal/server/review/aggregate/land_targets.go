package aggregate

import (
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// LandTarget is one stack prefix the caller could land from this review's
// page: the review it lands up to (any open review in the stack, above or
// below this one), how many reviews that takes, and whether it is landable
// right now. The review bar's Land menu lists one row per target, so an
// author can land the approved lower part of a stack while the top is still
// blocked, or land through the top from a mid-stack review. CI runs only on
// the branch head, so a mid-stack review's own prefix is never tested and
// landing through the top is usually the only prefix that can pass checks.
type LandTarget struct {
	ReviewID    string `json:"review_id"`
	Title       string `json:"title"`
	ReviewCount int    `json:"review_count"`
	// TipSHA is the tip of the review's latest patchset, the commit a land
	// through it merges for that review and what the land's expected_tips
	// names it by.
	TipSHA  string `json:"tip_sha"`
	CanLand bool   `json:"can_land"`
	// LandBlockedBy uses the same codes as Capabilities.LandBlockedBy, and
	// LandApproval details an approval code, as Capabilities.LandApproval.
	LandBlockedBy *string       `json:"land_blocked_by"`
	LandApproval  *LandApproval `json:"land_approval,omitempty"`
	// ChecksState and FailingChecks carry the required-checks verdict for the
	// target's tip once the HTTP layer applies it (ApplyLandTargetChecks);
	// empty until then.
	ChecksState   string   `json:"checks_state,omitempty"`
	FailingChecks []string `json:"failing_checks,omitempty"`
	// CanRunCI and CIRequested describe on-demand CI for the target's tip
	// once the HTTP layer applies them (ApplyLandTargetCI). CanRunCI: the
	// target is blocked only by checks_missing, its tip is not the branch
	// head (which CI covers on every push), and the repo mirrors to GitHub,
	// so a CI run can be requested for it (POST .../reviews/{id}/ci).
	// CIRequested: a CI run was already requested for this exact tip.
	CanRunCI    bool `json:"can_run_ci,omitempty"`
	CIRequested bool `json:"ci_requested,omitempty"`
}

// landTargetsForStack evaluates landCapabilityForStack once per open review
// in rev's stack, from the top down to the bottom. It returns nil when rev is
// not an open review in the stack.
func landTargetsForStack(
	rev *store.Review,
	currentLGTMs map[string]projection.LGTM,
	siblings []*store.Review,
	stackLGTMs map[string]map[string]projection.LGTM,
	canWrite bool,
	canLandReview func(*store.Review) bool,
	approval approvalFunc,
) []LandTarget {
	if rev == nil || rev.Status != store.StatusOpen {
		return nil
	}
	open := stackOpenReviews(rev, siblings)
	at := -1
	for i, r := range open {
		if r.ReviewID == rev.ReviewID {
			at = i
		}
	}
	if at < 0 {
		return nil
	}
	// Each target is judged with its own LGTM state; the page review's state
	// is the only one not already in stackLGTMs when the caller passed none.
	withCurrent := map[string]map[string]projection.LGTM{rev.ReviewID: currentLGTMs}
	for id, state := range stackLGTMs {
		withCurrent[id] = state
	}
	targets := make([]LandTarget, 0, len(open))
	for i := len(open) - 1; i >= 0; i-- {
		target := open[i]
		t := LandTarget{ReviewID: target.ReviewID, Title: target.Title}
		if n := len(target.Patchsets); n > 0 {
			t.TipSHA = target.Patchsets[n-1].TipSHA
		}
		count, blockedBy, blocking := landCapabilityForStack(target, withCurrent[target.ReviewID], siblings, withCurrent,
			canLandReview, approval)
		switch {
		case blockedBy != "":
			t.LandBlockedBy = strPtr(blockedBy)
			t.ReviewCount = i + 1
			if blocking != nil {
				t.LandApproval = landApprovalOf(blocking.ReviewID, blocking.Status)
			}
		case !canWrite:
			t.LandBlockedBy = strPtr("forbidden")
			t.ReviewCount = i + 1
		default:
			t.CanLand = true
			t.ReviewCount = count
		}
		targets = append(targets, t)
	}
	return targets
}

// ApplyLandTargetChecks gates each land target on the required checks for
// its tip, the same way the HTTP layer gates Capabilities.CanLand. results
// is keyed by target review id; a target with no result is left as is. The
// targets are copied first: the receiver is usually a value copy of a
// process-cached aggregate, and the slice would otherwise still be shared.
func (c *Capabilities) ApplyLandTargetChecks(results map[string]checkpolicy.Result) {
	if len(c.LandTargets) == 0 {
		return
	}
	c.LandTargets = append([]LandTarget(nil), c.LandTargets...)
	for i := range c.LandTargets {
		t := &c.LandTargets[i]
		res, ok := results[t.ReviewID]
		if !ok {
			continue
		}
		t.ChecksState = string(res.State)
		t.FailingChecks = res.Failing
		if !t.CanLand {
			continue
		}
		if code := checkpolicy.LandBlocker(res); code != "" {
			t.CanLand = false
			t.LandBlockedBy = strPtr(code)
		}
	}
}

// ApplyLandTargetCI sets each land target's CanRunCI and CIRequested. Call it
// after ApplyLandTargetChecks, whose checks_missing verdict it builds on. m
// supplies the target tips and the branch head; mirrored reports whether the
// repo mirrors to GitHub; requested maps review id to its requested tip. The
// targets are copied first, as in ApplyLandTargetChecks.
func (c *Capabilities) ApplyLandTargetCI(m *manifest.Manifest, mirrored bool, requested map[string]string) {
	if len(c.LandTargets) == 0 || m == nil {
		return
	}
	tips := make(map[string]string, len(m.Reviews))
	for _, row := range m.Reviews {
		tips[row.ReviewID] = row.TipSHA
	}
	c.LandTargets = append([]LandTarget(nil), c.LandTargets...)
	for i := range c.LandTargets {
		t := &c.LandTargets[i]
		tip := tips[t.ReviewID]
		if tip == "" {
			continue
		}
		t.CIRequested = requested[t.ReviewID] == tip
		t.CanRunCI = mirrored && tip != m.BranchTip &&
			t.LandBlockedBy != nil && *t.LandBlockedBy == "checks_missing"
	}
}

// LandTargetCheckResults evaluates each land target's policy (policyFor, by
// the target's review id) against its tip (from the branch manifest).
// checksFor loads the reported checks for a set of commits; it is only
// called for the targets whose policy is enabled, and may be nil when no
// check source is configured (every enabled target then reads as missing).
// requested is the repo's builders and their requests on the targets'
// tips, which a policy.star's checks gate on (checkpolicy.EvaluateFor).
// It returns the results keyed by target review id, for
// ApplyLandTargetChecks, and in target order, for response ETags.
func LandTargetCheckResults(
	agg *Aggregate,
	policyFor func(reviewID string) checkpolicy.Policy,
	checksFor func(shas []string) (map[string][]checks.Check, error),
	requested checks.BuilderRequests,
) (map[string]checkpolicy.Result, []checkpolicy.Result, error) {
	if agg == nil || len(agg.Capabilities.LandTargets) == 0 {
		return nil, nil, nil
	}
	targets := agg.Capabilities.LandTargets
	tips := map[string]string{}
	if agg.Manifest != nil {
		for _, row := range agg.Manifest.Reviews {
			tips[row.ReviewID] = row.TipSHA
		}
	}
	byCommit := map[string][]checks.Check{}
	if checksFor != nil {
		var shas []string
		for _, t := range targets {
			if tip := tips[t.ReviewID]; tip != "" && policyFor(t.ReviewID).Enabled {
				shas = append(shas, tip)
			}
		}
		if len(shas) > 0 {
			var err error
			if byCommit, err = checksFor(shas); err != nil {
				return nil, nil, err
			}
		}
	}
	byID := make(map[string]checkpolicy.Result, len(targets))
	ordered := make([]checkpolicy.Result, 0, len(targets))
	for _, t := range targets {
		res := checkpolicy.Result{State: checkpolicy.StateDisabled}
		tip := tips[t.ReviewID]
		policy := policyFor(t.ReviewID)
		switch {
		case !policy.Enabled:
		case tip == "" || (checksFor == nil && !policy.Requested()):
			res = checkpolicy.Result{State: checkpolicy.StateMissing}
		default:
			res = checkpolicy.EvaluateFor(policy, byCommit[tip], requested, tip)
		}
		byID[t.ReviewID] = res
		ordered = append(ordered, res)
	}
	return byID, ordered, nil
}

package reviewclient

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// A contributor's lane runs CI only when a maintainer approves it, on one
// tip (docs/design/2026-11-24-lane-ci-approval.md). The review's
// capabilities say where that stands for the caller; these types read
// them.

// CIApproval is a writer's approval of CI on one tip of a lane review:
// who approved (a handle), the tip and the patchset it was, and who
// withdrew it with a cancel ("" while it stands).
type CIApproval struct {
	By          string `json:"by"`
	Tip         string `json:"tip"`
	Patchset    int    `json:"patchset"`
	CancelledBy string `json:"cancelled_by,omitempty"`
}

// CIFile is a file a lane's change touches that CI setup reads, with its
// added and removed lines.
type CIFile struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

// CICapabilities is the CI part of a review's capabilities.
type CICapabilities struct {
	// CanWrite: the caller may write the repo (a maintainer).
	CanWrite bool `json:"can_write"`
	// CanApproveCI: the caller may approve CI on the lane's latest tip,
	// which has not run yet.
	CanApproveCI bool `json:"can_approve_ci"`
	// CIApproval is the lane review's newest approval, on whichever tip.
	CIApproval *CIApproval `json:"ci_approval"`
	// CIFiles are, with CanApproveCI, the CI setup files the approval runs
	// in the contributor's version.
	CIFiles         []CIFile `json:"ci_files"`
	CanCancelChecks bool     `json:"can_cancel_checks"`
}

// LaneCIState is where CI stands on the open top review of a lane.
type LaneCIState string

const (
	// LaneCINone: nothing to say (CI ran, or is not the lane's to approve).
	LaneCINone LaneCIState = ""
	// LaneCINeedsApproval: CI has not run on the latest tip, and the
	// caller may approve it.
	LaneCINeedsApproval LaneCIState = "needs_approval"
	// LaneCIWaiting: CI has not run on the latest tip, and the caller
	// cannot approve it: a maintainer has to.
	LaneCIWaiting LaneCIState = "waiting_on_maintainer"
	// LaneCIApproved: a maintainer approved CI on the latest tip.
	LaneCIApproved LaneCIState = "approved"
)

// ApprovedAt reports whether an approval that still stands covers tip.
func (c CICapabilities) ApprovedAt(tip string) bool {
	a := c.CIApproval
	return a != nil && tip != "" && a.Tip == tip && a.CancelledBy == ""
}

// ReviewCI is what a review says about its CI (GET .../reviews/{id}):
// the caller's CI capabilities, its patchsets, the state of its required
// checks, and its stack's manifest.
type ReviewCI struct {
	ReviewID     string         `json:"review_id"`
	BranchName   string         `json:"branch_name"`
	Status       string         `json:"status"`
	Capabilities CICapabilities `json:"capabilities"`
	Patchsets    []Patchset     `json:"patchsets"`
	Checks       *struct {
		State string `json:"state"`
	} `json:"checks"`
	Manifest *manifest.Manifest `json:"manifest"`
}

// LaneCI says where CI stands on the review: something only for the open
// top review of a contributor's lane, where CI runs on a maintainer's
// approval.
func (r *ReviewCI) LaneCI() LaneCIState {
	if r == nil || !stackref.IsLaneKey(r.BranchName) || r.Status != "open" {
		return LaneCINone
	}
	if m := r.Manifest; m == nil || len(m.Reviews) == 0 || m.Reviews[len(m.Reviews)-1].ReviewID != r.ReviewID {
		return LaneCINone
	}
	c := r.Capabilities
	switch {
	case c.CanApproveCI:
		return LaneCINeedsApproval
	case c.ApprovedAt(r.LatestTip()):
		return LaneCIApproved
	case !c.CanWrite && r.ChecksState() == "missing":
		return LaneCIWaiting
	}
	return LaneCINone
}

// LatestTip is the review's latest patchset tip, "" for none.
func (r *ReviewCI) LatestTip() string {
	if r == nil || len(r.Patchsets) == 0 {
		return ""
	}
	return r.Patchsets[len(r.Patchsets)-1].TipSHA
}

// ChecksState is the required-check verdict on the latest tip, "" when the
// server sent none.
func (r *ReviewCI) ChecksState() string {
	if r == nil || r.Checks == nil {
		return ""
	}
	return r.Checks.State
}

// FetchReviewCI reads one review's CI state (GET .../reviews/{id}).
func FetchReviewCI(ctx context.Context, c *Client, repo, reviewID string) (*ReviewCI, error) {
	var out ReviewCI
	if err := c.Do(ctx, "GET", "/repos/"+repo+"/reviews/"+reviewID, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

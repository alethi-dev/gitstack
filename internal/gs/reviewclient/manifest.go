package reviewclient

import (
	"context"
	"fmt"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/objectid"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

type Patchset struct {
	Num  int    `json:"num"`
	Kind string `json:"kind"`
	// TipSHA and CommitSHAs are the patchset's commits. The server pins every
	// patchset tip, so these commits stay recoverable after a restack.
	TipSHA     string   `json:"tip_sha,omitempty"`
	CommitSHAs []string `json:"commit_shas,omitempty"`
	// PushedBy is who pushed the patchset: on a contributor's lane, a
	// maintainer's edit is the maintainer's.
	PushedBy Identity `json:"pushed_by,omitzero"`
}

// Identity mirrors the server's Identity wire shape.
type Identity struct {
	ULID   string `json:"ulid"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

type ReviewSummary struct {
	ReviewID            string     `json:"review_id"`
	Title               string     `json:"title"`
	Status              string     `json:"status"` // open | landed | abandoned
	BranchName          string     `json:"branch_name"`
	BaseBranch          string     `json:"base_branch,omitempty"`
	PositionInStack     int        `json:"position_in_stack"`
	NeedsRebase         bool       `json:"needs_rebase,omitempty"`
	RebaseConflictFiles []string   `json:"rebase_conflict_files,omitempty"`
	RebaseOntoSHA       string     `json:"rebase_onto_sha,omitempty"`
	Author              Identity   `json:"author"`
	Patchsets           []Patchset `json:"patchsets"`
	Reviewers           []Identity `json:"reviewers"`
	ChecksState         string     `json:"checks_state,omitempty"`
	// LGTMCount and OpenThreads are populated only by
	// FetchBranchWithSignals. nil means the count is unknown: either it was
	// not requested, or the server could not produce it (including a server
	// too old to send the fields). Callers must render nil as unknown rather
	// than as zero.
	LGTMCount   *int `json:"lgtm_count"`
	OpenThreads *int `json:"open_threads"`
	// Approval is the repo's approval policy verdict, sent with the signals
	// by servers that have landing policy support; nil otherwise.
	Approval *Approval `json:"approval"`
	// Ready: the open review is at or below its stack's ready line. nil
	// from a server too old to have ready lines.
	Ready *bool `json:"ready"`
	// Verdict is the open review's status in the web's words ("Approved",
	// "Waiting on triage", "Needs an LGTM"), sent with the signals; ""
	// from a server too old to send it. Provisional: it waits on checks
	// the policy.star read before they finished, so it may still change
	// by itself.
	Verdict     string `json:"verdict"`
	Provisional bool   `json:"provisional"`
	// MayLand: the caller's access lets them land the open review (a repo
	// owner or site admin, its author with write, or any writer on a
	// contributor's lane); approvals and checks still gate the land. nil
	// from a server too old to send it.
	MayLand *bool `json:"may_land"`
}

// Need is one thing a review lacks. Block: a policy.star block, which no
// LGTM clears.
type Need struct {
	Text  string `json:"text"`
	Block bool   `json:"block,omitempty"`
}

// Approval is the server's approval-policy verdict on a review, as
// automerge would see it (no owner bypass), and whether the caller may land
// past it.
type Approval struct {
	Approved        bool     `json:"approved"`
	BlockedBy       string   `json:"blocked_by"`
	LGTMs           int      `json:"lgtms"`
	LGTMsNeeded     int      `json:"lgtms_needed"`
	WaitingOn       []string `json:"waiting_on"`
	OwnerLGTMNeeded bool     `json:"owner_lgtm_needed"`
	// Rule is the label of the policy.star lgtms() requirement that set
	// LGTMsNeeded (its reason, else its groups).
	Rule string `json:"rule"`
	// Summary says what is missing ("needs 1 more LGTM (1 of 2); waiting
	// on dev2"); "" when approved.
	Summary string `json:"summary"`
	// Unmeetable: only the author could give what the review lacks, so it
	// can't be approved as the repo stands. OwnerBypass: the review is not
	// approved, but the caller may land it anyway, as a repo owner (unless
	// policy.star sets OWNERS_BYPASS = False) or a site admin. Both false from a server too old to
	// send them.
	Unmeetable  bool `json:"unmeetable"`
	OwnerBypass bool `json:"owner_bypass"`
	// SoleOwnerFix: the review changes an owner-controlled file and lacks
	// only another owner's LGTM, which the caller, the repo's only owner
	// and its author, may land without. False from a server too old to
	// send it.
	SoleOwnerFix bool `json:"sole_owner_fix"`
	// UnknownPusher: the review is a pull request's, and the server can't
	// tell who pushed some of it, so no LGTM counts (Summary says so).
	UnknownPusher bool `json:"unknown_pusher"`
	// Warnings are the repo's policy.star warn() messages for the review;
	// they never block.
	Warnings []string `json:"warnings"`
	// SelfApproved are the handles of authors whose own LGTM counted on
	// what their agent pushed (lgtms(self = True)); nil from a server too
	// old to send them.
	SelfApproved []string `json:"self_approved"`
	// Needs is Summary's pieces, its policy.star blocks marked; nil from
	// a server too old to send them.
	Needs []Need `json:"needs"`
}

type BranchManifest struct {
	Manifest *manifest.Manifest `json:"manifest"`
	Reviews  []ReviewSummary    `json:"reviews"`
	// Description is the stack-level description for the branch's review
	// stack. Server-authoritative and independent of the manifest, so it
	// survives split/fold/reorder; "" when unset.
	Description string `json:"description"`
	// Automerge is the stack's automerge flag: when on, the server lands the
	// whole stack once every review is approved and CI is green. nil means
	// unknown (a server without automerge, or one too old to send it).
	Automerge *bool `json:"automerge"`
	// ChecksDispatch: the repo's policy has GitStack start missing required
	// checks when a review lands (the repo has a builder). False from a server
	// too old to send it.
	ChecksDispatch bool `json:"checks_dispatch"`
	// Issues are the issues the stack's links name, each as its tracker's
	// prefix spells it now ("I12", "#7"); nil from a server too old to
	// send them, which leaves the manifest's fixes as typed.
	Issues []string `json:"issues"`
	// IssueRequired: the landing policy requires the stack to name an
	// issue ([issues] require_fixes), and it names none yet.
	IssueRequired bool `json:"issue_required"`
	// IssueBypass: the caller may land the stack without the issue anyway,
	// as a repo owner (unless policy.star sets OWNERS_BYPASS = False) or a
	// site admin.
	IssueBypass bool `json:"issue_bypass"`
	// ReadyThrough is the stack's top ready review, "" when nothing is
	// ready; nil from a server too old to have ready lines, where gs
	// stack marks no review draft.
	ReadyThrough *string `json:"ready_through"`
}

// BranchReviews lists every review on branch in any status (open, landed,
// abandoned), each with its patchsets' commits.
func BranchReviews(ctx context.Context, c *Client, repo, branch string) ([]ReviewSummary, error) {
	var out struct {
		Reviews []ReviewSummary `json:"reviews"`
	}
	q := url.Values{"branch": {lane.Key(ctx, branch)}}
	if err := c.Do(ctx, "GET", "/repos/"+repo+"/reviews?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	if err := checkSummaries(out.Reviews); err != nil {
		return nil, err
	}
	return out.Reviews, nil
}

// FetchBranch returns the server-side manifest plus per-review summaries
// for the given branch.
func FetchBranch(ctx context.Context, c *Client, repo, branch string) (*BranchManifest, error) {
	return fetchBranch(ctx, c, repo, branch, false)
}

// FetchBranchWithSignals is FetchBranch plus each review's LGTM and open
// thread counts. The counts cost the server a projection per review, so they
// are opt-in: only a caller that displays them asks for them. A summary whose
// counts come back nil is reporting that they are unknown, never zero.
func FetchBranchWithSignals(ctx context.Context, c *Client, repo, branch string) (*BranchManifest, error) {
	return fetchBranch(ctx, c, repo, branch, true)
}

func fetchBranch(ctx context.Context, c *Client, repo, branch string, withSignals bool) (*BranchManifest, error) {
	path := "/repos/" + repo + "/branches/" + url.PathEscape(lane.Key(ctx, branch)) + "/manifest"
	if withSignals {
		path += "?signals=1"
	}
	var resp BranchManifest
	if err := c.Do(ctx, "GET", path, nil, &resp); err != nil {
		return nil, err
	}
	if resp.Manifest != nil {
		if err := resp.Manifest.Validate(); err != nil {
			return nil, fmt.Errorf("the server sent an invalid stack manifest for %s: %w", branch, err)
		}
	}
	if err := checkSummaries(resp.Reviews); err != nil {
		return nil, err
	}
	return &resp, nil
}

// checkSummaries refuses review summaries whose commit ids are not object
// ids: gs hands patchset tips, their commits and rebase targets to git.
func checkSummaries(reviews []ReviewSummary) error {
	for _, r := range reviews {
		// gs builds refspecs and refs from the base (origin/<base>).
		if r.BaseBranch != "" && stackref.ValidBranchName(r.BaseBranch) != nil {
			return fmt.Errorf("the server sent the base of %s as %q, which is not a branch name", r.ReviewID, r.BaseBranch)
		}
		if err := objectid.OptionalFromServer("the rebase target of "+r.ReviewID, r.RebaseOntoSHA); err != nil {
			return err
		}
		if err := checkPatchsets(r.ReviewID, r.Patchsets); err != nil {
			return err
		}
	}
	return nil
}

// checkPatchsets is checkSummaries for one review's patchsets.
func checkPatchsets(reviewID string, patchsets []Patchset) error {
	for _, ps := range patchsets {
		what := fmt.Sprintf("%s patchset %d", reviewID, ps.Num)
		if err := objectid.OptionalFromServer("the tip of "+what, ps.TipSHA); err != nil {
			return err
		}
		for _, sha := range ps.CommitSHAs {
			if err := objectid.FromServer("a commit of "+what, sha); err != nil {
				return err
			}
		}
	}
	return nil
}

// SetBranchDescription replaces the stack-level description for branch.
// An empty description clears it.
func SetBranchDescription(ctx context.Context, c *Client, repo, branch, description string) error {
	body := map[string]any{"description": description}
	return c.Do(ctx, "POST", "/repos/"+repo+"/branches/"+url.PathEscape(lane.Key(ctx, branch))+"/description", body, nil)
}

// ReadyLine is the answer to SetReadyLine: the stack's line after the
// move and before it ("" for none), the reviews the move made ready or
// took out of ready, bottom first, and whom it notified.
type ReadyLine struct {
	Branch        string   `json:"branch"`
	ReadyThrough  string   `json:"ready_through"`
	ReadyBefore   string   `json:"ready_before"`
	NewlyReady    []string `json:"newly_ready"`
	NoLongerReady []string `json:"no_longer_ready"`
	// Restored are the newly ready reviews that a move down took out of
	// ready moments before: putting them back undoes it, and notifies no
	// one again.
	Restored []string `json:"restored"`
	// Notified are the newly ready reviews that are not Restored, each
	// with the handles of the requested reviewers it notified.
	Notified []NotifiedReview `json:"notified"`
}

// NotifiedReview is a review a move made ready, and the requested
// reviewers it notified.
type NotifiedReview struct {
	ReviewID  string   `json:"review_id"`
	Reviewers []string `json:"reviewers"`
}

// SetReadyLine moves the ready line of reviewID's stack: ready marks
// reviewID and every review below it ready (gs stack ready); !ready
// leaves only the reviews below it ready (gs stack draft).
func SetReadyLine(ctx context.Context, c *Client, repo, reviewID string, ready bool) (ReadyLine, error) {
	var out ReadyLine
	err := c.Do(ctx, "POST", "/repos/"+repo+"/reviews/"+url.PathEscape(reviewID)+"/ready", map[string]any{"ready": ready}, &out)
	return out, err
}

// SetAutomerge turns the automerge flag on or off for the stack reviewID
// belongs to. The flag is per branch, so any review in the stack names it.
func SetAutomerge(ctx context.Context, c *Client, repo, reviewID string, enabled bool) error {
	body := map[string]any{"enabled": enabled}
	return c.Do(ctx, "POST", "/repos/"+repo+"/reviews/"+url.PathEscape(reviewID)+"/automerge", body, nil)
}

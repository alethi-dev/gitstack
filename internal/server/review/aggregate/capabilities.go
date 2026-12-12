package aggregate

import (
	"context"
	"errors"
	"slices"
	"sort"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Capabilities mirrors what the server pkg called Capabilities pre-Plan-0
// — the per-request "can the UI render this control" answer. Truth table
// is in docs/api/capabilities-truth-table.md.
type Capabilities struct {
	// CanWrite: the caller may write the repo. Someone who cannot (a
	// public repo's visitor, a contributor on their own lane) gets no
	// land step.
	CanWrite      bool    `json:"can_write,omitempty"`
	CanLand       bool    `json:"can_land"`
	LandBlockedBy *string `json:"land_blocked_by"`
	// LandApproval says what the review blocking the land still needs when
	// LandBlockedBy is an approval code (no_lgtm, reviewers_pending,
	// owners_approval_required, policy_invalid); nil otherwise.
	LandApproval    *LandApproval `json:"land_approval"`
	LandReviewCount int           `json:"land_review_count"`

	// CanBypassApprovals: the caller is a repo owner (or site admin) whom
	// the landing policy lets land without its LGTMs (the owner bypass), and
	// CanSkipChecks: one who may land past its required checks
	// (skip_checks). The review bar offers them only as an explicit "land
	// anyway", never as the plain Land. CanLand already counts the approval
	// bypass; it never counts skipping checks.
	CanBypassApprovals bool `json:"can_bypass_approvals"`
	CanSkipChecks      bool `json:"can_skip_checks"`

	CanAbandon bool `json:"can_abandon"`
	// CanAbandonStack: the caller may abandon every open review of the
	// stack at once (POST .../abandon_stack): a repo owner, or the author
	// of each of them.
	CanAbandonStack bool `json:"can_abandon_stack"`
	CanLGTM         bool `json:"can_lgtm"`
	CanWithdrawLGTM bool `json:"can_withdraw_lgtm"`
	// StackLGTMIDs lists the open reviews of the stack, bottom first and
	// this one included, that POST .../reviews/{id}/lgtm_stack would LGTM:
	// each one the caller may LGTM by CanLGTM's rule. Empty on the caller's
	// own review.
	StackLGTMIDs               []string   `json:"stack_lgtm_ids"`
	CanRequestReReview         bool       `json:"can_request_re_review"`
	CanComment                 bool       `json:"can_comment"`
	ReReviewEligibleAddressees []Identity `json:"re_review_eligible_addressees"`
	ResolvableThreadIDs        []string   `json:"resolvable_thread_ids"`
	ReopenableThreadIDs        []string   `json:"reopenable_thread_ids"`
	SplittableAtSHAs           []string   `json:"splittable_at_shas"`
	MergeableWithLower         *string    `json:"mergeable_with_lower"`
	MergeableWithUpper         *string    `json:"mergeable_with_upper"`
	Reorderable                bool       `json:"reorderable"`
	EditableCommentIDs         []string   `json:"editable_comment_ids"`
	DeletableCommentIDs        []string   `json:"deletable_comment_ids"`
	IsPRSynced                 bool       `json:"is_pr_synced"`
	CanEject                   bool       `json:"can_eject"`
	CanMergePR                 bool       `json:"can_merge_pr"`
	CanClosePR                 bool       `json:"can_close_pr"`
	CanCommentPR               bool       `json:"can_comment_pr"`
	CanCommentPRInline         bool       `json:"can_comment_pr_inline"`
	// CanReviewPR: the caller may approve or request changes on the open
	// pull request this review mirrors (POST .../pr/review): write access,
	// and they did not write the pull request (their GitHub login is not its
	// author's), since GitHub lets no one review their own. A caller with no
	// GitHub login gets it; the click answers if they must connect GitHub.
	CanReviewPR bool `json:"can_review_pr"`
	// CanSetAutomerge reports whether the caller may toggle the stack-level
	// automerge flag (write access, the review's author or a repo owner, and
	// an open native review). This is the permission to set the flag, not
	// its current value — the value is
	// SQLite-backed and threaded separately so it stays out of the
	// git-ETag-keyed aggregate cache.
	CanSetAutomerge bool `json:"can_set_automerge"`
	// CanSetReady: the caller may move the stack's ready line at this
	// review (POST .../reviews/{id}/ready): it is open in its stack, and
	// the caller may push to the stack (a writer, or the contributor
	// whose lane it is). A review synced from a pull request is always
	// ready, so it has no line to move.
	CanSetReady bool `json:"can_set_ready,omitempty"`
	// CanRevert reports whether the caller may open a revert stack for this
	// landed review (POST .../revert): write access, and a squash or merge
	// land, or a rebase land whose range on the base is known (recorded,
	// or derived by landing.RebaseBase).
	CanRevert bool `json:"can_revert"`
	// CanRunChecks and ChecksStarted describe starting the required checks
	// on this review's tip once the HTTP layer applies them. CanRunChecks:
	// the caller can write, the policy names a dispatch workflow, and the
	// review is the open top of its stack with GitHub's copy of the branch
	// at its tip, so POST .../reviews/{id}/checks/run can start them.
	// ChecksStarted: GitStack started them on this tip in the last few
	// minutes.
	CanRunChecks  bool `json:"can_run_checks,omitempty"`
	ChecksStarted bool `json:"checks_started,omitempty"`
	// CanCancelChecks: the caller can write, the review is open and
	// native, and GitStack started CI on the review's tip that may still
	// be going, so POST .../reviews/{id}/checks/cancel can stop it. On
	// GitHub Actions (a mirror whose App can list and cancel workflow
	// runs): started in the last few minutes, a standing gs review ci
	// request at the tip, or, with a dispatch workflow, a check on the tip
	// still running. On a CI integration: a build request for the tip
	// still queued, or delivered with the integration's check still
	// running. On a contributor's lane (an approved one, or one a land
	// started), only while the tip's checks have not all finished: the
	// cancel then also withdraws the approval. Set by the HTTP layer.
	CanCancelChecks bool `json:"can_cancel_checks,omitempty"`
	// MirrorPending: the review is the open top of its stack, its required
	// checks have not reported, and the push of its tip to GitHub is still
	// queued or running, so CI cannot report yet. Set by the HTTP layer.
	MirrorPending bool `json:"mirror_pending,omitempty"`
	// LandTargets lists each stack prefix the caller could land from this
	// review, this review first and then each open review below it down to
	// the bottom. Empty when the caller can't write, the review isn't open,
	// or it mirrors a PR.
	LandTargets []LandTarget `json:"land_targets"`

	// The rest is set by the HTTP layer for the caller, on a public repo's
	// contributor lanes and its moderation.
	//
	// LaneStartsCI: this is the open top of a contributor's lane whose
	// required checks have not run, and the caller's land starts them
	// (the lane's one way to CI) instead of landing.
	LaneStartsCI bool `json:"lane_starts_ci,omitempty"`
	// CanApproveCI: the caller can write, and this is the open top of a
	// contributor's lane whose required checks have not run on its latest
	// tip, with no standing approval of that tip, on a repo with CI to run
	// (a GitHub mirror or a connected CI service), so POST
	// .../reviews/{id}/ci approves CI on the tip and runs it without
	// landing (docs/design/2026-11-24-lane-ci-approval.md).
	CanApproveCI bool `json:"can_approve_ci,omitempty"`
	// CIApproval is the lane review's newest CI approval, on whichever tip
	// it covered: a client compares Tip with the latest patchset's to tell
	// "approved" from "approved on an earlier patchset", and CancelledBy
	// says a cancel withdrew it. Nil when the review has none (and on any
	// review not on a lane).
	CIApproval *CIApproval `json:"ci_approval,omitempty"`
	// CIFiles are, with CanApproveCI, the files the lane's change touches
	// that CI setup reads (workflows, pipelines, tool version files): an
	// approved run executes the contributor's version of them, so the
	// approval must confirm them (confirm_ci_files).
	CIFiles []CIFile `json:"ci_files,omitempty"`
	// Blocked: the repo's maintainers blocked the caller, who may then not
	// comment, LGTM or push here.
	Blocked bool `json:"blocked,omitempty"`
	// Denounced: the repo's trust list denounces the caller
	// (docs/design/2026-11-24-vouch.md), who may then not comment or LGTM
	// here either.
	Denounced bool `json:"denounced,omitempty"`
	// CanResolveThreads: the caller may resolve and reopen threads here at
	// all (a writer, or a lane's contributor on their own lane); the
	// per-thread lists say which. False empties them.
	CanResolveThreads bool `json:"can_resolve_threads"`
	// CanHideComments: the caller may hide and show again this review's
	// comments (a maintainer: write access).
	CanHideComments bool `json:"can_hide_comments,omitempty"`
	// BlockableAuthors and BlockedAuthors are, for a repo owner, the ULIDs
	// of this review's comment authors they may block (no write access,
	// not themselves) and the ones already blocked. Empty for anyone else.
	BlockableAuthors []string `json:"blockable_authors,omitempty"`
	BlockedAuthors   []string `json:"blocked_authors,omitempty"`
}

func strPtr(s string) *string { return &s }

// CIApproval is a writer's approval of CI on one tip of a contributor's
// lane review: who approved (By, a handle), the tip and the patchset it
// was, and who withdrew it with a cancel (CancelledBy, "" while it
// stands).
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

// LandApproval is the approval policy's verdict on the review that blocks a
// land: its LGTMs against what it needs, the requested reviewers still to
// approve, and whether it needs an owner's LGTM. The UI words the blocker
// from it ("needs 1 more LGTM", "waiting on dev2").
type LandApproval struct {
	ReviewID        string   `json:"review_id"`
	LGTMs           int      `json:"lgtms"`
	LGTMsNeeded     int      `json:"lgtms_needed"`
	WaitingOn       []string `json:"waiting_on"`
	OwnerLGTMNeeded bool     `json:"owner_lgtm_needed"`
	// Summary is every missing piece in words, for tooltips.
	Summary string `json:"summary"`
	// UnknownPusher: it is a pull request's review GitStack can't tell who
	// pushed to, so no LGTM counts on it (policy.UnknownPusher).
	UnknownPusher bool `json:"unknown_pusher,omitempty"`
	// Needs is Summary's pieces, its policy.star blocks marked.
	Needs []reviewpolicy.Need `json:"needs,omitempty"`
}

func landApprovalOf(reviewID string, st *reviewpolicy.ApprovalStatus) *LandApproval {
	if st == nil || st.Approved() {
		return nil
	}
	waiting := st.Waiting
	if waiting == nil {
		waiting = []string{}
	}
	return &LandApproval{ReviewID: reviewID, LGTMs: st.LGTMs, LGTMsNeeded: st.Needed,
		WaitingOn: waiting, OwnerLGTMNeeded: st.OwnerLGTMNeeded, Summary: st.Summary(), UnknownPusher: st.UnknownPusher,
		Needs: st.Needs()}
}

// hasActiveLGTM returns true if any reviewer in state other than excludeULID
// has an active LGTM. The exclusion exists so the review's own author can't
// satisfy the "needs a reviewer's LGTM to land" rule. landCapabilityForStack
// falls back to it when there is no repo record to evaluate the approval
// policy against (and so no one may land: can_land needs write access).
func hasActiveLGTM(state map[string]projection.LGTM, excludeULID string) bool {
	for reviewer, l := range state {
		if reviewer == excludeULID {
			continue
		}
		if l.Status == "active" {
			return true
		}
	}
	return false
}

// computeCapabilities is the one implementation of the capabilities payload;
// every review response builds it through GetReview. The HTTP layer only
// decorates the result with live CI state afterwards. Rules are documented
// in docs/api/capabilities-truth-table.md.
func computeCapabilities(
	ctx context.Context,
	deps Deps,
	rev *store.Review,
	comments []projection.Comment,
	threadStates map[string]projection.ThreadResolution,
	lgtms map[string]projection.LGTM,
	branchManifest *manifest.Manifest,
	siblings []*store.Review,
	caller CallerUser,
	stackLGTMs ...map[string]map[string]projection.LGTM,
) Capabilities {
	c := Capabilities{
		ReReviewEligibleAddressees: []Identity{},
		ResolvableThreadIDs:        []string{},
		ReopenableThreadIDs:        []string{},
		SplittableAtSHAs:           []string{},
		EditableCommentIDs:         []string{},
		DeletableCommentIDs:        []string{},
		LandTargets:                []LandTarget{},
		StackLGTMIDs:               []string{},
	}
	if caller.ULID == "" {
		return c
	}
	isAuthor := caller.ULID == rev.AuthorULID
	statusOpen := rev.Status == store.StatusOpen
	siblings, inStack := stackMembers(rev, siblings, branchManifest)
	rec, hasRepo := effectiveReviewRepoRecord(deps, rev)
	// An archived repo is read-only: its pages offer nothing the server
	// would refuse (docs/design/2026-12-01-repo-rename.md, decision 4).
	if hasRepo && rec.Archived() {
		return c
	}
	// The synthetic user must carry org memberships or org-derived grants
	// vanish from capability payloads while the real endpoints allow them.
	callerUser := &users.User{ULID: caller.ULID, IsAdmin: caller.IsAdmin}
	if deps.OrgMembershipsFor != nil {
		callerUser.OrgMemberships = deps.OrgMembershipsFor(ctx, caller.ULID)
	}
	canRead := hasRepo && authz.CanRead(callerUser, rec)
	canWrite := hasRepo && authz.CanWrite(callerUser, rec)
	c.CanWrite = canWrite
	callerIsOwner := hasRepo && reviewpolicy.IsRepoOwner(rec, callerUser)
	callerLGTM := lgtms[caller.ULID]

	canLandReview := func(r *store.Review) bool {
		return reviewpolicy.CanLandReview(rec, r, callerUser, canWrite)
	}
	// Every land capability asks the same approval evaluator the land gate
	// does, with the landing policy read from the base branch.
	var approval approvalFunc
	if hasRepo {
		policyFile := reviewPolicyFile(deps, rec)
		approver := reviewpolicy.AgentApproverOf(callerUser, caller.Agent)
		if canWrite && statusOpen && callerIsOwner {
			script := scriptFuncsOf(ctx, deps, policyFile, rev).Script
			c.CanBypassApprovals = reviewpolicy.Bypasses(policyFile, rec, approver, script)
			c.CanSkipChecks = !caller.Agent || reviewpolicy.AgentsMaySkipChecks(policyFile, script)
		}
		resolve := deps.resolveUser(ctx)
		orgMembers, membersErr := deps.orgMembers(ctx, rec)
		approval = func(r *store.Review, state map[string]projection.LGTM, batch []*store.Review) reviewpolicy.ApprovalStatus {
			// TouchesPolicy never errors here (a failed diff reads as "does
			// not touch"), so neither does the evaluation.
			fns := scriptFuncsOf(ctx, deps, policyFile, r)
			st, _ := reviewpolicy.EvaluateApprovals(policyFile, fns.Into(reviewpolicy.ApprovalInput{
				Repo: rec, Review: r, LGTMs: state, ResolveUser: resolve, OrgMembers: orgMembers, OrgMembersUnread: membersErr != nil,
				TouchesPolicy: func() (bool, error) { return touchesOrAssume(deps, r), nil },
				PRAuthors:     deps.prAuthorsOf(r),
				ScriptFix:     batchFixesScript(deps, batch),
			}), approver)
			return st
		}
	}
	if statusOpen && !inStack {
		// The land path refuses a review the manifest does not list
		// (landing.BuildPlan's not_in_stack); say so instead of judging a
		// stack it is not part of.
		c.LandBlockedBy = strPtr("not_in_stack")
	} else if landCount, blockedBy, blocking := landCapabilityForStack(rev, lgtms, siblings, stackLGTMArg(stackLGTMs),
		canLandReview, approval); blockedBy != "" {
		c.LandBlockedBy = strPtr(blockedBy)
		if blocking != nil {
			c.LandApproval = landApprovalOf(blocking.ReviewID, blocking.Status)
		}
	} else if !canWrite {
		c.LandBlockedBy = strPtr("forbidden")
	} else {
		c.CanLand = true
		c.LandReviewCount = landCount
	}

	if canWrite && statusOpen && inStack {
		c.LandTargets = landTargetsForStack(rev, lgtms, siblings, stackLGTMArg(stackLGTMs), canWrite,
			canLandReview, approval)
		if c.LandTargets == nil {
			c.LandTargets = []LandTarget{}
		}
	}

	// The author or a repo owner (site admins included) may abandon the
	// review; the whole stack, when they may abandon each open review in it.
	c.CanAbandon = canWrite && statusOpen && (isAuthor || callerIsOwner)
	if c.CanAbandon && inStack {
		c.CanAbandonStack = true
		for _, r := range stackOpenReviews(rev, siblings) {
			if !callerIsOwner && r.AuthorULID != caller.ULID {
				c.CanAbandonStack = false
			}
		}
	}
	c.CanSetAutomerge = canWrite && statusOpen && (isAuthor || callerIsOwner)
	// canLGTM is CanLGTM's rule for any review of the stack: write access,
	// open, someone else's (the caller is none of its authors, the PR
	// author's accounts among them, as their LGTM would not count), no
	// active LGTM from the caller yet, and, for a change to an
	// owner-controlled .gitstack file, one whose LGTM the change takes
	// (reviewpolicy.MayLGTMOwnerFile).
	mayLGTMOwnerFile := func(authors []string) bool {
		members, err := deps.orgMembers(ctx, rec)
		return reviewpolicy.MayLGTMOwnerFile(rec, members, err, callerUser, authors)
	}
	canLGTM := func(r *store.Review, state map[string]projection.LGTM) bool {
		authors := deps.reviewAuthors(r)
		return canWrite && r.Status == store.StatusOpen && !slices.Contains(authors, caller.ULID) &&
			state[caller.ULID].Status != "active" &&
			(!touchesOrAssume(deps, r) || callerIsOwner || mayLGTMOwnerFile(authors))
	}
	c.CanLGTM = canLGTM(rev, lgtms)
	if canWrite && statusOpen && inStack && !isAuthor {
		for _, r := range stackOpenReviews(rev, siblings) {
			if len(r.Patchsets) > 0 && canLGTM(r, lgtmsForReview(r.ReviewID, rev.ReviewID, lgtms, stackLGTMArg(stackLGTMs))) {
				c.StackLGTMIDs = append(c.StackLGTMIDs, r.ReviewID)
			}
		}
	}
	c.CanWithdrawLGTM = canWrite && callerLGTM.Status == "active"
	c.CanRevert = canWrite && rev.Status == store.StatusLanded && rev.LandedCommitSHA != "" &&
		(rev.LandedMergeKind != store.MergeKindRebase || landedBase(rev, deps.landedBase) != "")
	c.CanComment = canRead && statusOpen

	if canWrite && statusOpen && isAuthor {
		for ulid, l := range lgtms {
			// An active LGTM, or one a content patchset made outdated.
			if ulid == rev.AuthorULID || (l.Status != "active" && l.ClientKind != "system") {
				continue
			}
			c.ReReviewEligibleAddressees = append(c.ReReviewEligibleAddressees,
				resolveIdentity(ctx, deps, ulid))
		}
		c.CanRequestReReview = len(c.ReReviewEligibleAddressees) > 0
	}

	for _, cm := range comments {
		if cm.ParentID != "" {
			continue
		}
		canResolveThread := statusOpen && canRead && (cm.Author == caller.ULID || isAuthor)
		t := threadStates[cm.ID]
		switch {
		case canResolveThread && !t.Resolved:
			c.ResolvableThreadIDs = append(c.ResolvableThreadIDs, cm.ID)
		case canResolveThread && t.Resolved:
			// The unresolve endpoint allows the same people as resolve.
			c.ReopenableThreadIDs = append(c.ReopenableThreadIDs, cm.ID)
		}
	}

	if canWrite && statusOpen && len(rev.Patchsets) > 0 {
		n := len(rev.Patchsets)
		ps := rev.Patchsets[n-1]
		for _, sha := range ps.CommitSHAs {
			if sha != ps.TipSHA {
				c.SplittableAtSHAs = append(c.SplittableAtSHAs, sha)
			}
		}
	}

	if canWrite && statusOpen && inStack {
		for _, sib := range siblings {
			if sib.ReviewID == rev.ReviewID || sib.BranchName != rev.BranchName {
				continue
			}
			if sib.Status != store.StatusOpen {
				continue
			}
			switch sib.PositionInStack {
			case rev.PositionInStack - 1:
				c.MergeableWithLower = strPtr(sib.ReviewID)
			case rev.PositionInStack + 1:
				c.MergeableWithUpper = strPtr(sib.ReviewID)
			}
		}
	}

	c.Reorderable = canWrite && statusOpen && branchManifest != nil && len(branchManifest.Reviews) >= 2
	c.CanSetReady = statusOpen && inStack && rev.Origin != "github-pr" && (canWrite || ownsLane(callerUser, rec, hasRepo, rev.BranchName))

	for _, cm := range comments {
		if canRead && cm.Author == caller.ULID {
			c.EditableCommentIDs = append(c.EditableCommentIDs, cm.ID)
			c.DeletableCommentIDs = append(c.DeletableCommentIDs, cm.ID)
		}
	}

	// PR-synced reviews are a single, non-stackable, externally-evolving unit.
	// Suppress every native stacking op and replace native land/abandon/comment
	// with the PR-specific actions (Merge PR / Close PR / Comment PR) that the UI
	// drives off the Can*PR flags. This block runs last so it overrides whatever
	// the native computation produced. Native reviews (Origin=="") are untouched.
	//
	// Merging the PR from GitStack is held to the landing policy a native
	// land is (the HTTP layer's prMergeGate): CanMergePR asks the same
	// approval evaluator, the owner bypass counted as CanLand counts it, and
	// the HTTP layer clears it while required checks or the CLA block.
	if rev.Origin == "github-pr" {
		c.SplittableAtSHAs = []string{}
		c.CanBypassApprovals = false // no native "land anyway"; CanMergePR counts the bypass
		c.CanSkipChecks = false
		c.MergeableWithLower = nil
		c.MergeableWithUpper = nil
		c.Reorderable = false
		c.CanLand = false     // native land replaced by Merge PR
		c.LandBlockedBy = nil // not blocked, just not a native land
		c.CanAbandon = false  // native abandon replaced by Close PR
		c.CanAbandonStack = false
		c.StackLGTMIDs = []string{} // a PR is its own stack of one
		c.CanSetAutomerge = false   // PR-synced stacks merge via GitHub, not native automerge
		c.CanRevert = false         // a merged PR is reverted on GitHub
		c.CanComment = false        // native comment box replaced by Comment PR (CanCommentPR)
		c.IsPRSynced = true
		c.LandTargets = []LandTarget{}
		// Eject is allowed whenever the caller has write, even on a
		// merged/closed PR (spec open-question 3): a closed PR can still be
		// ejected into a native GitStack review stack.
		if canWrite {
			c.CanEject = true
		}
		if canWrite && statusOpen {
			c.CanMergePR = approval != nil && approval(rev, lgtms, []*store.Review{rev}).Approved()
			c.CanClosePR = true
			c.CanCommentPR = true
			c.CanCommentPRInline = true
			c.CanReviewPR = !reviewpolicy.IsPRAuthor(rev, caller.GitHubID, caller.GitHubLogin)
		}
	}

	return c
}

func stackLGTMArg(args []map[string]map[string]projection.LGTM) map[string]map[string]projection.LGTM {
	if len(args) == 0 {
		return nil
	}
	return args[0]
}

// approvalFunc is the approval evaluator bound to one caller and repo:
// the verdict on a review with its LGTM state, landed in batch (the stack
// prefix the land would merge), which decides whether the land fixes a
// failing policy.star (ApprovalInput.ScriptFix).
type approvalFunc func(r *store.Review, state map[string]projection.LGTM, batch []*store.Review) reviewpolicy.ApprovalStatus

// batchFixesScript reports whether a land of batch changes policy.star,
// as the snapshot's change facts say (the land gate's landFixesScript).
// A review it has no facts for says nothing.
func batchFixesScript(deps Deps, batch []*store.Review) bool {
	for _, r := range batch {
		if pc, ok := deps.policyChanges[r.ReviewID]; ok && pc.TouchesScript {
			return true
		}
	}
	return false
}

// approvalBlock is the review whose approval blocks a land, and why.
type approvalBlock struct {
	ReviewID string
	Status   *reviewpolicy.ApprovalStatus
}

// landCapabilityForStack is how many reviews a land through rev would take,
// or the code blocking it. For an approval code it also returns the
// blocking review's approval verdict. A nil approval falls back to "any
// active non-author LGTM" (callers without a repo record).
func landCapabilityForStack(
	rev *store.Review,
	currentLGTMs map[string]projection.LGTM,
	siblings []*store.Review,
	stackLGTMs map[string]map[string]projection.LGTM,
	canLandReview func(*store.Review) bool,
	approval approvalFunc,
) (int, string, *approvalBlock) {
	if rev == nil || rev.Status != store.StatusOpen {
		return 0, "not_open", nil
	}
	open := stackOpenReviews(rev, siblings)
	target := -1
	for i, r := range open {
		if r.ReviewID == rev.ReviewID {
			target = i
		}
		// Positions are an order: a gap (landed or abandoned reviews below,
		// or survivors an older abandon numbered 6, 7, 8) is healed at land
		// time by store.CompactOpenPositions. Only two open reviews sharing
		// a slot leave the order unknown.
		if i > 0 && r.PositionInStack == open[i-1].PositionInStack {
			return 0, "dependency_not_landed", nil
		}
	}
	if target < 0 {
		return 0, "dependency_not_landed", nil
	}
	for _, r := range open[:target+1] {
		if r.NeedsRebase {
			return 0, "needs_rebase", nil
		}
		if len(r.Patchsets) == 0 {
			return 0, "behind_base_branch", nil
		}
		lgtmState := lgtmsForReview(r.ReviewID, rev.ReviewID, currentLGTMs, stackLGTMs)
		if approval == nil {
			if !hasActiveLGTM(lgtmState, r.AuthorULID) {
				return 0, reviewpolicy.CodeNoLGTM, nil
			}
			if canLandReview != nil && !canLandReview(r) {
				return 0, "forbidden", nil
			}
			continue
		}
		// The land gate's order: a missing LGTM (or requested reviewer, or
		// an invalid policy) first, then the role rule, then the owner
		// LGTM a policy-file change needs.
		st := approval(r, lgtmState, open[:target+1])
		if !st.Approved() && st.Code != reviewpolicy.CodeOwnersApproval {
			return 0, st.Code, &approvalBlock{r.ReviewID, &st}
		}
		if canLandReview != nil && !canLandReview(r) {
			return 0, "forbidden", nil
		}
		if !st.Approved() {
			return 0, st.Code, &approvalBlock{r.ReviewID, &st}
		}
	}
	return target + 1, "", nil
}

// stackMembers narrows siblings to the reviews the branch manifest lists, the
// stack the land path plans from (store.OpenStack). An open review without a
// row, a stray a push left behind or a carve awaiting its first push,
// must not gate the stack's land, join it, or be offered for a fold.
// inStack reports whether rev holds a row. Without a manifest every sibling
// is in the stack, the land path's rule for such a branch.
func stackMembers(rev *store.Review, siblings []*store.Review, m *manifest.Manifest) (members []*store.Review, inStack bool) {
	if m == nil {
		return siblings, true
	}
	rows := make(map[string]bool, len(m.Reviews))
	for _, row := range m.Reviews {
		rows[row.ReviewID] = true
	}
	members = make([]*store.Review, 0, len(siblings))
	for _, r := range siblings {
		if r != nil && rows[r.ReviewID] {
			members = append(members, r)
		}
	}
	return members, rows[rev.ReviewID]
}

// ownsLane reports whether caller may push to branch as the contributor
// whose lane it is.
func ownsLane(caller *users.User, rec *registry.Repo, hasRepo bool, branch string) bool {
	if !hasRepo || !authz.CanLanePush(caller, rec) {
		return false
	}
	st, err := refs.ParseStackKey(branch)
	return err == nil && st.IsLane() && st.Lane == caller.ULID
}

// stackReady says, for each open review of rev's stack, whether it is at
// or below the stack's ready line, readyThrough, in the order of m, the
// branch manifest (the order the git side resolved the line in), else in
// their recorded positions.
func stackReady(rev *store.Review, siblings []*store.Review, m *manifest.Manifest, readyThrough string) map[string]bool {
	open := stackOpenReviews(rev, siblings)
	if m != nil {
		byID := make(map[string]*store.Review, len(open))
		for _, r := range open {
			byID[r.ReviewID] = r
		}
		open = open[:0:0]
		for _, row := range m.Reviews {
			if r, ok := byID[row.ReviewID]; ok {
				open = append(open, r)
			}
		}
	}
	out := make(map[string]bool, len(open))
	for i, ready := range store.ReadyFlags(open, readyThrough) {
		out[open[i].ReviewID] = ready
	}
	return out
}

func stackOpenReviews(rev *store.Review, siblings []*store.Review) []*store.Review {
	byID := map[string]*store.Review{}
	for _, r := range siblings {
		if r == nil || r.Status != store.StatusOpen || r.BranchName != rev.BranchName {
			continue
		}
		byID[r.ReviewID] = r
	}
	byID[rev.ReviewID] = rev
	out := make([]*store.Review, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PositionInStack == out[j].PositionInStack {
			return out[i].ReviewID < out[j].ReviewID
		}
		return out[i].PositionInStack < out[j].PositionInStack
	})
	return out
}

func lgtmsForReview(
	reviewID, currentReviewID string,
	currentLGTMs map[string]projection.LGTM,
	stackLGTMs map[string]map[string]projection.LGTM,
) map[string]projection.LGTM {
	if stackLGTMs != nil {
		if state, ok := stackLGTMs[reviewID]; ok {
			return state
		}
	}
	if reviewID == currentReviewID {
		return currentLGTMs
	}
	return nil
}

// effectiveReviewRepoRecord is the repo rev's capabilities are computed
// for: the one GetReview resolved (Deps.repo), never a lookup of the name
// the record stores.
func effectiveReviewRepoRecord(deps Deps, rev *store.Review) (*registry.Repo, bool) {
	if deps.repo == nil || rev == nil {
		return nil, false
	}
	return deps.repo, true
}

// touchesOrAssume reports whether rev changes an owner-controlled
// .gitstack file, as the snapshot found. The snapshot reads a failed check
// as touching one, so the review shows as needing an owner's LGTM rather
// than approved on a guess (the land gate diffs again and fails closed on
// its own); a review the snapshot did not check reads the same way. Without
// a snapshot (capabilities computed directly) nothing touches one.
func touchesOrAssume(deps Deps, rev *store.Review) bool {
	if rev == nil || deps.touches == nil {
		return false
	}
	touches, ok := deps.touches[rev.ReviewID]
	return touches || !ok
}

// reviewPolicyFile is the landing policy on rec's base branch, as the
// snapshot GetReview built from read it; the default policy when there is
// none.
func reviewPolicyFile(deps Deps, rec *registry.Repo) reviewpolicy.File {
	if deps.landingPolicy != nil {
		return *deps.landingPolicy
	}
	return reviewpolicy.DefaultFile()
}

// reviewApproval is the approval policy's verdict on r as automerge sees it
// (no owner bypass), the same for every viewer: what the review page's LGTM
// badges and the stack rail mean by approved.
func reviewApproval(ctx context.Context, deps Deps, rec *registry.Repo, file reviewpolicy.File, r *store.Review, state map[string]projection.LGTM) reviewpolicy.ApprovalStatus {
	fns := scriptFuncsOf(ctx, deps, file, r)
	members, membersErr := deps.orgMembers(ctx, rec)
	st, _ := reviewpolicy.EvaluateApprovals(file, fns.Into(reviewpolicy.ApprovalInput{
		Repo: rec, Review: r, LGTMs: state, ResolveUser: deps.resolveUser(ctx),
		OrgMembers: members, OrgMembersUnread: membersErr != nil,
		TouchesPolicy: func() (bool, error) { return touchesOrAssume(deps, r), nil },
		PRAuthors:     deps.prAuthorsOf(r),
	}), nil)
	return st
}

// scriptFuncsOf is r's policy.star funcs under file, its change facts from
// the snapshot (PolicyChanges), memoized in deps.scripts. The snapshot
// reads them for every review when the base has a script, and otherwise
// for a review that changes an owner-controlled file, as touchesOrAssume
// reads it; a review it has none for reads as policy_unavailable, so the
// page shows it blocked rather than approved on a guess (the land gate
// reads them again and fails closed on its own).
func scriptFuncsOf(ctx context.Context, deps Deps, file reviewpolicy.File, r *store.Review) reviewpolicy.ScriptFns {
	if r == nil {
		return reviewpolicy.ScriptFns{}
	}
	if fns, ok := deps.scripts[r.ReviewID]; ok {
		return fns
	}
	var change func() (reviewpolicy.ReviewChange, error)
	if file.HasScript() || touchesOrAssume(deps, r) {
		change = func() (reviewpolicy.ReviewChange, error) {
			pc, ok := deps.policyChanges[r.ReviewID]
			if !ok {
				return reviewpolicy.ReviewChange{}, errPolicyChangeUnknown
			}
			rc := reviewpolicy.ReviewChange{Change: pc.Change, TouchesScript: pc.TouchesScript, NewScript: pc.NewScript}
			// The snapshot carries the change without its diffs.
			rc.Full = func() (policyscript.Change, error) {
				if deps.repo == nil {
					return policyscript.Change{}, errPolicyChangeUnknown
				}
				full, err := deps.reviewReads().PolicyChange(ctx, deps.repo.RepoID(), *r)
				return full.Change, err
			}
			return rc, nil
		}
	}
	fns := reviewpolicy.ScriptFuncs(ctx, file, r, change, func() []string { return deps.prAuthorsOf(r) }, deps.resolveUser(ctx), deps.reviewChecks(ctx, r))
	if deps.scripts != nil {
		deps.scripts[r.ReviewID] = fns
	}
	return fns
}

var errPolicyChangeUnknown = errors.New("policy.star change facts not read")

// primeStackScripts runs file's policy.star on the open reviews of revs
// whose result is not memoized, together (reviewpolicy.PrimeScripts),
// before the page judges them one by one.
func primeStackScripts(ctx context.Context, deps Deps, file reviewpolicy.File, revs []*store.Review) {
	if !file.HasScript() {
		return
	}
	var fns []reviewpolicy.ScriptFns
	for _, r := range revs {
		if r.Status == store.StatusOpen {
			fns = append(fns, scriptFuncsOf(ctx, deps, file, r))
		}
	}
	reviewpolicy.PrimeScripts(ctx, file, fns)
}

// reviewChecks is r's reader of its per-review check results, nil when
// the deps read none. A read that finds any marks the aggregate as
// depending on them (checksRead).
func (d Deps) reviewChecks(ctx context.Context, r *store.Review) reviewpolicy.CheckReader {
	if d.ReviewChecks == nil || d.repo == nil || r == nil {
		return nil
	}
	read := d.ReviewChecks(ctx, d.repo, r)
	if read == nil {
		return nil
	}
	return func(pins func() reviewpolicy.CheckPins) (map[string]policyscript.CheckResult, error) {
		cs, err := read(pins)
		if len(cs) > 0 && d.checksRead != nil {
			*d.checksRead = true
		}
		if err == nil && d.checkResults != nil {
			d.checkResults[r.ReviewID] = cs
		}
		return cs, err
	}
}

// stackScriptChecks is, with a policy.star in force, the check(...)
// names a land through each open review of the stack needs, and the
// specs behind them (reviewpolicy.CheckSpecs: each pinned to its builder,
// a per-review check to its review's tip): the union over it and the open
// reviews below it, by review id. Nil without a script. A review whose
// script fails adds nothing; its approval shows the failure. A run that
// fails because ctx was cancelled gives ctx's error instead. A landed
// review (the page's own, which open always holds) has the checks its
// land was held to, by name. pending is each open review's provisional
// checks (policyscript.Result.Pending), by review id.
func stackScriptChecks(ctx context.Context, deps Deps, file reviewpolicy.File, open []*store.Review) (names map[string][]string,
	specs map[string][]checkpolicy.Spec, pending map[string][]string, err error) {
	if !file.HasScript() {
		return nil, nil, nil, nil
	}
	names, specs, pending = map[string][]string{}, map[string][]checkpolicy.Spec{}, map[string][]string{}
	var union []string
	var unionSpecs []checkpolicy.Spec
	for _, r := range open {
		if r.Status == store.StatusLanded {
			names[r.ReviewID] = slices.Clone(r.LandedChecks)
			continue
		}
		if fn := scriptFuncsOf(ctx, deps, file, r).Script; fn != nil {
			res, err := fn()
			if err != nil && ctx.Err() != nil {
				// Cut short by the request's cancellation: no checks
				// would be a false state, not the script's answer.
				return nil, nil, nil, ctx.Err()
			}
			if err == nil {
				for _, name := range reviewpolicy.RequiredChecks(res) {
					if !slices.Contains(union, name) {
						union = append(union, name)
					}
				}
				unionSpecs = append(unionSpecs, reviewpolicy.CheckSpecs(res, r)...)
				if len(res.Pending) > 0 {
					pending[r.ReviewID] = res.Pending
					if deps.checksRead != nil {
						*deps.checksRead = true
					}
				}
			}
		}
		names[r.ReviewID] = slices.Clone(union)
		specs[r.ReviewID] = slices.Clone(unionSpecs)
	}
	return names, specs, pending, nil
}

// landedBase is where rev's landed commits start: the recorded base, else
// the snapshot's (derived for a rebase land; "" when unknown).
func landedBase(rev *store.Review, derived string) string {
	if rev.LandedBaseSHA != "" {
		return rev.LandedBaseSHA
	}
	return derived
}

// openReviewIDs is the ids of the open reviews among revs, in order.
func openReviewIDs(revs []*store.Review) []string {
	var ids []string
	for _, r := range revs {
		if r.Status == store.StatusOpen {
			ids = append(ids, r.ReviewID)
		}
	}
	return ids
}

package httpapi

import (
	"context"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// apiReview is the HTTP-boundary shape for a Review. It mirrors
// store.Review with ULID fields replaced by Identity objects.
type apiReview struct {
	ReviewID            string               `json:"review_id"`
	Repo                string               `json:"repo"`
	BranchName          string               `json:"branch_name"`
	BaseBranch          string               `json:"base_branch"`
	PositionInStack     int                  `json:"position_in_stack"`
	Title               string               `json:"title"`
	Status              string               `json:"status"`
	CreatedAt           string               `json:"created_at"`
	LandedAt            string               `json:"landed_at,omitempty"`
	LandedMergeKind     string               `json:"landed_merge_kind,omitempty"`
	LandedCommitSHA     string               `json:"landed_commit_sha,omitempty"`
	LandedBaseSHA       string               `json:"landed_base_sha,omitempty"` // as recorded; GET /reviews/{id} also derives it for an older rebase land
	LandedBy            *aggregate.Identity  `json:"landed_by,omitempty"`
	LandID              string               `json:"land_id,omitempty"`
	AbandonedAt         string               `json:"abandoned_at,omitempty"`
	AbandonedReason     string               `json:"abandoned_reason,omitempty"`
	DefaultMergeKind    string               `json:"default_merge_kind"`
	NeedsRebase         bool                 `json:"needs_rebase,omitempty"`
	RebaseConflictFiles []string             `json:"rebase_conflict_files,omitempty"`
	RebaseOntoSHA       string               `json:"rebase_onto_sha,omitempty"`
	Author              aggregate.Identity   `json:"author"`
	Reviewers           []aggregate.Identity `json:"reviewers"`
	Patchsets           []apiPatchset        `json:"patchsets"`
	ChecksState         string               `json:"checks_state,omitempty"`
	// Ready says whether an open review is at or below its stack's ready
	// line (store.ReadyFlags). A pointer, sent only by the reads that know
	// the stack's line (the branch manifest), so a missing field is not a
	// review that is not ready.
	Ready *bool `json:"ready,omitempty"`
	// LGTMCount and OpenThreads are the stack view's signals. They are
	// pointers and omitted rather than zeroed when absent: a caller that did
	// not ask for them, or a review whose projection failed, must be
	// distinguishable from a review that genuinely has none. The branch
	// manifest and the review list populate them, and only when asked
	// (?signals=1), because each one costs a projection.
	LGTMCount   *int `json:"lgtm_count,omitempty"`
	OpenThreads *int `json:"open_threads,omitempty"`
	// NonMemberLGTMCount is the active LGTMs the landing policy does not
	// count (from people with no write on the repo, e.g. a lane
	// contributor, or any LGTM on a pull request whose pusher is unknown),
	// shown apart: LGTMCount is only what the policy counts.
	NonMemberLGTMCount *int `json:"non_member_lgtm_count,omitempty"`
	// Approval is the repo's approval policy's verdict on the review, as
	// automerge would see it (no owner bypass), sent with the signals, and
	// whether the caller may land past it. nil when signals were not asked
	// for or could not be computed.
	Approval *apiApproval `json:"approval,omitempty"`
	// Verdict is an open review's status in the web's words ("Approved",
	// "Waiting on triage", "Needs an LGTM"; aggregate.Verdict), sent with
	// the approval; gs push prints it in lowercase. Provisional: it waits
	// on per-review checks its policy.star read before they finished.
	Verdict     string `json:"verdict,omitempty"`
	Provisional bool   `json:"provisional,omitempty"`
	// MayLand says whether the caller's access lets them land an open
	// review (reviewpolicy.CanLandReview: a repo owner or site admin, its
	// author with write, any writer on a lane); approvals and checks still
	// gate the land. Sent only by the branch manifest, so gs stack
	// suggests no submit the land would refuse as forbidden.
	MayLand *bool `json:"may_land,omitempty"`
}

// apiApproval is the approval policy's verdict on one review: whether it is
// approved, its LGTMs against what its policy.star asks, the requested
// reviewers still to
// approve, and whether it needs an owner's LGTM. BlockedBy is the land
// code it would be refused with ("" when approved); Summary says what is
// missing in words.
type apiApproval struct {
	Approved        bool     `json:"approved"`
	BlockedBy       string   `json:"blocked_by,omitempty"`
	LGTMs           int      `json:"lgtms"`
	LGTMsNeeded     int      `json:"lgtms_needed"`
	WaitingOn       []string `json:"waiting_on,omitempty"`
	OwnerLGTMNeeded bool     `json:"owner_lgtm_needed,omitempty"`
	// Rule is the label (its reason, else its groups) of the policy.star
	// lgtms() requirement that set LGTMsNeeded.
	Rule    string `json:"rule,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Unmeetable: only the author could give what the review lacks, so it
	// can't be approved as the repo stands (policy.ApprovalStatus).
	Unmeetable bool `json:"unmeetable,omitempty"`
	// OwnerBypass: the review is not approved, but the caller may land it
	// anyway, as a repo owner (unless policy.star sets OWNERS_BYPASS =
	// False) or a site admin.
	OwnerBypass bool `json:"owner_bypass,omitempty"`
	// SoleOwnerFix: the review is not approved only because it changes an
	// owner-controlled file with no other owner's LGTM, and the caller, the
	// repo's only owner and its author, may land it without one
	// (policy.ApprovalStatus.SoleOwnerFix).
	SoleOwnerFix bool `json:"sole_owner_fix,omitempty"`
	// UnknownPusher: a pull request's review GitStack can't tell who
	// pushed to, so no LGTM counts on it (policy.UnknownPusher).
	UnknownPusher bool `json:"unknown_pusher,omitempty"`
	// Warnings are the repo's policy.star warn() messages for the review;
	// they never block.
	Warnings []string `json:"warnings,omitempty"`
	// SelfApproved are the handles of authors whose own LGTM counted on
	// what their agent pushed (lgtms(self = True)).
	SelfApproved []string `json:"self_approved,omitempty"`
	// Needs is Summary's pieces, its policy.star blocks marked, so gs
	// stack can put each on its own line.
	Needs []reviewpolicy.Need `json:"needs,omitempty"`
	// Pending names the per-review checks policy.star read before they
	// finished: the verdict is provisional, and Needs are what it needs
	// now.
	Pending []string `json:"pending,omitempty"`
}

// apiPatchset mirrors store.Patchset with PushedByULID replaced by
// a PushedBy Identity object and Predecessor unpacked from "R<n>/<num>"
// shorthand to a structured object.
type apiPatchset struct {
	Num          int                `json:"num"`
	Kind         string             `json:"kind"`
	TipSHA       string             `json:"tip_sha"`
	TipTreeSHA   string             `json:"tip_tree_sha"`
	BaseSHA      string             `json:"base_sha"`
	BaseTreeSHA  string             `json:"base_tree_sha"`
	CommitSHAs   []string           `json:"commit_shas"`
	OldTipSHA    string             `json:"old_tip_sha,omitempty"`
	Predecessor  *apiPredecessor    `json:"predecessor,omitempty"`
	BranchPushID string             `json:"branch_push_id"`
	CreatedAt    string             `json:"created_at"`
	PushedBy     aggregate.Identity `json:"pushed_by"`
	// PushedByAgent is set when the patchset was pushed with an agent's
	// token (gs login --agent).
	PushedByAgent bool `json:"pushed_by_agent,omitempty"`
}

type apiPredecessor struct {
	ReviewID    string `json:"review_id"`
	PatchsetNum int    `json:"patchset_num"`
}

// toAPIReview is r at the HTTP boundary, its users read in one query. A
// caller with a page of reviews reads theirs together (identitiesFor) and
// calls toAPIReviewWith.
func (s *Server) toAPIReview(ctx context.Context, r *store.Review) apiReview {
	return toAPIReviewWith(ctx, r, s.identitiesFor(ctx, r))
}

func toAPIReviewWith(ctx context.Context, r *store.Review, ids identities) apiReview {
	out := apiReview{
		ReviewID:            r.ReviewID,
		Repo:                r.Repo,
		BranchName:          r.BranchName,
		BaseBranch:          r.BaseBranch,
		PositionInStack:     r.PositionInStack,
		Title:               r.Title,
		Status:              r.Status,
		CreatedAt:           r.CreatedAt,
		LandedAt:            r.LandedAt,
		LandedMergeKind:     r.LandedMergeKind,
		LandedCommitSHA:     r.LandedCommitSHA,
		LandedBaseSHA:       r.LandedBaseSHA,
		LandedBy:            ids.lander(ctx, r.LandedByULID),
		LandID:              r.LandID,
		AbandonedAt:         r.AbandonedAt,
		AbandonedReason:     r.AbandonedReason,
		DefaultMergeKind:    store.LandKind(r.DefaultMergeKind),
		NeedsRebase:         r.NeedsRebase,
		RebaseConflictFiles: r.RebaseConflictFiles,
		RebaseOntoSHA:       r.RebaseOntoSHA,
		Author:              ids.of(ctx, r.AuthorULID),
		Reviewers:           aggregate.ResolveReviewers(ctx, ids.deps, r.ReviewerULIDs),
		Patchsets:           toAPIPatchsets(ctx, r.Patchsets, ids),
	}
	if out.Reviewers == nil {
		out.Reviewers = []aggregate.Identity{}
	}
	return out
}

func toAPIPatchsets(ctx context.Context, rows []store.Patchset, ids identities) []apiPatchset {
	out := make([]apiPatchset, len(rows))
	for i, p := range rows {
		out[i] = apiPatchset{
			Num:           p.Num,
			Kind:          p.Kind,
			TipSHA:        p.TipSHA,
			TipTreeSHA:    p.TipTreeSHA,
			BaseSHA:       p.BaseSHA,
			BaseTreeSHA:   p.BaseTreeSHA,
			CommitSHAs:    p.CommitSHAs,
			OldTipSHA:     p.OldTipSHA,
			Predecessor:   parsePredecessor(p.Predecessor),
			BranchPushID:  p.BranchPushID,
			CreatedAt:     p.CreatedAt,
			PushedBy:      ids.of(ctx, p.PushedByULID),
			PushedByAgent: p.PushedByAgent,
		}
	}
	return out
}

// parsePredecessor unpacks the on-disk "R<n>/<num>" shorthand into a
// structured object. Returns nil for empty/malformed values; downstream
// callers expose it via omitempty.
func parsePredecessor(s string) *apiPredecessor {
	if s == "" {
		return nil
	}
	slash := strings.IndexByte(s, '/')
	if slash <= 1 {
		return nil
	}
	reviewID := s[:slash]
	num, err := strconv.Atoi(s[slash+1:])
	if err != nil {
		return nil
	}
	return &apiPredecessor{ReviewID: reviewID, PatchsetNum: num}
}

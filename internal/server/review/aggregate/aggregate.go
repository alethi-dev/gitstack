package aggregate

import (
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// Aggregate is the wire shape returned by GET /reviews/{id} and by every
// mutation handler. Field order + JSON tags must stay byte-stable across
// refactors; clients hash this shape into ETags.
type Aggregate struct {
	ReviewID         string `json:"review_id"`
	Repo             string `json:"repo"`
	BranchName       string `json:"branch_name"`
	BaseBranch       string `json:"base_branch"`
	PositionInStack  int    `json:"position_in_stack"`
	StackSize        int    `json:"stack_size"`
	Title            string `json:"title"`
	Status           string `json:"status"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`  // store.Review.UpdatedAt
	ActivityAt       string `json:"activity_at"` // store.Review.ActivityAt, docs/api/reviews.md
	DefaultMergeKind string `json:"default_merge_kind"`
	LandedAt         string `json:"landed_at,omitempty"`
	LandedMergeKind  string `json:"landed_merge_kind,omitempty"`
	LandedCommitSHA  string `json:"landed_commit_sha,omitempty"`
	// LandedBaseSHA is the commit the review's landed commits sit on, as
	// recorded at land time, or derived for a rebase land recorded before
	// that (landing.RebaseBase). gs revert reverts a rebase land as
	// LandedBaseSHA..LandedCommitSHA.
	LandedBaseSHA   string    `json:"landed_base_sha,omitempty"`
	LandedBy        *Identity `json:"landed_by,omitempty"`
	LandID          string    `json:"land_id,omitempty"`
	AbandonedAt     string    `json:"abandoned_at,omitempty"`
	AbandonedReason string    `json:"abandoned_reason,omitempty"`
	Origin          string    `json:"origin,omitempty"`
	OriginRef       string    `json:"origin_ref,omitempty"`
	// OriginAuthor and OriginAuthorID are the GitHub author of the pull
	// request the review was imported from (store.Review's, kept after an
	// eject), for the CLA check; not part of the API.
	OriginAuthor   string     `json:"-"`
	OriginAuthorID int64      `json:"-"`
	Author         Identity   `json:"author"`
	Reviewers      []Identity `json:"reviewers"`
	// ReviewerStates are the review's requested people and groups, and
	// anyone else holding an LGTM, with where each stands
	// (reviewerStates); PolicyReviewers says the review's policy.star
	// returns reviewers(), so its requested reviewers gate the land and
	// only a repo admin removes them.
	ReviewerStates   []ReviewerState    `json:"reviewer_states"`
	PolicyReviewers  bool               `json:"policy_reviewers"`
	Patchsets        []Patchset         `json:"patchsets"`
	Comments         []Comment          `json:"comments"`
	LGTMs            []LGTM             `json:"lgtms"`
	ReReviewRequests []ReReview         `json:"re_review_requests"`
	Manifest         *manifest.Manifest `json:"manifest"`
	Capabilities     Capabilities       `json:"capabilities"`
	StackThreads     []StackThread      `json:"stack_threads,omitempty"`
	// Approval is the repo's approval policy's verdict on this review, the
	// same for every viewer (no owner bypass). The page's LGTM badges show
	// when it is approved and holds at least one LGTM. Nil unless the review
	// is open.
	Approval *Approval `json:"approval"`
	// StackApproved says, per open review of the stack (this one included),
	// whether it meets the approval policy the same way, and StackLGTMs how
	// many LGTMs from writers or owners other than its author it holds. The
	// stack rail marks a row LGTM when it is approved with at least one: a
	// policy that needs none (the default) approves a review nobody has
	// looked at, and the rail must not claim an LGTM it does not have.
	StackApproved map[string]bool `json:"stack_approved,omitempty"`
	// OrgApprovers is reviewpolicy.OrgApprovers for the review's repo as
	// GetReview read it, for the HTTP layer's own checks on the same
	// request; nil when it read none (no repo record). Never sent.
	OrgApprovers *[]registry.OrgMember `json:"-"`
	StackLGTMs   map[string]int        `json:"stack_lgtms,omitempty"`
	// Ready says whether this review, while open, is at or below its
	// stack's ready line (docs/design/2026-12-05-policy-star-checks.md, The
	// ready line); ReadyThrough is the stack's top ready review, "" when
	// nothing is ready; StackReady says it for each open review of the
	// stack, this one included. Only ready reviews notify their requested
	// reviewers and show on other people's dashboards.
	Ready        bool            `json:"ready"`
	ReadyThrough string          `json:"ready_through"`
	StackReady   map[string]bool `json:"stack_ready,omitempty"`
	// PolicyWarnings are the repo's policy.star warn() messages for this
	// review, while it is open; they never block.
	PolicyWarnings []reviewpolicy.Need `json:"policy_warnings,omitempty"`
	// ScriptChecks is, when the base has a policy.star in force, the
	// check(...) names a land through each open review of the stack needs
	// (the union over it and the open reviews below it), by review id;
	// nil without a script. The HTTP layer gates the review's checks and
	// its land targets on them. Never sent.
	ScriptChecks map[string][]string `json:"-"`
	// ScriptSpecs are the check() requirements behind ScriptChecks, each
	// pinned to its builder and the commit it gates on
	// (reviewpolicy.CheckSpecs), by review id: only requested results gate
	// them. Never sent.
	ScriptSpecs map[string][]checkpolicy.Spec `json:"-"`
	// Findings are what the review's per-review checks found on its latest
	// tip: at most 5, blocking first, and the total. Nil without any.
	Findings *Findings `json:"findings,omitempty"`
	// Verdict is an open review's status in the web's words ("Approved",
	// "Waiting on triage", "Needs an LGTM", "Policy broken", "2 checks
	// errored"; Verdict), and Provisional says it waits on per-review
	// checks the policy.star read before they finished. Set with the live
	// checks.
	Verdict     string `json:"verdict,omitempty"`
	Provisional bool   `json:"provisional,omitempty"`
	// Checks is the CI on the tip Land is gated on, required and optional,
	// layered on by the HTTP layer from live check state; nil until then.
	Checks *Checks `json:"checks,omitempty"`
	// Stack names the stack the review belongs to. The HTTP layer adds it
	// (LiveReviewAggregate, which the API and the review page share); nil
	// until then.
	Stack *Stack `json:"stack,omitempty"`
	// Automerge is the stack's automerge flag, its pinned tips, and why the
	// server turned a pinned flag off. The HTTP layer adds it for an open
	// review; nil until then, or when it could not be read.
	Automerge *automerge.State `json:"automerge,omitempty"`
	// CLA is a contributor's lane's standing under the repo's CLA, when
	// policy.toml names one. The HTTP layer adds it; nil for an owner stack, a
	// repo with no CLA, or until then.
	CLA *CLAStatus `json:"cla,omitempty"`
	// IssueRequired: the landing policy's [issues] require_fixes needs the
	// stack to name an issue and it names none, judged the same for every
	// viewer (no owner bypass), as Approval is. The HTTP layer adds it for
	// an open review. A caller whom the owner bypass lets land anyway keeps
	// CanLand; everyone else's land is blocked issue_required.
	IssueRequired bool `json:"issue_required,omitempty"`
	// Additions, Deletions and ChangedFiles size the latest patchset's
	// own diff (its added and removed lines and its files), the diff GET
	// .../reviews/{id}/patch serves; absent when it could not be read.
	Additions    *int `json:"additions,omitempty"`
	Deletions    *int `json:"deletions,omitempty"`
	ChangedFiles *int `json:"changed_files,omitempty"`
}

// Stack identifies a review's stack in the API: ID is the id of the
// review that opened it (store.StackIDs), which stays put as the stack
// lands; Branch and Base are the branch it lives on and the branch it
// lands into; URL is its page in the web UI (the branch page, which shows
// the stack the branch holds now).
type Stack struct {
	ID     string `json:"id"`
	Branch string `json:"branch"`
	Base   string `json:"base"`
	URL    string `json:"url"`
}

// Approval is one review's approval-policy verdict: approved or not, its
// LGTMs from writers or owners against what it needs, the requested reviewers
// still to approve, whether it needs an owner's LGTM, and a summary of what
// is missing ("" when approved).
type Approval struct {
	Approved        bool     `json:"approved"`
	LGTMs           int      `json:"lgtms"`
	LGTMsNeeded     int      `json:"lgtms_needed"`
	WaitingOn       []string `json:"waiting_on"`
	OwnerLGTMNeeded bool     `json:"owner_lgtm_needed"`
	Summary         string   `json:"summary"`
	// Unmeetable: only the author could give what it lacks, so it can't be
	// approved and automerge would wait forever (policy.ApprovalStatus).
	Unmeetable bool `json:"unmeetable,omitempty"`
	// UnknownPusher: a pull request's review GitStack can't tell who
	// pushed to, so no LGTM counts on it (policy.UnknownPusher).
	UnknownPusher bool `json:"unknown_pusher,omitempty"`
	// SelfApproved are the handles of authors whose own LGTM counted on
	// what their agent pushed (lgtms(self = True)); the review page marks
	// those LGTMs "self, agent-written".
	SelfApproved []string `json:"self_approved,omitempty"`
	// PolicyBlocked: the repo's policy.star blocks the review (block(), or
	// the review's own policy.star failing on it); Summary says why.
	PolicyBlocked bool `json:"policy_blocked,omitempty"`
	// Needs is Summary's pieces, its policy.star blocks marked, for a
	// surface that lists each on its own line. A need always(r) asked for
	// is marked always.
	Needs []reviewpolicy.Need `json:"needs,omitempty"`
	// Pending names the per-review checks policy.star read before they
	// finished: the verdict is provisional until they do ("Waiting on
	// triage"), and Needs are what it needs now. Empty when it is final.
	Pending []string `json:"pending,omitempty"`
}

// StackThread is a thread-root comment on a sibling review of the same
// stack, carried so the review page's comment rail can list discussion
// across every review on the branch. Slim on purpose — no bodies or
// rendered HTML; the rail links to the sibling review page for the full
// thread.
type StackThread struct {
	CommentID   string     `json:"comment_id"`
	ReviewID    string     `json:"review_id"`
	ReviewTitle string     `json:"review_title"`
	Author      Identity   `json:"author"`
	Anchor      ops.Anchor `json:"anchor"`
	CreatedAt   string     `json:"created_at"`
	Resolved    bool       `json:"resolved"`
}

// Thread captures per-thread resolution on a comment row.
type Thread struct {
	Resolved bool `json:"resolved"`
}

// Comment is the per-comment row in the aggregate. Body carries the raw
// markdown source (used by the widget's edit-mode pre-fill); BodyHTML is
// the sanitized HTML rendered server-side via internal/markdown.
type Comment struct {
	CommentID  string                   `json:"comment_id"`
	ReviewID   string                   `json:"review_id"`
	Author     Identity                 `json:"author"`
	Body       string                   `json:"body"`
	BodyHTML   string                   `json:"body_html"`
	Anchor     ops.Anchor               `json:"anchor"`
	CreatedAt  string                   `json:"created_at"`
	Edited     bool                     `json:"edited"`
	ParentID   string                   `json:"parent_id,omitempty"`
	ClientKind string                   `json:"client_kind,omitempty"`
	ToolName   string                   `json:"tool_name,omitempty"`
	Thread     Thread                   `json:"thread"`
	Display    *diffmap.DisplayPosition `json:"display,omitempty"`
	// Hidden: a maintainer hid the comment, or blocked its author on the
	// repo. It is served with no body to anyone but the repo's maintainers.
	Hidden bool `json:"hidden,omitempty"`
}

// Patchset mirrors store.Patchset with PushedByULID resolved into
// PushedBy Identity and Predecessor unpacked from the on-disk "R<n>/<num>"
// shorthand.
type Patchset struct {
	Num          int          `json:"num"`
	Kind         string       `json:"kind"`
	TipSHA       string       `json:"tip_sha"`
	TipTreeSHA   string       `json:"tip_tree_sha"`
	BaseSHA      string       `json:"base_sha"`
	BaseTreeSHA  string       `json:"base_tree_sha"`
	CommitSHAs   []string     `json:"commit_shas"`
	OldTipSHA    string       `json:"old_tip_sha,omitempty"`
	Predecessor  *Predecessor `json:"predecessor,omitempty"`
	BranchPushID string       `json:"branch_push_id"`
	CreatedAt    string       `json:"created_at"`
	PushedBy     Identity     `json:"pushed_by"`
	// PushedByAgent is set when the patchset was pushed with an agent's
	// token (gs login --agent).
	PushedByAgent bool `json:"pushed_by_agent,omitempty"`
	// RewriteID is the history rewrite that changed this patchset's own
	// diff: what it shows is not what was reviewed.
	RewriteID string `json:"rewrite_id,omitempty"`
}

// Predecessor is the resolved {review_id, patchset_num} pair (the on-disk
// form is the string "R<n>/<num>").
type Predecessor struct {
	ReviewID    string `json:"review_id"`
	PatchsetNum int    `json:"patchset_num"`
}

// LGTM is the per-reviewer LGTM state with Reviewer resolved to Identity.
type LGTM struct {
	Reviewer          Identity `json:"reviewer"`
	Status            string   `json:"status"`
	Withdrawn         bool     `json:"withdrawn"`
	GrantedAtPatchset int      `json:"granted_at_patchset"`
	LatestCreatedAt   string   `json:"latest_created_at"`
	OpID              string   `json:"op_id"`
	ClientKind        string   `json:"client_kind,omitempty"`
	// NonMember: the landing policy does not count this LGTM (its giver
	// has no write access, or the review is a pull request's whose pusher
	// is unknown), so it shows but drives no status. Set by the HTTP layer.
	NonMember bool `json:"non_member,omitempty"`
}

// ReReview is one outstanding "please look again" ping with addressee and
// author resolved to identities.
type ReReview struct {
	Addressee Identity `json:"addressee"`
	Author    Identity `json:"author"`
	Message   string   `json:"message,omitempty"`
	CreatedAt string   `json:"created_at"`
	OpID      string   `json:"op_id"`
}

// NoAuthorEmail is CLAStatus.UnknownAuthor for a commit authored with no
// email, as git prints it.
const NoAuthorEmail = "<>"

// CLAStatus is a lane's standing under its repo's CLA: the file, where to
// read it, and whether the lane's owner agreed to it as the base branch
// has it now.
type CLAStatus struct {
	Path string `json:"path"`
	URL  string `json:"url"`
	Blob string `json:"blob,omitempty"`
	// Agreed: the lane's owner agreed to Blob. Owner is their handle.
	Agreed bool   `json:"agreed"`
	Owner  string `json:"owner"`
	// CanAgree: the caller is the lane's owner and has not agreed yet.
	CanAgree bool `json:"can_agree,omitempty"`
	// UnknownAuthor is a commit author email of the land that is neither
	// the owner's nor a writer's, which refuses it (NoAuthorEmail for a
	// commit with none); "" when there is none.
	UnknownAuthor string `json:"unknown_author,omitempty"`
	// Waiting: the open lane's land waits on the CLA, until its check
	// passes, whoever is looking.
	Waiting bool `json:"waiting,omitempty"`
	// State is the open lane's CLA check, the land gate's own verdict:
	// passing or failing, Detail saying why it fails. AcceptedEmails are
	// the owner's emails a commit may be authored with, when a commit's
	// author is refused and the viewer is the owner: they are private to
	// the owner's account, so a maintainer never gets them.
	State          string   `json:"state,omitempty"`
	Detail         string   `json:"detail,omitempty"`
	AcceptedEmails []string `json:"accepted_emails,omitempty"`
}

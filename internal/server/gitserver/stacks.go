package gitserver

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Stacks reshapes and lands stacks. Each call is one locked operation on
// the git side that moves branch, manifest and review records together;
// the app never holds a repo lock across calls. A refusal comes back as a
// *StackError carrying the status, code, message and details clients
// already parse, so the app writes it unchanged.
type Stacks interface {
	// CreateReview opens a review: over a branch's commits that the
	// CompareTo branch lacks, or, with CompareTo "", over the commits no
	// review on the branch covers yet.
	CreateReview(ctx context.Context, req CreateReviewRequest) (StackChange, error)
	// CarveReview records a new open review on top of a branch's stack
	// with no patchset: gs review create carves it, and the client's next
	// push to the branch allocates its first patchset.
	CarveReview(ctx context.Context, req CarveRequest) (ReviewRecord, error)
	// SplitReview ends a review at AtSHA and opens a new review for the
	// commits above it.
	SplitReview(ctx context.Context, req SplitRequest) (StackChange, error)
	// FoldReviews merges Upper into the adjacent Lower.
	FoldReviews(ctx context.Context, req FoldRequest) (StackChange, error)
	// ReorderStack puts a branch's open reviews in Order, bottom first.
	ReorderStack(ctx context.Context, req ReorderRequest) (StackChange, error)
	// Abandon drops an open review and restacks the reviews above it.
	Abandon(ctx context.Context, req AbandonRequest) (StackChange, error)
	// Rebase replays a review onto its base: the bottom review onto Onto,
	// an upper review onto the review below it. A textual conflict is an
	// outcome, not an error: the review is flagged and listed in
	// NeedsRebase.
	Rebase(ctx context.Context, req RebaseRequest) (RebaseResult, error)
	// Land lands a stack's reviews up through the target. The git side
	// calls Callbacks.ApproveLand twice mid-land, with the repo lock held:
	// LandStarting once the stack is resolved, LandPlanned once the plan
	// is built. A refusal there, or any gate the git side checks itself,
	// returns a *StackError.
	Land(ctx context.Context, req LandRequest) (LandResult, error)
	// RecoverLands finishes or discards a land a crash interrupted, when
	// the repo has one pending, under the repo lock. Without one it takes
	// no lock, so a read that calls it first does not queue behind the
	// repo's writers.
	RecoverLands(ctx context.Context, repo RepoID) error
	// Revert forward-reverts landed reviews: on a new branch off the base
	// branch's tip it reverts each one's landed commit, newest on the base
	// first, and opens a "Revert: <title>" review per revert commit, as a
	// stack the actor lands like any other. A revert that conflicts with
	// later work refuses and changes nothing.
	Revert(ctx context.Context, req RevertRequest) (RevertResult, error)
	// CommitFiles builds a commit from file edits on req.Base, with no
	// checkout, and records it on req.Branch exactly as a push of that
	// commit would: the same gates, the same manifest and patchset. See
	// CommitFilesRequest.
	CommitFiles(ctx context.Context, req CommitFilesRequest) (CommitFilesResult, error)
	// DropLanes drops every lane of one contributor in the repo: their open
	// lane reviews are abandoned and their lane refs and manifests deleted.
	// A block and an account deletion call it.
	DropLanes(ctx context.Context, req DropLanesRequest) (DropLanesResult, error)
	// CreateTag creates a lightweight tag at a commit, exactly as a push
	// of the tag would: the same gates and the same events. A tag that
	// exists already is refused (tag_exists); tags never move.
	CreateTag(ctx context.Context, req CreateTagRequest) error
}

// CreateTagRequest creates refs/tags/<Tag> at SHA as ActorULID.
// ActorToken is the scoped token ActorULID acts with, "" for any other
// credential; such a push is judged as a git push made with it (no scoped
// token pushes a tag).
type CreateTagRequest struct {
	Repo       RepoID
	Tag        string
	SHA        string
	ActorULID  string
	ActorToken string
}

// DropLanesRequest drops OwnerULID's lanes in Repo, by ActorULID, giving
// Reason on the abandoned reviews.
type DropLanesRequest struct {
	Repo RepoID
	// OwnerULID is whose lanes go; AllOwners drops every lane instead.
	OwnerULID string
	AllOwners bool
	ActorULID string
	Reason    string
}

// DropLanesResult is what a DropLanes dropped: the lanes by stack key and
// the reviews it abandoned.
type DropLanesResult struct {
	Lanes     []string
	Abandoned []string
	// AbandonedOn names the lane (by stack key) each abandoned review was
	// on, for the live events that refresh its open pages.
	AbandonedOn map[string]string
}

// RevertRequest reverts Targets, landed reviews of Repo, onto a new branch
// Branch cut from BaseBranch. ActorULID authors the revert reviews and
// commits.
type RevertRequest struct {
	Repo       RepoID
	Branch     string
	BaseBranch string
	Targets    []revertplan.Target
	ActorULID  string
}

// RevertResult is the revert stack: its branch, its reviews bottom first
// (one per target, newest landed commit at the bottom), and the branch's
// creation.
type RevertResult struct {
	Branch    string
	ReviewIDs []string
	Move      BranchMove
}

// BranchMove is a branch that an operation moved (Old "" when created,
// New "" when deleted).
//
// Lease, when set, is the tip the git side saw on the GitHub mirror for
// Branch while it held the repo lock: New itself when it already pushed New
// there (a land's base), or GitHub's tip when it moved Branch onto it. The
// app's mirror push leases on it instead of the tip it last recorded, which
// predates what the git side saw. "" leaves the lease to the app.
type BranchMove struct {
	Branch string
	Old    string
	New    string
	Lease  string
}

// StackChange is what a stack operation changed.
type StackChange struct {
	Branch string
	// Reviews are the records the operation created (or, for
	// MaterializePR, changed), at their new version.
	Reviews     []ReviewRecord
	Moves       []BranchMove
	NeedsRebase []NeedsRebase
	// Patchsets are the patchsets the operation appended, in order.
	Patchsets []PatchsetAllocated
	// Completed are the reviews the operation closed that held a row in
	// the branch manifest when it started: only they count toward
	// completing the stack (the stack's issue autoclose).
	Completed []string
}

// NeedsRebase is a review that could not be restacked automatically.
type NeedsRebase struct {
	ReviewID string
	OntoSHA  string
	Files    []string
	// Position is the review's place in the stack afterwards.
	Position int
}

// CodeReviewStorageUnavailable is the StackError code (status 503) of an
// operation refused because its review data is in a Postgres that cannot
// answer (review store's ErrUnavailable).
const CodeReviewStorageUnavailable = "review_storage_unavailable"

// CodeReviewCatchupFailed is the refusal code (status 409) of an operation
// on a branch whose last push could not be recorded: the operation would
// otherwise plan from records behind the branch's manifest. Its message
// names the operator's command that records the push anyway (gsadmin
// reviews skip-push).
const CodeReviewCatchupFailed = "review_catchup_failed"

// StackError is a refused stack operation. Status is the HTTP status the
// refusal maps to; Code, Message and Details are the error envelope
// clients parse (no_lgtm, behind_base, needs_rebase, ...). A Status of 500
// or more is an internal failure: Code classifies it and Message is for
// the log only.
type StackError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *StackError) Error() string {
	return fmt.Sprintf("stack operation refused (%s): %s", e.Code, e.Message)
}

// Unwrap makes a CodeReviewStorageUnavailable refusal store.ErrUnavailable,
// so callers that test for the outage find it across the boundary.
func (e *StackError) Unwrap() error {
	if e.Code == CodeReviewStorageUnavailable {
		return store.ErrUnavailable
	}
	return nil
}

// CreateReviewRequest opens a review on Branch.
type CreateReviewRequest struct {
	Repo      RepoID
	Branch    string
	CompareTo string
	// DefaultBranch is the repo's default branch: a review compared to
	// another branch records it as the stack's base.
	DefaultBranch string
	Title         string
	// Description is set on the stack when it has none yet.
	Description string
	AuthorULID  string
}

// CarveRequest records a review on Branch. Base is the branch the stack
// lands into, "" for the stack's base or else DefaultBranch; naming a base
// other than the stack's is refused. MergeKind "" is squash.
type CarveRequest struct {
	Repo          RepoID
	Branch        string
	Title         string
	MergeKind     string
	Base          string
	DefaultBranch string
	// AuthorULID authors the review; "" is the system user.
	AuthorULID string
}

// SplitRequest splits ReviewID at AtSHA; Title and MergeKind name the new
// upper review ("" MergeKind inherits ReviewID's).
type SplitRequest struct {
	Repo      RepoID
	ReviewID  string
	AtSHA     string
	Title     string
	MergeKind string
	// ActorULID authors the new review; "" makes it ReviewID's author.
	ActorULID string
}

// FoldRequest folds Upper into Lower, retitling Lower to Title when set.
type FoldRequest struct {
	Repo      RepoID
	Lower     string
	Upper     string
	Title     string
	ActorULID string
}

// ReorderRequest lists every open review on Branch in its new order.
type ReorderRequest struct {
	Repo      RepoID
	Branch    string
	Order     []string
	ActorULID string
}

// AbandonRequest drops ReviewID. ActorULID must be the review's author
// unless ByOwner says the actor owns the repo (the app checked); "" skips
// the check (an operator acting for the author).
type AbandonRequest struct {
	Repo      RepoID
	ReviewID  string
	Reason    string
	ActorULID string
	ByOwner   bool
}

// RebaseRequest rebases ReviewID onto Onto. With Retarget, Onto must be a
// branch and ReviewID the bottom of its stack: Onto also becomes the
// stack's base, the branch it lands into.
type RebaseRequest struct {
	Repo     RepoID
	ReviewID string
	Onto     string
	Retarget bool
	// DefaultBranch is the repo's default branch, which a retarget records
	// as "no base".
	DefaultBranch string
	ActorULID     string
}

// RebaseResult is a finished rebase: the review's tip afterwards and the
// patchset it got (0 when nothing changed).
type RebaseResult struct {
	StackChange
	ReviewID string
	TipSHA   string
	Patchset int
	// NoOp: the review already sat on its base. Cleared: it did, but a
	// stale needs_rebase flag was cleared.
	NoOp    bool
	Cleared bool
	// BaseBranch is the stack's new base after a retarget, else "".
	BaseBranch string
}

// LandRequest lands Branch's open reviews from the bottom up through
// TargetReviewID ("" for the whole stack).
type LandRequest struct {
	Repo           RepoID
	Branch         string
	TargetReviewID string
	// MergeKind is "squash", "rebase", or "" for each review's default.
	// "merge" is refused: history is linear.
	MergeKind string
	Message   string
	// LanderULID is who lands; "" is automerge, the system lander, or,
	// with AutoRevert, the auto-revert watcher.
	LanderULID string
	// LanderAgent: LanderULID lands with an agent's token (gs login
	// --agent), which a policy.star with AGENTS_BYPASS = False holds to
	// its rules.
	LanderAgent bool
	// AutoRevert marks the auto-revert watcher landing its own revert of a
	// land that turned the base branch red (LanderULID ""). The app's land
	// gate decides what that may skip. Only the watcher sets it; no API
	// request maps to it.
	AutoRevert bool
	// SkipChecks is the owner's logged override; ApproveLand still sees it
	// and decides whether this lander may use it.
	SkipChecks bool
	// RequireCovered refuses (code "uncovered") unless the branch tip is
	// the top review's tip: automerge never lands commits no review
	// covers.
	RequireCovered bool
	// DefaultBranch is the repo's default branch, where the landing policy
	// is read.
	DefaultBranch string
	// ReviewURLPrefix is the absolute URL of the repo's reviews, ending in
	// "/": each commit the land creates carries a "Reviewed-on:
	// <prefix><review id>" trailer. "" adds none.
	ReviewURLPrefix string
	// DeleteBranch deletes Branch once the land leaves no open review on it,
	// as gs cleanup does from the CLI. A branch the land did not finish, or
	// one carrying commits above the landed top, is kept; LandResult says
	// which happened.
	DeleteBranch bool
	// ExpectedTips maps a review id to the tip its lander saw, nil for a
	// land that names none. The app's land gate refuses the plan unless
	// every review it lands is named here at its latest tip (LandPlan
	// carries it).
	ExpectedTips map[string]string
}

// LandResult is a completed land. A whole-stack land of a branch with no
// open reviews is a LandResult with nothing in it.
type LandResult struct {
	BaseBranch  string
	NewBaseSHA  string
	Landed      []LandedReview
	Restacked   []RestackedReview
	NeedsRebase []NeedsRebase
	Moves       []BranchMove
	// Completed is as in StackChange.
	Completed []string
	// MoveEvents are the ids of the BranchesMoved events the land
	// published, in order: the app keys what it did about those moves (the
	// mirror pushes it queued) by them, so the land's caller can find its
	// own.
	MoveEvents []string
	// MirrorPushErr is why the land's own push of its new base to the
	// GitHub mirror failed, when it failed for any reason but GitHub having
	// moved (unreachable, a protection rule, a token that cannot write): the
	// land committed anyway and left the push to the app's queue. Git's
	// error, credentials redacted; "" otherwise.
	MirrorPushErr string
	// BranchDeleted: the land deleted Branch (LandRequest.DeleteBranch).
	// BranchKept is why it did not when asked to, "" otherwise.
	BranchDeleted bool
	BranchKept    string
	// ReadyRaised is the review the land request raised the stack's
	// ready line to (the land's top), "" when the line was there or
	// above already.
	ReadyRaised string
}

// LandedReview is one review a land merged and the commit it became.
type LandedReview struct {
	ReviewID string
	SHA      string
	// AuthorULID is the review's author, whom the contribution chart
	// credits with the land.
	AuthorULID string
}

// RestackedReview is a review above the landed ones, replayed onto the new
// base: its new patchset, tip and place in the stack.
type RestackedReview struct {
	ReviewID string
	Patchset int
	TipSHA   string
	Position int
}

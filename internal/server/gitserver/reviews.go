package gitserver

import (
	"context"
	"encoding/json"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Reviews reads review state and applies the edits that do not reshape a
// stack: comments, threads, LGTMs, titles, reviewers, descriptions.
// Review state lives in the review database (Postgres), so every answer
// here is the source of truth; the app's display copy is fed by
// ReviewsChanged events instead.
type Reviews interface {
	ReviewReads
	ReviewChecks
	// AppendOps records one user's ops on a review (comment, edit,
	// delete, reply, resolve, LGTM, withdraw, re-review request) as one
	// commit on that user's op ref. It takes no repo lock: a concurrent
	// write to the same ref is retried a few times, then refused with
	// ErrOpContention. Unless the request opts out, an op id already on
	// the ref is refused with ErrOpIDCollision, so a retried request is
	// not applied twice.
	AppendOps(ctx context.Context, req AppendOpsRequest) (AppendOpsResult, error)
	// EditReview applies named edits to a review record under the repo
	// lock and returns the record as written. ErrReviewNotFound when the
	// review does not exist.
	EditReview(ctx context.Context, req EditReviewRequest) (ReviewRecord, error)
	// SetDescription sets or, with text "" (or only whitespace), clears a
	// stack's description, under the repo lock. ErrBranchNotFound when the
	// repo has no such branch.
	SetDescription(ctx context.Context, repo RepoID, branch, text, actorULID string) error
	// SetReadyLine moves the ready line of the stack req.ReviewID is in,
	// under the repo lock (docs/design/2026-12-05-policy-star-checks.md,
	// The ready line): Ready marks the review and every review below it
	// ready, and !Ready leaves only the reviews below it ready.
	// ErrReviewNotFound when the review does not exist, a *Refusal
	// (not_open) when it is not open in its stack.
	SetReadyLine(ctx context.Context, req ReadyLineRequest) (ReadyLineResult, error)
	// EditReviewers changes the requested reviewers of req.ReviewID's
	// stack or of the review alone (store.EditReviewers), under the repo
	// lock. ErrReviewNotFound when the review does not exist,
	// store.ErrReviewNotOpen when it is not open in its stack, a
	// *store.ErrRemoveRefused for a review-scope removal it may not make.
	EditReviewers(ctx context.Context, req EditReviewersRequest) (EditReviewersResult, error)
}

// EditReviewersRequest is one change to requested reviewers
// (store.ReviewerEdit), made on ReviewID as ActorULID. The app decides
// who may remove reviewers from which review, since that takes the
// review's policy: RemoveAny lets every removal through, and otherwise
// only the reviews of MayRemoveOn lose reviewers; the rest are skipped
// (stack scope) or refused (review scope).
type EditReviewersRequest struct {
	Repo        RepoID
	ReviewID    string
	ActorULID   string
	Scope       string
	Add, Remove []string
	Spellings   map[string][]string
	Reset       bool
	RemoveAny   bool
	MayRemoveOn []string
}

// EditReviewersResult is what an EditReviewers did: the records it
// changed, the reviews it left as they were, each with why, and the
// record of the review the change was made on.
type EditReviewersResult struct {
	Branch  string
	Changed []ReviewRecord
	Skipped []store.SkippedReviewer
	Review  ReviewRecord
}

// ReadyLineRequest moves a stack's ready line to ReviewID: through it
// (Ready), or to just below it (!Ready), as ActorULID.
type ReadyLineRequest struct {
	Repo      RepoID
	ReviewID  string
	Ready     bool
	ActorULID string
}

// ReadyLineResult is where a SetReadyLine left the line.
type ReadyLineResult struct {
	// Branch is the stack's branch (its stack key).
	Branch string
	// Before and ReadyThrough are the top ready review before and after
	// the move, "" for none.
	Before       string
	ReadyThrough string
	// NewlyReady are the reviews the move made ready, bottom first: their
	// requested reviewers have just been asked to look.
	NewlyReady []ReviewRecord
	// NoLongerReady are the ids of the reviews a move down (gs stack
	// draft) took out of ready, bottom first. A check planner cancels
	// their checks and requests the batch checks on the new line's tip.
	NoLongerReady []string
	// Restored are the ids of the NewlyReady reviews a move down took out
	// of ready within store.ReadyUndoWindow: the move undoes it, and
	// notifies none of their reviewers again. The rest of NewlyReady
	// notify.
	Restored []string
}

// Lowered reports whether the move took reviews out of ready.
func (r ReadyLineResult) Lowered() bool { return len(r.NoLongerReady) > 0 }

// ReadyStack is one branch's open stack and its ready line, for a reader
// that acts only on ready reviews (the check planner).
type ReadyStack struct {
	Branch string
	// Reviews is the open stack, bottom first, in manifest order.
	Reviews []store.Review
	// Ready counts the reviews from the bottom that are ready:
	// Reviews[:Ready].
	Ready int
	// LoweredFrom and LoweredAt are where the line was before its last
	// move down and when it moved ("" for none): within
	// store.ReadyUndoWindow a move back up is an undo, so a check planner
	// cancels nothing the reviews it took out of ready wanted until then.
	LoweredFrom string
	LoweredAt   time.Time
}

// Held is how many reviews from the bottom were ready before a move down
// of the line that can still be undone at now, else Ready.
func (s ReadyStack) Held(now time.Time) int {
	if s.LoweredFrom == "" || now.Sub(s.LoweredAt) >= store.ReadyUndoWindow {
		return s.Ready
	}
	return max(s.Ready, store.ReadyCount(store.ReviewIDs(s.reviewPtrs()), s.LoweredFrom))
}

func (s ReadyStack) reviewPtrs() []*store.Review {
	out := make([]*store.Review, len(s.Reviews))
	for i := range s.Reviews {
		out[i] = &s.Reviews[i]
	}
	return out
}

// ReadyThrough is the top ready review's id, "" when nothing is ready.
func (s ReadyStack) ReadyThrough() string {
	if s.Ready == 0 {
		return ""
	}
	return s.Reviews[s.Ready-1].ReviewID
}

// ReadyReviews are the stack's ready reviews, bottom first.
func (s ReadyStack) ReadyReviews() []store.Review {
	return s.Reviews[:s.Ready]
}

// IsReady reports whether reviewID is one of the stack's ready reviews.
func (s ReadyStack) IsReady(reviewID string) bool {
	for _, r := range s.ReadyReviews() {
		if r.ReviewID == reviewID {
			return true
		}
	}
	return false
}

// ReviewReads is the read half of Reviews. Reads that depend on the repo's
// base branch (the landing policy, the review ETag) take it in the request
// rather than calling back Callbacks.RepoPolicy, so a page read stays one
// call and a fingerprint covers it.
type ReviewReads interface {
	// Review returns one review record, or ErrReviewNotFound.
	Review(ctx context.Context, repo RepoID, reviewID string) (ReviewRecord, error)
	// ListReviews returns the repo's reviews that match filter, by review
	// id. filter.Repo, when set, matches the repo name a record was
	// written with, which a namespace rename does not rewrite.
	ListReviews(ctx context.Context, repo RepoID, filter store.Filter) ([]ReviewRecord, error)
	// Snapshot is the git half of a review page: everything the app
	// needs to compute capabilities and approval itself. It returns
	// ErrReviewNotFound, ErrPatchsetNotFound, or ErrNotModified when
	// req.IfNoneMatch still matches.
	Snapshot(ctx context.Context, req SnapshotRequest) (ReviewSnapshot, error)
	// Lanes lists the repo's contributor lanes (refs/lanes/<ulid>/<branch>
	// and their manifests), for the lanes API and a maintainer's fetch on
	// demand.
	Lanes(ctx context.Context, repo RepoID) ([]Lane, error)
	// Stack is one branch's stack: manifest, description, the reviews the
	// manifest lists and the commits no review covers yet.
	Stack(ctx context.Context, repo RepoID, branch string) (StackView, error)
	// StackDescription is one branch's stack description alone, for a
	// page that holds the rest of the stack already: "" when the branch
	// has none, an error when it has one that cannot be read.
	StackDescription(ctx context.Context, repo RepoID, branch string) (string, error)
	// StackReviewers is the stack's reviewer list on branch: the people
	// and groups requested on every open review of the stack unless a
	// review overrides them (store.EditReviewers), oldest first.
	StackReviewers(ctx context.Context, repo RepoID, branch string) ([]store.StackReviewer, error)
	// FrequentReviewers counts, over authorULID's n most recent reviews
	// in repo, how many each other user gave an LGTM on.
	FrequentReviewers(ctx context.Context, repo RepoID, authorULID string, n int) (store.FrequentReviewers, error)
	// RepoFacts summarizes the open stacks of many repos in one call, for
	// the dashboard, queue and nav. A repo whose fingerprint still
	// matches comes back Unchanged with no other fields. A repo that
	// cannot be read comes back with Err set, never failing the batch.
	RepoFacts(ctx context.Context, reqs []RepoFactsRequest) ([]RepoFacts, error)
	// Signals returns LGTMs and open-thread counts for many reviews of
	// one repo. A review with no ops maps to empty signals.
	Signals(ctx context.Context, repo RepoID, reviewIDs []string) (map[string]ReviewSignals, error)
	// SignalsOf is Signals for many repos in one read: the signals of
	// reqs[i]'s reviews at index i. A repo that cannot be read fails the
	// call; the caller then reads each repo's own.
	SignalsOf(ctx context.Context, reqs []SignalsRequest) ([]map[string]ReviewSignals, error)
	// LandedReviewsOf returns, for each request, the repo's reviews that
	// landed as its commit (ListReviews with Filter{Status: landed,
	// LandedCommitSHA}), at the same index, in one read for them all: the
	// dashboard's base tips that a land made. A repo that cannot be read
	// fails the call.
	LandedReviewsOf(ctx context.Context, reqs []LandedRequest) ([][]ReviewRecord, error)
	// ReviewActivity returns, for many reviews of one repo in one read,
	// what their op logs say about when each last moved and who commented
	// or approved (store.OpActivity). A review with no ops maps to
	// nothing.
	ReviewActivity(ctx context.Context, repo RepoID, reviewIDs []string) (map[string]store.OpActivity, error)
	// PolicyChange reads what rev's latest patchset changes, for the
	// base's policy.star: its files, diffs and commits against its base,
	// and the files from its base branch to its tip. Memoized by patchset
	// and base branch tip.
	PolicyChange(ctx context.Context, repo RepoID, rev store.Review) (PolicyChange, error)
	// Approvals returns every LGTM given on many reviews of one repo,
	// withdrawn or not, for rebuilding the contribution chart. A review
	// with none maps to nothing.
	Approvals(ctx context.Context, repo RepoID, reviewIDs []string) (map[string][]projection.Approval, error)
	// ReviewIndex lists every review of a repo, any status, with the
	// stack descriptions, for search. Like RepoFacts it is fingerprinted:
	// an unchanged repo comes back Unchanged. version is the repo's
	// fingerprint when the caller read it already (ReviewIndexVersions),
	// "" to have it read here.
	ReviewIndex(ctx context.Context, repo RepoID, fingerprint, version string) (ReviewIndex, error)
	// ReviewIndexVersions returns the fingerprint ReviewIndex would give
	// each of repos, in the order asked, in one read for them all, so a
	// page that searches many repos asks ReviewIndex only of the ones that
	// changed. A repo it cannot read gets "".
	ReviewIndexVersions(ctx context.Context, repos []RepoID) ([]string, error)
	// BranchManifest is a branch's stack as gs sync adopts it: the stored
	// manifest reconciled against the review records (a server land or
	// restack the client has not seen), with the base a manifest from an
	// older client dropped filled back in. ErrBranchNotFound when the
	// branch does not exist, a *Refusal (bad_request) for a branch name no
	// manifest can have, and a *StepError naming the failed step
	// (read_manifest, parse_manifest, manifest_inconsistent, load_review,
	// stack_base, checks_state) otherwise.
	BranchManifest(ctx context.Context, req BranchManifestRequest) (BranchManifest, error)
	// Manifest is branch's stored manifest, parsed and validated; nil when
	// the branch has none.
	Manifest(ctx context.Context, repo RepoID, branch string) (*manifest.Manifest, error)
	// ReadyReviews is branch's open stack and how much of it is ready.
	// Only ready reviews have checks started, notify their requested
	// reviewers and show on other people's dashboards.
	ReadyReviews(ctx context.Context, repo RepoID, branch string) (ReadyStack, error)
	// ReviewForCommit finds the landed review a commit reached its base
	// branch through: the review whose landed commit it is, else the one
	// whose landed range holds it (a commit a rebase land carried in, or
	// one a merge land merged). rev is a commit id, full or abbreviated.
	// ErrUnknownRev when rev names no commit, ErrReviewNotFound when no
	// landed review holds it (or the repo has no landed reviews at all,
	// which is answered without looking rev up).
	ReviewForCommit(ctx context.Context, repo RepoID, rev string) (CommitReview, error)
}

// CommitReview is the landed review a commit came in through.
type CommitReview struct {
	// SHA is the commit, resolved to its full id.
	SHA    string
	Record ReviewRecord
	// Exact is true when SHA is the review's landed commit itself (a
	// squash or merge commit, or a rebase land's tip); false when SHA is
	// another commit in its landed range.
	Exact bool
}

// BranchManifestRequest names the branch gs sync reads.
type BranchManifestRequest struct {
	Repo   RepoID
	Branch string
	// DefaultBranch is the repo's default branch: the landing policy is read
	// there, and a stored base equal to it is no base.
	DefaultBranch string
	// Signals also reads each open review's LGTMs and open threads, in one
	// batched read of their ops.
	Signals bool
}

// BranchManifest is the git half of the manifest endpoint.
type BranchManifest struct {
	Description string
	// DescriptionErr is why the branch's description could not be read; it
	// is optional garnish, so the read goes on without it.
	DescriptionErr error
	// Manifest is nil when the branch has no manifest, or no open review is
	// left in it (the whole stack landed).
	Manifest *manifest.Manifest
	// Reviews are the records of the manifest's rows, in order.
	Reviews []store.Review
	// ReadyThrough is the top ready review of the open stack, "" when
	// nothing is ready: the open Reviews up to it are ready.
	ReadyThrough string
	// Config is the default branch's landing policy files, read when
	// Manifest is set.
	Config ConfigFiles
	// Signals are the open reviews' LGTMs and open threads, by review id,
	// when the request asked; SignalsErr is why a review's could not be
	// read.
	Signals    map[string]ReviewSignals
	SignalsErr map[string]error
}

// ReviewRecord is a review and the version it was read at, which also
// stamps the app's display copy. The version is opaque: v<n>, the
// record's version in Postgres; compare it only with versions read from
// the same repo.
type ReviewRecord struct {
	Review  store.Review
	Version string
}

// SnapshotRequest names a review and the patchset to view (0 for the
// latest).
type SnapshotRequest struct {
	Repo        RepoID
	ReviewID    string
	Patchset    int
	IfNoneMatch string
	// BaseBranch is the repo's base branch: its .gitstack files are the
	// landing policy (Config) and are part of the ETag. "" reads no
	// policy.
	BaseBranch string
	// Filter limits Display to comments of one client kind ("human" or
	// "agent"); "" or "all" places every comment.
	Filter string
}

// ReviewSnapshot is one review's git-held state.
type ReviewSnapshot struct {
	// ETag changes whenever anything below would. It covers git state
	// only; the app mixes in its own payload version.
	ETag       string
	Record     ReviewRecord
	Projection projection.ReviewProjection
	// Display places each comment (by id) on the viewed patchset.
	Display  map[string]diffmap.DisplayPosition
	Manifest *manifest.Manifest
	// Siblings are the branch's open reviews, the review itself
	// included when open.
	Siblings []ReviewRecord
	// ReadyThrough is the top ready review of the branch's open stack,
	// in Manifest order, "" when nothing is ready. It is part of the
	// ETag.
	ReadyThrough string
	// SiblingProjections are the other siblings' projections: their
	// LGTMs gate the stack's land, and their threads feed the page's
	// stack-wide comment rail.
	SiblingProjections map[string]projection.ReviewProjection
	// TouchesConfig reports, for the review and each open sibling,
	// whether its change edits a .gitstack file that needs an owner's
	// LGTM. A failed check reads true, so display fails toward blocked.
	TouchesConfig map[string]bool
	// PolicyChanges are, for the review and each open sibling, what its
	// latest patchset changes for policy.star (ReviewReads.PolicyChange),
	// without its Diffs (PolicyChange.WithoutDiffs).
	// Read only when the base branch has a policy.star, or for a review
	// that changes an owner-controlled file (TouchesConfig), which may be
	// policy.star itself and must run its own version (the self-check). A
	// review whose change could not be read is missing, and the approval
	// policy then reads it as policy_unavailable.
	PolicyChanges map[string]PolicyChange
	// Config is the base branch's .gitstack policy files, read when the
	// request named a base branch; ConfigErr says why they could not be.
	Config    ConfigFiles
	ConfigErr error
	// LandedBase is, for a review that landed by rebase, the commit its
	// landed commits sit on: the recorded one, or one derived for an
	// older land (landing.RebaseBase). "" when it cannot be told, or the
	// review did not land by rebase. A revert needs it.
	LandedBase string
	// Stat sizes the review's latest patchset's own diff, the one
	// Diffs.PatchsetDiff resolves; nil when it could not be read.
	Stat *DiffStat
}

// StackView is one branch's stack.
type StackView struct {
	Branch      string
	BaseBranch  string
	BranchSHA   string
	Description string
	// DescriptionErr is why a description the branch has could not be
	// read (a corrupt blob, say); Description is then "".
	DescriptionErr error
	Manifest       *manifest.Manifest
	Reviews        []ReviewRecord
	Uncovered      *Segment
	// ReadyThrough is the top ready review of the open Reviews, "" when
	// nothing is ready.
	ReadyThrough string
}

// Segment is a run of commits on a branch that no review covers yet.
type Segment struct {
	BaseSHA string
	TipSHA  string
	Commits int
	Subject string
	TipTime time.Time
}

// RepoFactsRequest names a repo and the fingerprint of the facts the
// caller already holds ("" for none).
type RepoFactsRequest struct {
	Repo        RepoID
	Fingerprint string
	// BaseBranch is where Config is read; it is part of the fingerprint.
	BaseBranch string
}

// RepoFacts is one repo's open-stack summary.
type RepoFacts struct {
	Repo        RepoID
	Fingerprint string
	Unchanged   bool
	// Err is why the repo could not be read; the other fields are then
	// empty.
	Err        error
	LastPushAt time.Time
	// OpenReviews are the repo's open reviews, by review id.
	OpenReviews []ReviewRecord
	// Stacks has a line, by branch name, for each branch with open
	// reviews and each live branch with a stack manifest or description.
	Stacks []StackSummary
	// TouchesConfig is as in ReviewSnapshot, for every open review.
	TouchesConfig map[string]bool
	// PolicyChanges is as in ReviewSnapshot, for every open review.
	PolicyChanges map[string]PolicyChange
	// Config and ConfigErr are as in ReviewSnapshot; read only when the
	// repo has open reviews.
	Config    ConfigFiles
	ConfigErr error
	// Partial: a read behind TouchesConfig, ChangedFiles, PolicyChanges or Config failed and the
	// facts assumed the blocked answer, so they must not be cached.
	Partial bool
}

// StackSummary is one branch's line on the dashboard.
type StackSummary struct {
	Branch string
	// Description is the stack description, read for a branch with open
	// reviews or a live head.
	Description string
	// Stacked is true when the branch's manifest lists reviews.
	Stacked bool
	// ReadyLine is the review id the branch's ready line names, "" when
	// it has none. It is not resolved against the stack: the app orders
	// the open reviews itself (store.ReadyCount).
	ReadyLine string
	// Uncovered is the branch's commits above its manifest's top review,
	// nil when there are none. Its Subject is the tip's.
	Uncovered *Segment
	// Author, with Uncovered set, is who carved the stack: the author of
	// the first manifest review still open, else of the top one.
	Author string
	// UncoveredErr is why the manifest or the commits above it could not
	// be read (a missing or corrupt manifest, a pruned tip); Uncovered is
	// then nil.
	UncoveredErr error
}

// ReviewSignals is a review's approval state.
type ReviewSignals struct {
	LGTMs       map[string]projection.LGTM
	OpenThreads int
}

// SignalsRequest is one repo's reviews whose signals SignalsOf reads.
type SignalsRequest struct {
	Repo      RepoID
	ReviewIDs []string
}

// LandedRequest is one repo's commit whose landed reviews LandedReviewsOf
// reads.
type LandedRequest struct {
	Repo RepoID
	SHA  string
}

// ReviewIndex is every review of a repo, for search.
type ReviewIndex struct {
	Fingerprint string
	Unchanged   bool
	// Reviews are the records without their patchsets, which search does
	// not read.
	Reviews []ReviewRecord
	// Descriptions maps a branch to its stack description, for every
	// branch that has one.
	Descriptions map[string]string
}

// AppendOpsRequest carries finished op envelopes (ops.Envelope JSON) from
// one actor. The app builds them (ops.ApplyServerOverrides and the per-kind
// overrides stamp the author, timestamps and ids), since validating a
// request's ops is pure and its refusals come before any git work.
type AppendOpsRequest struct {
	Repo      RepoID
	ReviewID  string
	ActorULID string
	Ops       []json.RawMessage
	// At is when the envelopes were stamped; the commit carries it as
	// author and committer date.
	At time.Time
	// Message is the commit message.
	Message string
	// AllowDuplicateOpIDs skips the op id uniqueness check. The batch
	// submit endpoint has never made it.
	AllowDuplicateOpIDs bool
}

// AppendOpsResult identifies what the ops created.
type AppendOpsResult struct {
	OpIDs      []string
	CommentIDs []string
}

// EditReviewRequest lists the edits to apply; nil and empty fields are
// left alone. Reviewer entries are stored as typed (a handle or a ULID):
// AddReviewers are appended as given unless already listed, and
// RemoveReviewers drops every entry equal to one of them. Which spellings
// name one user is the app's to resolve, from the record it read.
type EditReviewRequest struct {
	Repo             RepoID
	ReviewID         string
	ActorULID        string
	Title            *string
	DefaultMergeKind *string
	AddReviewers     []string
	RemoveReviewers  []string
}

// Lane is one contributor lane: its stack key (@<ulid>/<branch>), owner,
// branch, tip ("" when only its manifest is left) and whether it has a
// manifest.
type Lane struct {
	Key         string
	OwnerULID   string
	Branch      string
	TipSHA      string
	HasManifest bool
}

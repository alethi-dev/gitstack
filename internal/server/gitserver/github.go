package gitserver

import (
	"context"
	"strings"
)

// CIBranchPrefix is the GitHub branch namespace for on-demand review CI runs.
// GitHub CI runs only on pushed branch heads, and a stack's branch head is
// its top review, so a lower review's tip is never tested unless it is
// pushed on its own. A CI request pushes that tip to
// refs/heads/gitstack/ci/<review-id> on the mirror, where the repo's
// on-push workflows pick it up.
//
// These branches exist only on GitHub. The forge tracks each request in
// the review store (never as a ref under refs/heads), refuses user pushes into
// this namespace (the push hook, git side), never pulls it back from
// GitHub, and keeps it out of the per-ref mirror health rows, so it never
// reads as a user branch or a mirror divergence.
const CIBranchPrefix = "gitstack/ci/"

// PRBranchPrefix is the forge branch namespace a GitHub pull request is
// fetched into for review: refs/heads/gh-pr/<n> holds the PR's head, often
// a fork's code. These branches exist only on the forge and never reach the
// mirror: as a branch of the GitHub repo, the PR's on-push workflows would
// run with the repo's secrets.
const PRBranchPrefix = "gh-pr/"

// IsPRBranch reports whether a short branch name is a pull request's
// branch (PRBranchPrefix). Every mirror path checks it: the push queue, the
// resync plan, the retry of failed pushes, and the git push itself.
func IsPRBranch(branch string) bool { return strings.HasPrefix(branch, PRBranchPrefix) }

// GitHub moves git data between a repo and its linked GitHub mirror. The
// git side asks Callbacks.MirrorCredentials for the remote each time;
// issues, comments and checks stay app-side projections.
//
// Mirror pushes are queued app-side: the app's per-repo queue serializes,
// coalesces and retries them, keeps the lease bases and records each
// outcome, and calls MirrorPush for every attempt. CI requests follow the
// same split: the git side records which review tips were asked for, the
// app pushes them through its queue.
type GitHub interface {
	// MirrorPush makes one attempt at each move on the mirror, in order,
	// with no retries, and reports each move's outcome. The error is for a
	// failure before any move was tried (an unknown repo).
	MirrorPush(ctx context.Context, repo RepoID, moves []MirrorMove) ([]MirrorOutcome, error)
	// MirrorHeads lists the mirror's branches (short name to tip SHA) as
	// GitHub has them right now, without fetching any objects. It is how the
	// app tells a branch GitHub never received from one someone moved on
	// GitHub directly.
	MirrorHeads(ctx context.Context, repo RepoID) (map[string]string, error)
	// MirrorTags lists the mirror's tags (name to object: the tag object
	// of an annotated tag) as GitHub has them right now, without fetching
	// any objects.
	MirrorTags(ctx context.Context, repo RepoID) (map[string]string, error)
	// Pull fetches the mirror's branches and fast-forwards the local ones,
	// creating the ones only GitHub has. A branch named in Force is reset
	// to GitHub's tip even when the two diverged or GitHub is behind;
	// DryRun only reports.
	Pull(ctx context.Context, req PullBranchesRequest) ([]BranchAction, error)
	// PullTags fetches the mirror's tags and creates each one the repo
	// lacks, objects included. It never moves or deletes a tag the repo
	// has: one the mirror has at another object is TagConflict. DryRun
	// only reports.
	PullTags(ctx context.Context, req PullTagsRequest) ([]TagAction, error)
	// PruneMerged deletes branches already merged into the base branch,
	// on both sides. It never touches the base branch, a branch that
	// carries an open review, one matching a Keep glob, or one matching
	// the [prune] keep globs of .gitstack/policy.toml on the base branch
	// (read under the same lock); an invalid policy.toml refuses
	// (*Refusal policy_invalid), since the branches it keeps are unknown.
	PruneMerged(ctx context.Context, req PruneRequest) (PruneResult, error)
	// FollowBranchDelete deletes a branch GitHub deleted when losing the
	// forge's copy loses nothing, and returns the outcome
	// (BranchDeleteDeleted or the reason it was kept).
	FollowBranchDelete(ctx context.Context, req FollowBranchDeleteRequest) (string, error)
	// RequestCI records a CI request for the review's latest tip, the tip
	// the app then pushes to CIBranchPrefix+reviewID through its mirror
	// queue. It refuses (*Refusal) a review that is not open (not_open),
	// is PR-synced (pr_ci) or on a lane (lane_ci), or is its branch's head
	// (ci_branch_head).
	RequestCI(ctx context.Context, repo RepoID, reviewID string) (CIRequest, error)
	// RequestLandCI is RequestCI for a contributor's lane, whose code
	// reaches GitHub before it lands only when a writer lets it: their
	// land asks for it when the lane's required checks have not run, and
	// so does their approval of the lane's CI on its tip. A pull request's
	// review is approved the same way. Unlike RequestCI it takes a lane's
	// or a pull request's review, and never refuses its branch head, which
	// no mirror carries. A tip other than "" must be the review's
	// latest, or it refuses tip_moved: an approval covers the tip the
	// writer saw, never a patchset pushed after it.
	RequestLandCI(ctx context.Context, repo RepoID, reviewID, tip string) (CIRequest, error)
	// CIRequests lists the recorded CI requests: review id to tip.
	CIRequests(ctx context.Context, repo RepoID) (map[string]string, error)
	// StaleCIRequests lists the recorded requests whose review is gone,
	// closed, or has a newer patchset: review id to the stale tip.
	StaleCIRequests(ctx context.Context, repo RepoID) (map[string]string, error)
	// DropCIRequest forgets reviewID's request if it is still at sha. It
	// is a compare-and-delete that takes no repo lock, so it is safe to
	// call while an operation on the repo is in flight.
	DropCIRequest(ctx context.Context, repo RepoID, reviewID, sha string) error
}

// PullRequests materializes GitHub pull requests as reviews. Each call is
// one operation under the repo lock, and the lock covers the PR projection
// too: the git side reads and writes it through PullRequestCallbacks while
// holding the lock, so two syncs of one PR (a webhook and the backfill
// poller) never act on stale facts or mint two reviews. Neither operation
// publishes events: a PR-synced branch is GitHub's own, never mirrored.
type PullRequests interface {
	// MaterializePR reconciles PR number of repo into its review: it
	// creates the review (and the gh-pr/<n> branch and manifest) for an
	// open PR seen first, appends a patchset when the head moved, applies
	// the merged, closed and reopened transitions, and heals duplicate
	// reviews a create race left behind. A PR first seen closed or merged
	// mints nothing. StackChange carries the PR's branch, the review
	// records it created or changed (a status flip, a reviewer or author
	// sync), at their new version, and the patchsets it appended; a call
	// that changed nothing leaves both empty, so the app announces only
	// real moves.
	//
	// push is the head move the webhook that prompted the call reports,
	// nil when none did (the backfill poller, a webhook for anything but a
	// push). A patchset it vouches for (PullRequestPush) records its
	// sender as the pusher; any other records none, so the approval policy
	// treats its pusher as unknown. A later call whose push vouches for any
	// patchset fills in a pusher it lacks.
	MaterializePR(ctx context.Context, repo RepoID, number int, push *PullRequestPush) (StackChange, error)
	// EjectPR turns a PR-synced review into a native one on branch
	// pr-<n>-synced and detaches the PR from it, for good. A missing or
	// already native review is a no-op. StackChange carries only the
	// review's branch afterwards.
	EjectPR(ctx context.Context, repo RepoID, reviewID string) (StackChange, error)
	// SeedPR is MaterializePR for a PR the app seeds itself (the demo
	// repo's): the head is headSHA, a commit already in the repo, pointed at
	// in place of the fetch from GitHub.
	SeedPR(ctx context.Context, repo RepoID, number int, headSHA string, push *PullRequestPush) (StackChange, error)
}

// PullRequestPush is what a pull_request webhook says about the push it
// reports: who sent it and how it moved the pull request's head. It
// vouches for a patchset only when it describes exactly that patchset's
// move: the "opened" event for the first head (After), or a "synchronize"
// from the previous patchset's tip (Before) to this one's (After). A push
// that coalesced with another before the fetch, or a head first seen on a
// later push, carries content the sender may not have pushed. "opened"
// names who opened the pull request, not who pushed the commits already
// on its head branch: anyone who could push to that branch may have, and
// those commits are put down to the opener. Telling the two apart takes a
// second account, as any sock puppet does.
type PullRequestPush struct {
	// SenderID is the GitHub user id of the event's sender: who pushed, or
	// who opened the pull request (for "opened", the head's commits are put
	// down to them).
	SenderID int64
	// Opened: the event opened the pull request, with After its first
	// head; Before is unused.
	Opened bool
	// Before and After are the heads the push moved the pull request from
	// and to.
	Before, After string
}

// PullRequestCallbacks is what MaterializePR and EjectPR ask the app, with
// the repo lock held.
type PullRequestCallbacks interface {
	// PullRequest returns the app's projection of PR number; found is
	// false when it has no such PR.
	PullRequest(ctx context.Context, repo RepoID, number int) (pr PullRequestFacts, found bool, err error)
	// SetPullRequestReview points PR number at reviewID, "" to detach it.
	SetPullRequestReview(ctx context.Context, repo RepoID, number int, reviewID string) error
	// PullRequestRemote returns the URL the PR head is fetched from (the
	// linked GitHub repo, token embedded, so it is a secret).
	PullRequestRemote(ctx context.Context, repo RepoID) (string, error)
	// AdmitPullRequestFetch decides whether a PR head fetch may write
	// objects into the repo (size cap, free space); an error refuses this
	// materialize, and a later one retries.
	AdmitPullRequestFetch(ctx context.Context, repo RepoID) error
	// PullRequestFetchDone is told once an admitted fetch was attempted,
	// whether or not it succeeded (a failed fetch can still write
	// objects).
	PullRequestFetchDone(ctx context.Context, repo RepoID)
	// PullRequestPusher returns the GitStack account linked to GitHub user
	// githubID, "" when there is none.
	PullRequestPusher(ctx context.Context, githubID int64) (ulid string, err error)
}

// Remote is a mirror location. URL is the fetch and push URL with the
// access token embedded when the mirror needs one, so it is a secret: it
// is never logged, and git errors that echo it pass through
// redact.URLCreds. Enabled is false when the repo has no GitHub link.
type Remote struct {
	URL     string
	Enabled bool
}

// MirrorMove is one branch update for MirrorPush. New "" deletes the
// branch on the mirror; a mirror that already lacks it counts as done.
// Otherwise the push is leased: Lease is the commit the mirror must still
// have, and "" means the mirror must not have the branch yet. A refused
// lease is final unless the mirror already has New: GitHub sitting
// anywhere else, even at an ancestor of New (a rollback looks exactly like
// that), was changed outside GitStack. A deletion is leased when Lease is
// set; with no Lease, Strict makes it expect the branch absent instead of
// deleting unconditionally. Force skips the lease: GitStack is
// authoritative (a CI branch).
//
// Tag, when set, makes the move a tag's (refs/tags/<Tag>), with Branch
// unused: the same lease rules, except that a tag is never forced.
type MirrorMove struct {
	Branch string
	Tag    string
	New    string
	Lease  string
	Force  bool
	Strict bool
}

// MirrorOutcome is one move's mirror push result. Error is git's refusal,
// with credentials redacted.
type MirrorOutcome struct {
	Branch string
	SHA    string
	OK     bool
	Error  string
}

// PullBranchesRequest asks to pull Branches (none pulls all) from the
// mirror. Force names the branches reset to GitHub's tip even when they
// diverged or GitHub is behind.
type PullBranchesRequest struct {
	Repo     RepoID
	Branches []string
	Force    []string
	DryRun   bool
	// DefaultBranch is never forced: it only fast-forwards. "" leaves it
	// to Force. It also never moves to a GitHub tip that changes an
	// owner-controlled .gitstack file (PullHeldOwnerFiles), unless
	// AcceptOwnerFiles: those files change only by an owner-approved review
	// on GitStack, so only a repo owner's explicit pull may take them.
	DefaultBranch    string
	AcceptOwnerFiles bool
}

// Pull outcomes (BranchAction.Action).
const (
	PullUpToDate    = "up-to-date"
	PullFastForward = "pull-ff"
	PullCreated     = "created"
	PullForced      = "forced"
	PullDivergent   = "skipped-divergent"
	PullLocalAhead  = "local-ahead"
	PullLocalOnly   = "local-only"
	// A branch named in Force that the pull still did not force: the
	// default branch (taking GitHub's version would drop landed commits;
	// land a revert instead), or a branch with open reviews (their stack
	// sits on GitStack's version).
	PullKeptDefault     = "kept-default"
	PullKeptOpenReviews = "kept-open-reviews"
	// The default branch was left because GitHub's tip changes an
	// owner-controlled .gitstack file (see PullBranchesRequest).
	PullHeldOwnerFiles = "held-owner-files"
)

// BranchAction is what a pull did (or would do) to one branch. Local and
// GitHub are the tips before it ("" when absent on that side).
type BranchAction struct {
	Branch string
	Local  string
	GitHub string
	Action string
}

// PullTagsRequest asks to pull Tags (names without refs/tags/; none pulls
// every tag) from the mirror. Reported is the mirror's object per tag as a
// push webhook reported it: when the repo already has every named tag at
// its reported object, the pull answers TagUpToDate without fetching, which
// is how the echo of GitStack's own tag push costs nothing.
type PullTagsRequest struct {
	Repo     RepoID
	Tags     []string
	Reported map[string]string
	DryRun   bool
}

// Tag pull outcomes (TagAction.Action).
const (
	TagCreated  = "created"
	TagUpToDate = "up-to-date"
	// The two sides have the tag at different objects; the repo keeps its
	// own, since tags never move.
	TagConflict = "conflict"
	// The mirror lacks a tag the repo has; the repo keeps it. Only a pull
	// of every tag reports it.
	TagLocalOnly = "local-only"
)

// TagAction is what a tag pull did (or would do) to one tag. Local and
// GitHub are the objects the tag names on each side before it ("" when
// absent): a commit for a lightweight tag, the tag object for an
// annotated one.
type TagAction struct {
	Tag    string
	Local  string
	GitHub string
	Action string
}

// PruneRequest asks to prune the branches merged into BaseBranch. Keep
// globs (path.Match) name branches never to delete.
// MergedPullRequests maps a branch name to the merged GitHub PRs whose
// head branch had that name; it only nominates stale copies for a check
// the git side proves from git.
type PruneRequest struct {
	Repo               RepoID
	BaseBranch         string
	Keep               []string
	MergedPullRequests map[string][]int
	DryRun             bool
}

// PruneResult is a prune's per-branch report and the policy's keep globs
// it honored.
type PruneResult struct {
	Actions    []PruneAction
	PolicyKeep []string
}

// PruneAction is what a prune did (or would do) to one branch. MergedBy
// says how a merged branch was found merged ("ancestor", "content" or
// "pull-request"); LandedAt is the base-branch commit holding a branch
// merged by content; PullRequest is the PR of a "pull-request" one.
type PruneAction struct {
	Branch      string
	Merged      bool
	OnGitHub    bool
	Protected   bool
	MergedBy    string
	LandedAt    string
	PullRequest int
	Action      string
	Error       string
}

// FollowBranchDeleteRequest names a branch GitHub deleted. DeletedSHA is
// the tip GitHub deleted. AllowFetch lets the git side fetch that tip from
// the mirror when the forge lacks it (the app checks size caps and free
// space first).
type FollowBranchDeleteRequest struct {
	Repo       RepoID
	Branch     string
	DeletedSHA string
	BaseBranch string
	AllowFetch bool
}

// FollowBranchDelete outcomes. Every outcome but BranchDeleteDeleted keeps
// the forge's branch, and is logged as the reason.
const (
	BranchDeleteDeleted         = "deleted"
	BranchDeleteAbsent          = "not on the forge"
	BranchDeleteKeptDefault     = "default branch"
	BranchDeleteKeptManaged     = "branch managed by GitStack"
	BranchDeleteKeptOpenReviews = "open reviews on the branch"
	BranchDeleteKeptTipMoved    = "forge tip has commits the tip GitHub deleted lacks"
	BranchDeleteKeptUnverified  = "tip GitHub deleted is not on the forge and cannot be fetched now"
	BranchDeleteKeptError       = "error"
)

// CIRequest is a recorded CI request.
type CIRequest struct {
	ReviewID string
	// Branch is the review's branch.
	Branch string
	TipSHA string
	// Already reports that this exact tip was requested before.
	Already bool
}

// PullRequestFacts is the app's projection of a GitHub pull request: what
// MaterializePR reads of it.
type PullRequestFacts struct {
	Number int
	// State is "open" or "closed"; Merged is set for a merged one.
	State  string
	Merged bool
	Title  string
	// HeadSHA and BaseSHA are full commit ids, BaseBranch the branch the
	// PR merges into.
	HeadSHA    string
	BaseSHA    string
	BaseBranch string
	// MergedAt and ClosedAt are RFC 3339 times, "" when unset.
	MergedAt string
	ClosedAt string
	// ReviewID is the review already mirroring the PR, or "".
	ReviewID string
	// AuthorLogin is the GitHub login of the PR's author ("" when
	// unknown). The review itself is authored by the server's bot.
	AuthorLogin string
	// AuthorID is the PR author's GitHub user id, 0 when unknown.
	AuthorID int64
	// Reviewers are the GitStack accounts of the users GitHub lists as
	// requested reviewers, in GitHub's order. A GitHub user with no
	// GitStack account is left out; team requests never appear.
	Reviewers []PullRequestReviewer
}

// PullRequestReviewer is a GitStack account a GitHub PR asks to review.
// ULID is what the review records; Handle lets the git side recognize the
// same person already listed by handle (gs review reviewers --add stores
// what was typed).
type PullRequestReviewer struct {
	ULID   string
	Handle string
}

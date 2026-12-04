package gitserver

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Callbacks is everything the git side asks of the app, in place of
// importing billing, plans, users, the registry or GitHub. The decision
// callbacks fail closed: an error from AuthorizePush, ApproveLand or
// RepoPolicy refuses the push or land, so an app outage never becomes a
// bypass.
type Callbacks interface {
	// AuthorizePush decides a push after its pack arrived and before any
	// ref moves: who may write which refs (a lane contributor only their
	// own lane), plan read-only state, admin bypass, size caps.
	AuthorizePush(ctx context.Context, req PushAuthorization) (Verdict, error)
	// AuthorizeStack decides a server stack operation (create, carve,
	// split, fold, reorder, abandon, rebase) by actorULID on the stack
	// key: the same who-may-write-which-stack rule as AuthorizePush,
	// so a route that let the wrong request through still cannot write
	// another user's stack.
	AuthorizeStack(ctx context.Context, repo RepoID, actorULID, key string) (Verdict, error)
	// RepoPolicy returns the registry facts the git side needs about a
	// repo (read on every push and land; the git side may cache it
	// briefly).
	RepoPolicy(ctx context.Context, repo RepoID) (RepoPolicy, error)
	// ApproveLand is called mid-land, synchronously, with the repo lock
	// held: at LandStarting the app checks the namespace and volume are
	// writable and the lander may skip checks; at LandPlanned who may
	// land, approvals and required CI checks. A refusal's
	// Status, Code, Message and Details become the land's *StackError.
	ApproveLand(ctx context.Context, plan LandPlan) (Verdict, error)
	// ResolveIdentity returns the git author and admin bit for a user,
	// for the commits a land or server rebase writes on their behalf.
	ResolveIdentity(ctx context.Context, userULID string) (Identity, error)
	// MirrorCredentials returns the repo's GitHub mirror remote with a
	// fresh token.
	MirrorCredentials(ctx context.Context, repo RepoID) (Remote, error)
	// LandMirror tells a land into branch how to keep the repo's GitHub
	// mirror in step (see LandMirror). It is asked mid-land with the repo
	// lock held. Advisory: an error lands as if the repo had no mirror,
	// leaving the base branch's push to the app's queue.
	LandMirror(ctx context.Context, repo RepoID, branch string) (LandMirror, error)
	// MirrorFailures returns the repo's branches whose last push to the
	// GitHub mirror failed, for the warning lines an accepted push
	// prints. Empty when the repo has no enabled mirror. Advisory: an
	// error only drops the warnings.
	MirrorFailures(ctx context.Context, repo RepoID) ([]MirrorFailure, error)
	// Publish delivers an event. The git side publishes after its git
	// write and before replying to the operation, and keeps an event in
	// its outbox until Publish succeeds; the app dedupes on EventHeader.ID.
	Publish(ctx context.Context, ev Event) error
}

// Verdict is an allow or a refusal. Code and Message are shown to the
// user on a refusal (a push's remote output, a land error). A land
// refusal also carries the HTTP Status and Details its error envelope
// has always had.
type Verdict struct {
	Allow   bool
	Code    string
	Message string
	Status  int
	Details map[string]any
	// Checks, on an allowed land's LandPlanned verdict, are the required
	// checks the app held the land to when the base has a policy.star (the
	// union of check(...) over the landing reviews). The land records them
	// on each landed review (store.Review.LandedChecks) for the auto-revert
	// watcher. Nil records nothing.
	Checks []string
}

// PushAuthorization describes a push awaiting a decision.
type PushAuthorization struct {
	Repo       RepoID
	PusherULID string
	// Refs is every ref the push updates, as receive-pack named it. The
	// transport admits a signed-in non-writer to receive-pack on a public
	// repo (authz.PermLanePush); the app refuses a push whose refs reach
	// beyond the pusher's own lane unless the pusher has write.
	Refs []string
	// TagDeletes are the tags (full refs) the push deletes. Writers create
	// tags; deleting one, the deliberate step that undoes a release
	// marker, needs owner access on the repo.
	TagDeletes []string
	// UnrelatedBranches are the branches the push moves to a commit that
	// shares no history with the base branch's tip (with its old tip, for
	// the base branch itself). The git side fills it only when the repo's
	// policy has UnrelatedHistoryCheck.
	UnrelatedBranches []string
	// Updates are the same refs with their old and new values, for the
	// rules that care whether a ref is created, moved or deleted (an
	// integration's token only creates tags).
	Updates []RefUpdate
	// StackBranches are the pushed branches that already carry a stack
	// (a manifest ref), which an integration's token never pushes. Only
	// filled for an integration pusher.
	StackBranches []string
	// NewLanes are the lane stacks (keys, "@<ulid>/<branch>") outside the
	// pusher's own lane that the push would open: the repo has neither
	// the stack's tip nor its manifest yet. Only the lane's owner opens
	// a lane under their id; a writer pushes to one that exists. A ref
	// that cannot be read counts its stack as new.
	NewLanes []string
	// Fixes are the issue references the pushed manifest adds: the ones
	// it names under fixes that the manifest it replaces did not. The app
	// refuses one whose prefix no tracker of the repo answers to, or whose
	// key its tracker refuses. References already on the stack are not
	// judged again, so a prefix renamed since never strands a stack.
	Fixes []string
}

// IntegrationActorPrefix starts the pusher (and actor) of what an
// integration's token does: "integration:<integration id>".
const IntegrationActorPrefix = "integration:"

// RefUpdate is one ref a push updates. Old or New is the zero id for a
// ref the push creates or deletes.
type RefUpdate struct {
	Ref, Old, New string
}

// RepoPolicy is the registry's view of a repo.
type RepoPolicy struct {
	BaseBranch string
	// MirrorLinked is true when the repo has a GitHub mirror, which
	// turns on required checks by default.
	MirrorLinked bool
	// Archived is true when an owner archived the repo: it is read-only,
	// and AuthorizePush, AuthorizeStack and ApproveLand refuse every write
	// with RepoArchivedCode.
	Archived bool
	// UnrelatedHistoryCheck is true for a repo that took over the name of
	// a renamed repo, until an owner turns the check off: a push then
	// names the branches it moves to history unrelated to the repo's
	// (PushAuthorization.UnrelatedBranches), which AuthorizePush refuses,
	// since such a push likely comes from a clone of the renamed repo.
	UnrelatedHistoryCheck bool
}

// RepoArchivedCode is the refusal code of a write to an archived repo. A
// push's verdict text starts with RepoArchivedTag, the machine tag gs reads.
const (
	RepoArchivedCode = "repo_archived"
	RepoArchivedTag  = "gs-repo-archived:"
)

// LandMirror is what a land needs to bring the branch it lands into level
// with GitHub first, and to push the result there before moving it.
type LandMirror struct {
	// Remote is the mirror's fetch and push URL, a secret like Remote.URL.
	// "" when the repo does not push to a GitHub mirror: the land then
	// leaves GitHub alone.
	Remote string
	// Known is the tip GitStack last confirmed on GitHub for the branch
	// (the app's lease base for its next push of it), "" when none. A
	// GitHub tip behind GitStack's is GitStack's own pending push only
	// when Known is that tip or an ancestor of it; anything else was moved
	// on GitHub.
	Known string
	// FetchRefused is why the app does not let a fetch write into the repo
	// now (its size cap, a low data volume), "" when it may. A refused
	// fetch lands without consulting GitHub, as a land always did.
	FetchRefused string
}

// MirrorFailure is one mirror ref whose last push failed. Error is the
// raw failure text; the git side redacts and flattens it before showing
// it.
type MirrorFailure struct {
	Ref   string
	At    string
	Error string
}

// Identity is a user as commits and attribution need them. Name and
// Email are the git author the user's land and rebase commits carry, ""
// when those commits carry the server's identity (the user does not post
// as themself).
type Identity struct {
	Handle  string
	Name    string
	Email   string
	IsAdmin bool
}

// LandStage is when in a land ApproveLand is asked.
type LandStage string

const (
	// LandStarting: the stack is resolved and nothing is read or repaired
	// yet. The app checks what does not depend on the plan: a read-only
	// namespace or data volume, and whether the lander may skip checks.
	LandStarting LandStage = "starting"
	// LandPlanned: the plan is built and nothing is written yet. The app
	// checks that the landing reviews are at the tips the lander expected,
	// who may land, approvals and required checks, in that order,
	// before the git side spends work building the new base.
	LandPlanned LandStage = "planned"
)

// LandPlan is a land as ApproveLand decides on it. At LandStarting only
// Repo, Branch, TargetReviewID, LanderULID and SkipChecks are set.
type LandPlan struct {
	Stage          LandStage
	Repo           RepoID
	Branch         string
	TargetReviewID string
	BaseBranch     string
	BaseSHA        string
	MergeKind      string
	// LanderULID is "" for automerge and for the auto-revert watcher
	// (AutoRevert).
	LanderULID string
	AutoRevert bool
	SkipChecks bool
	// Reviews are the reviews landing, bottom first; Uppers the open
	// reviews above them.
	Reviews []LandingReview
	Uppers  []store.Review
	// Config is the default branch's .gitstack policy files.
	Config ConfigFiles
	// BranchSHA is the stack branch's tip, "" when it has none.
	BranchSHA string
	// CIRequested is the tip a CI run was requested for on the top
	// landing review ("" for none); CIRequestedErr is why it could not be
	// read.
	CIRequested    string
	CIRequestedErr error
	// ExpectedTips is LandRequest.ExpectedTips, set at LandPlanned.
	ExpectedTips map[string]string
	// CLABlob is the blob the base's policy.toml cla key names, at the
	// base the land builds on, for the CLA gate on a lane's land; "" when
	// policy.toml names no CLA or the file is absent (CLABlobErr says why
	// it could not be read). A policy.star's signed() path is known only
	// once the app runs the script, so the app reads that blob itself
	// (StatBlob at BaseSHA).
	CLABlob    string
	CLABlobErr error
}

// LandingReview is one review in a LandPlan, with what its approval
// depends on. A failed read is carried rather than failing the land,
// since the app may not need the answer (an owner bypasses approvals).
type LandingReview struct {
	Review     store.Review
	Signals    ReviewSignals
	SignalsErr error
	// TouchesConfig reports an edit to a .gitstack file that needs an
	// owner's LGTM.
	TouchesConfig    bool
	TouchesConfigErr error
	// ChangedFiles are the files the review's latest patchset changes,
	// listed only when Config's policy.toml has path rules; ChangedFilesErr
	// is why they could not be, which holds the review to the strictest
	// rule.
	ChangedFiles    []string
	ChangedFilesErr error
	// PolicyChange is what the review changes, for the base's policy.star,
	// read only when Config has one (policyscript.Path), or when the
	// review changes an owner-controlled file (TouchesConfig, or a failed
	// check), which may be policy.star itself and must pass its own new
	// version (the self-check); PolicyChangeErr is why it could not be
	// read.
	PolicyChange    PolicyChange
	PolicyChangeErr error
	// AuthorEmails are the author emails of the commits in the review's
	// latest patchset, for a lane's land when policy.toml names a CLA or
	// the base has a policy.star (whose signed() names one per review);
	// AuthorEmailsErr is why they could not be read, which refuses it;
	// ErrEmptyAuthorEmail for a commit with no author email.
	AuthorEmails    []string
	AuthorEmailsErr error
}

// ErrEmptyAuthorEmail is a landing commit authored with no email ("Name
// <>"), which names no one a CLA can hold to an agreement.
var ErrEmptyAuthorEmail = errors.New("a commit has no author email")

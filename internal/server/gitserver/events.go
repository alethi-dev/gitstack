package gitserver

import (
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// Event is a fact the git side publishes after a write. The concrete
// types below are the whole set; the app switches on them. They replace
// today's direct post-push and post-land calls: mirror pushes, CI sweeps,
// automerge, the sync meter, SSE, the review display copy and storage
// quota.
type Event interface {
	Header() EventHeader
}

// EventHeader is common to every event.
type EventHeader struct {
	// ID is unique per event, for deduping redelivery.
	ID   string
	Repo RepoID
	At   time.Time
}

// Header returns the event's header.
func (h EventHeader) Header() EventHeader { return h }

// Cause names the operation behind an event.
type Cause string

const (
	CausePush    Cause = "push"
	CauseLand    Cause = "land"
	CauseRestack Cause = "restack"
	CauseAbandon Cause = "abandon"
	CauseReview  Cause = "review"
	CausePull    Cause = "pull"
	// CauseRevert is a revert stack's branch, created on the git side.
	CauseRevert Cause = "revert"
	// CauseRepair is a server-side fix-up of a branch an earlier server
	// write left behind (a land that predates advancing the stack
	// branch), or a move whose operation stopped short (a rebase whose
	// retarget failed). The app mirrors the move and does nothing else.
	CauseRepair Cause = "repair"
	// CauseCatchUp is the review records of a branch caught up to its
	// manifest by someone other than the push's own post-receive (the
	// branch's next pre-receive, the minute job): a BranchesMoved of this
	// cause moves nothing, and has the app sweep the repo's CI requests
	// again, now that the records exist.
	CauseCatchUp Cause = "catchup"
)

// BranchesMoved: branches were created, moved or deleted. One event per
// operation, so the sync meter counts a push once (Cause == CausePush).
// Every accepted push publishes it, even one that moved only its
// manifest (Moves then empty): the push is the metered unit.
type BranchesMoved struct {
	EventHeader
	Cause     Cause
	ActorULID string
	// ActorAgent: ActorULID pushed with an agent's token (gs login
	// --agent), which push(p) reads as p.pusher.agent.
	ActorAgent bool
	// ActorToken is the scoped token ActorULID pushed with, "" for any
	// other credential; the app audits what such a push moved.
	ActorToken string
	// TokenUpdates are every ref update of a push made with a scoped token
	// (ActorToken), manifests and deletes included, for its audit row; nil
	// for any other push.
	TokenUpdates []RefUpdate
	Moves        []BranchMove
	// Lanes are the contributors' lanes a push moved, by stack key
	// (@<ulid>/<branch>). A lane is never a BranchMove: it is never
	// mirrored, and its push is no sync operation of the namespace.
	Lanes []string
	// Tags are the tags a push created or deleted. A tag push carries
	// nothing else (Moves and Lanes are then empty): the app mirrors the
	// tags and meters the push, and the CI sweep has nothing to retire.
	Tags []TagMove
	// StackPush: the push carried a stack's manifest, so its branch is a
	// stack branch, which builds through its reviews, never as a push.
	StackPush bool
}

// TagMove is a tag a push created (Old "") or deleted (New ""). Old and New
// are the tag's object: a commit for a lightweight tag, the tag object for
// an annotated one. A tag never moves from one object to another.
type TagMove struct {
	Name string
	Old  string
	New  string
}

// ReviewsChanged carries every review record an operation wrote, at its
// new version, for the app's display copy and live updates.
type ReviewsChanged struct {
	EventHeader
	Cause   Cause
	Branch  string
	Reviews []ReviewRecord
	// Patchsets are the patchsets the operation allocated, in order; live
	// updates announce each one.
	Patchsets []PatchsetAllocated
	// StackChanged is true when the stack's shape (membership or order)
	// changed, not only a record's fields.
	StackChanged bool
	// Fixes are the issues the stack's manifest names (gs --fixes), as a
	// recorded push left it, for the app's issue links. Only a push
	// carries them. An event an older build queued names numbers, which
	// read as "#<n>". Unfixed are the ones the manifest it replaced named
	// and it does not, whose links the app drops.
	Fixes   manifest.Refs
	Unfixed manifest.Refs `json:",omitempty"`
}

// ServerCommits names the commits an operation wrote with a person as
// their git author (users.CommitIdentity): a squash land of an owner
// branch's review, a server revert, a commit through the API. Rebase lands,
// restacks and a lane's squash keep their commits' own authors, so they
// are never named. The git side publishes it before the operation's
// BranchesMoved, so the app records the commits (server_commits) before
// anything counts them.
type ServerCommits struct {
	EventHeader
	Commits []ServerCommit
}

// ServerCommit is one commit the server wrote, authored as the user
// UserULID.
type ServerCommit struct {
	SHA      string
	UserULID string
}

// RepoSize reports a repo's size on disk after an operation that changed
// it: a push, land, import, fetch and the other writes the git side lists
// with its reporter. Namespace quota is the sum of the latest reports.
// EventHeader.At is when the measurement started. The git side publishes a
// repo's reports in measurement order, so the latest one is current.
// Deleted reports that the repo was removed, so the app drops what it
// holds (Bytes is then 0).
type RepoSize struct {
	EventHeader
	Bytes   int64
	Deleted bool
}

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// History rewrites (docs/design/2026-12-26-rewrite-landed-history.md): the
// record of each one, and what became of every old commit.

// The states of a Rewrite. Its commit map and removed files count while it
// is switched or done.
const (
	// RewriteVerified: checked and waiting for the owner to confirm it.
	RewriteVerified = "verified"
	// RewriteSwitched: the repo serves the new history; steps are left.
	RewriteSwitched = "switched"
	// RewriteDone: every step after the switch has finished.
	RewriteDone = "done"
	// RewriteCancelled: dropped before it was applied.
	RewriteCancelled = "cancelled"
	// RewriteUndoing: taken back, so the repo serves its old history
	// again; steps are left.
	RewriteUndoing = "undoing"
	// RewriteUndone: applied, then taken back.
	RewriteUndone = "undone"
)

var (
	// ErrRewriteWaiting refuses a second rewrite of a repo while one waits
	// to be confirmed.
	ErrRewriteWaiting = errors.New("reviewstore: a rewrite of this repo already waits to be confirmed")
	// ErrLandUnfinished refuses to apply a rewrite while a land of the repo
	// has review records left to write.
	ErrLandUnfinished = errors.New("reviewstore: a land of this repo is not finished")
	// ErrNoRewrite: the repo has no such rewrite in the state asked for.
	ErrNoRewrite = errors.New("reviewstore: no such rewrite")
)

// Rewrite is one history rewrite of a repo.
type Rewrite struct {
	ID    string
	State string
	// OldStore and NewStore are the stores the repo moves between
	// (refstore.SwitchStore).
	OldStore, NewStore string
	// Refs is the value each ref had when the rewrite was made. It is
	// applied only while they still hold.
	Refs map[string]string
	// Report is what the owner reads before confirming, as JSON.
	Report    json.RawMessage
	CreatedAt time.Time
	CreatedBy string
	// AppliedAt is zero, and AppliedBy "", until it is applied.
	AppliedAt time.Time
	AppliedBy string
	// Reason is why, when the person applying it gave one.
	Reason string
	// DeleteNow gives up the time the old store is kept for an undo.
	DeleteNow bool
	// NewRefs are the refs the repo had right after the switch. It can be
	// undone only while they still hold.
	NewRefs map[string]string
	// UndoneAt is zero, and UndoneBy "", until it is undone.
	UndoneAt time.Time
	UndoneBy string
	// Steps are the steps after the switch, by name, each as the git side
	// keeps it.
	Steps map[string]json.RawMessage
}

// OpenRewrite is a rewrite with something left to do: one that waits, or
// one with steps left.
type OpenRewrite struct {
	RepoID, ID, State string
	CreatedAt         time.Time
}

// FileComment is a comment anchored to a file.
type FileComment struct{ ReviewID, CommentID, File string }

// NewRewrite is a verified rewrite to record.
type NewRewrite struct {
	Rewrite
	// Commits maps every old commit whose id changed to its new one.
	Commits map[string]NewCommit
	// RemovedBlobs are the files the old history has and the new one does
	// not.
	RemovedBlobs []string
	// RemovedPaths is a path each of them had, by id. Files of a rewrite
	// from before paths were kept have none.
	RemovedPaths map[string]string `json:",omitempty"`
	// Patchsets are the patchsets whose own diff reads differently.
	Patchsets []PatchsetKey
	// Stacks are the finished stacks whose manifests the new store does
	// not have, by stack key.
	Stacks []string
}

// RemovedFile is a file an applied rewrite removed: its id, and a path it
// had, "" when there is none on record.
type RemovedFile struct {
	SHA, Path string
	RewriteID string
	// AllowedAt is zero, and AllowedBy "", until an owner lets it back in.
	AllowedAt time.Time
	AllowedBy string
}

// NewCommit is the commit an old one became, and its tree.
type NewCommit struct{ SHA, Tree string }

// PatchsetKey names one patchset: R<Review>'s number and the patchset's.
type PatchsetKey struct{ Review, Patchset int }

// ApplyRewrite is a rewrite being applied.
type ApplyRewrite struct {
	ID string
	// By is the user who confirmed it, and Reason why, if they said.
	By, Reason string
	DeleteNow  bool
	// Refs are the new store's. A patchset whose pin is among them must
	// name the commit the pin does.
	Refs map[string]string
	// Recovered applies it again to a database restored to before it. A
	// land of the old history left unfinished there does not stop it.
	Recovered bool
}

// UndoRewrite is a rewrite being taken back.
type UndoRewrite struct {
	ID, By string
	// Refs are the old store's, as ApplyRewrite.Refs.
	Refs map[string]string
}

// RewriteAdmin is the review database's half of history rewrites. Every
// method is keyed by the repo's ID.
type RewriteAdmin interface {
	// RecordRewrite stores a verified rewrite with its commit map and
	// removed files. ErrRewriteWaiting while another one waits.
	RecordRewrite(ctx context.Context, repo Repo, rw NewRewrite) error
	// CancelRewrite drops a verified rewrite: its record stays, its map
	// and removed files go. ErrNoRewrite when it is not waiting.
	CancelRewrite(ctx context.Context, repo Repo, id string) error
	// ApplyRewrite replaces every old commit id in the repo's review data
	// and marks the rewrite switched, on tx: the transaction that moves the
	// repo to its new store (refstore.SwitchStore). It keeps the values it
	// replaces, for an undo. ErrLandUnfinished, and ErrNoRewrite when the
	// rewrite is not waiting.
	ApplyRewrite(ctx context.Context, tx refstore.Tx, repo Repo, a ApplyRewrite) error
	// UndoRewrite puts back every value ApplyRewrite replaced, on tx, and
	// marks the rewrite undoing. What was written since about a new commit
	// names the old one after it. ErrNoRewrite unless the rewrite is the
	// last one applied; ErrLandUnfinished.
	UndoRewrite(ctx context.Context, tx refstore.Tx, repo Repo, u UndoRewrite) error
	// SaveDropped keeps rows a repair deletes from a rewritten repo, with
	// its newest applied rewrite, for an operator.
	SaveDropped(ctx context.Context, repo Repo, rows json.RawMessage) error
	// Rewrites lists the repo's rewrites, newest first.
	Rewrites(ctx context.Context, repo Repo) ([]Rewrite, error)
	// LoadRewrite reads one rewrite with its commit map and removed files.
	// ErrNoRewrite when the repo has none by that id.
	LoadRewrite(ctx context.Context, repo Repo, id string) (NewRewrite, error)
	// OpenRewrites lists every repo's open rewrites, oldest first.
	OpenRewrites(ctx context.Context) ([]OpenRewrite, error)
	// SetRewriteStep records how a step of a rewrite with steps left
	// stands, and with last set marks the rewrite done, or undone. A step
	// that is done already stays as it was.
	SetRewriteStep(ctx context.Context, repo Repo, id, name string, step json.RawMessage, last bool) error
	// CommentsOn returns the comments anchored to any of files that are
	// not deleted, at most limit of them, and how many there are.
	CommentsOn(ctx context.Context, repo Repo, files []string, limit int) ([]FileComment, int, error)
	// RewrittenCommits returns the commit each of shas is now, for those
	// an applied rewrite replaced. It follows every rewrite since, in
	// order, so an id from before two rewrites gives the newest one.
	RewrittenCommits(ctx context.Context, repo Repo, shas []string) (map[string]string, error)
	// RewrittenByPrefix is the full id of the one commit an applied rewrite
	// replaced whose id starts with prefix, in lower case; "" when none or
	// several do.
	RewrittenByPrefix(ctx context.Context, repo Repo, prefix string) (string, error)
	// RemovedBlobs returns which of shas are files an applied rewrite
	// removed and nobody let back in.
	RemovedBlobs(ctx context.Context, repo Repo, shas []string) ([]string, error)
	// RemovedFiles returns those of shas that an applied rewrite removed,
	// let back in or not, each once, with the newest rewrite that did.
	RemovedFiles(ctx context.Context, repo Repo, shas []string) ([]RemovedFile, error)
	// AllowedFiles returns the files of rewrite id that an owner let back
	// in, newest first.
	AllowedFiles(ctx context.Context, repo Repo, id string) ([]RemovedFile, error)
	// AllowBlobs lets removed files back in for good: RemovedBlobs no
	// longer returns them. It reports whether any was held.
	AllowBlobs(ctx context.Context, repo Repo, shas []string, by string) (bool, error)
}

// Rewrites returns the installed RewriteAdmin (UseRepoAdmin), nil when the
// server has no review database wired.
func Rewrites() RewriteAdmin {
	r, _ := RepoAdmins().(RewriteAdmin)
	return r
}

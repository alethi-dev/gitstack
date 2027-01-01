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
}

// NewRewrite is a verified rewrite to record.
type NewRewrite struct {
	Rewrite
	// Commits maps every old commit whose id changed to its new one.
	Commits map[string]NewCommit
	// RemovedBlobs are the files the old history has and the new one does
	// not.
	RemovedBlobs []string
	// Patchsets are the patchsets whose own diff reads differently.
	Patchsets []PatchsetKey
	// Stacks are the finished stacks whose manifests the new store does
	// not have, by stack key.
	Stacks []string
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
	// Rewrites lists the repo's rewrites, newest first.
	Rewrites(ctx context.Context, repo Repo) ([]Rewrite, error)
	// RewrittenCommits returns the commit each of shas is now, for those
	// an applied rewrite replaced. It follows every rewrite since, in
	// order, so an id from before two rewrites gives the newest one.
	RewrittenCommits(ctx context.Context, repo Repo, shas []string) (map[string]string, error)
	// RemovedBlobs returns which of shas are files an applied rewrite
	// removed and nobody let back in.
	RemovedBlobs(ctx context.Context, repo Repo, shas []string) ([]string, error)
}

// Rewrites returns the installed RewriteAdmin (UseRepoAdmin), nil when the
// server has no review database wired.
func Rewrites() RewriteAdmin {
	r, _ := RepoAdmins().(RewriteAdmin)
	return r
}

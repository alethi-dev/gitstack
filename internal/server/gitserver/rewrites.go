package gitserver

import (
	"context"
	"io"
	"strings"
	"time"
)

// Rewrites removes content from a repo's landed history
// (docs/design/2026-12-26-rewrite-landed-history.md). The owner rewrites a
// clone and uploads the result; CheckRewrite holds it against the repo and
// reports what changes, and ApplyRewrite moves the repo to it.
//
// A refusal of any of them is a *RewriteRefusal.
type Rewrites interface {
	// CheckRewrite checks an upload and, when it can be applied, keeps it
	// for RewriteWait. The report of one that cannot, because open stacks
	// are built on commits that change, comes back with no id and
	// Report.Blocking set. Nothing anyone reads changes.
	CheckRewrite(ctx context.Context, req CheckRewriteRequest) (Rewrite, error)
	// ApplyRewrite moves the repo to a checked rewrite: from its return on,
	// no read gives the removed content, on any server. The steps left are
	// done in the background (Rewrite.Steps). Applying one that was applied
	// already returns it as it is.
	ApplyRewrite(ctx context.Context, req ApplyRewriteRequest) (Rewrite, error)
	// CancelRewrite drops a rewrite that waits to be applied.
	CancelRewrite(ctx context.Context, repo RepoID, id string) error
	// ListRewrites lists the repo's rewrites, newest first.
	ListRewrites(ctx context.Context, repo RepoID) ([]Rewrite, error)
	// RewrittenCommits returns the current id of each of shas that an
	// applied rewrite replaced; the others are left out.
	RewrittenCommits(ctx context.Context, repo RepoID, shas []string) (map[string]string, error)
	// CurrentRev is rev, one that names no commit (ErrUnknownRev), with the
	// commit id in it replaced by the id an applied rewrite gave that
	// commit; "" when there is none. An abbreviated id has to match one
	// replaced commit only. It costs nothing on a repo never rewritten.
	CurrentRev(ctx context.Context, repo RepoID, rev string) (string, error)
}

// RewriteWait is how long a checked rewrite can be applied, and how long
// the old history is kept after it is.
const RewriteWait = 7 * 24 * time.Hour

// CheckRewriteRequest is an upload: the bundle git made of the rewritten
// clone, the commit map git filter-repo wrote, and the value each ref had
// when the clone was made.
type CheckRewriteRequest struct {
	Repo      RepoID
	Bundle    io.Reader
	CommitMap io.Reader
	Lease     map[string]string
	ActorULID string
}

// ApplyRewriteRequest confirms a checked rewrite. DeleteNow gives up the
// time the old history is kept for an undo.
type ApplyRewriteRequest struct {
	Repo      RepoID
	ID        string
	ActorULID string
	Reason    string
	DeleteNow bool
}

// The states of a Rewrite.
const (
	RewriteVerified  = "verified"  // waits to be applied
	RewriteSwitched  = "switched"  // applied, with steps left
	RewriteDone      = "done"      // applied
	RewriteCancelled = "cancelled" // dropped, or left past RewriteWait
	RewriteUndone    = "undone"    // applied, then taken back
)

// Rewrite is one history rewrite of a repo.
type Rewrite struct {
	ID        string
	State     string
	Report    RewriteReport
	CreatedAt time.Time
	CreatedBy string
	AppliedAt time.Time
	AppliedBy string
	Reason    string
	DeleteNow bool
	// Steps are the steps after the switch, by name (RewriteStep*).
	Steps map[string]RewriteStep
}

// The steps after the switch, in the order they run.
const (
	RewriteStepMarker = "marker" // mark the old store in the bucket
	RewriteStepApp    = "app"    // the app's own tables
	RewriteStepFiles  = "files"  // let the old files be deleted
)

// RewriteStepOrder is every step, in order.
var RewriteStepOrder = []string{RewriteStepMarker, RewriteStepApp, RewriteStepFiles}

// RewriteStep is how one step stands. It is finished once DoneAt is set.
type RewriteStep struct {
	DoneAt    time.Time `json:"done_at,omitzero"`
	SkippedBy string    `json:"skipped_by,omitempty"`
	Error     string    `json:"error,omitempty"`
	Tries     int       `json:"tries,omitempty"`
}

// Finished reports whether nothing is left of the step.
func (s RewriteStep) Finished() bool { return !s.DoneAt.IsZero() }

// The codes of a RewriteRefusal.
const (
	RewriteRefsMoved       = "refs_moved"
	RewriteMapInvalid      = "commit_map_invalid"
	RewriteCommitUnmapped  = "commit_unmapped"
	RewriteCommitDropped   = "commit_dropped"
	RewriteCommitMissing   = "commit_missing"
	RewriteHistoryChanged  = "history_changed"
	RewriteTagInvalid      = "tag_invalid"
	RewriteBundleInvalid   = "bundle_invalid"
	RewriteNothingToChange = "nothing_changed"
	RewriteBringsBack      = "removed_content"
	RewriteWaiting         = "rewrite_waiting"
	RewriteNotFound        = "rewrite_not_found"
	RewriteExpired         = "rewrite_expired"
	RewriteBusy            = "rewrite_busy"
)

// RewriteRefusal is a rewrite the server does not take. Items names what it
// is about (refs or commits), the first few of them.
type RewriteRefusal struct {
	Code, Message string
	Items         []string
}

func (r *RewriteRefusal) Error() string {
	if len(r.Items) == 0 {
		return r.Message
	}
	return r.Message + ": " + strings.Join(r.Items, ", ")
}

// RewriteReport is what the owner reads before confirming.
type RewriteReport struct {
	Commits        int    `json:"commits"`
	Rewritten      int    `json:"rewritten"`
	FirstRewritten string `json:"first_rewritten"`
	// Files are the paths whose content changed in some commit, most
	// commits first; FileCount counts them all.
	Files     []RewrittenFile `json:"files"`
	FileCount int             `json:"file_count"`
	// Refs are the branches and tags that move.
	Refs []RewrittenRef `json:"refs"`
	// Authors, Dates and Messages count the commits whose author or
	// committer, dates or message differ; Unsigned those that lost a
	// signature.
	Authors  int `json:"authors"`
	Dates    int `json:"dates"`
	Messages int `json:"messages"`
	Unsigned int `json:"unsigned"`
	// Blocking are the open stacks built on commits that change.
	Blocking []string `json:"blocking,omitempty"`
	// LeftBehind are refs GitStack does not know, which the new repo will
	// not have.
	LeftBehind []string `json:"left_behind,omitempty"`
	// Diffs are the patchsets whose own diff reads differently, and Lost
	// the ones no ref keeps, whose diff is gone after the rewrite.
	Diffs []RewrittenPatchset `json:"diffs,omitempty"`
	Lost  []RewrittenPatchset `json:"lost,omitempty"`
	// Comments are the comments on changed files, which the rewrite leaves
	// as they are; CommentCount counts them all.
	Comments     []RewrittenFileComment `json:"comments,omitempty"`
	CommentCount int                    `json:"comment_count"`
}

// RewrittenFile is one path of a RewriteReport.
type RewrittenFile struct {
	Path    string `json:"path"`
	Commits int    `json:"commits"`
}

// RewrittenRef is one branch or tag of a RewriteReport. SameFiles is set
// when the new commit has the same files as the old one.
type RewrittenRef struct {
	Name      string `json:"name"`
	Old       string `json:"old"`
	New       string `json:"new"`
	SameFiles bool   `json:"same_files"`
}

// RewrittenPatchset names one patchset.
type RewrittenPatchset struct {
	ReviewID string `json:"review_id"`
	Patchset int    `json:"patchset"`
}

// RewrittenFileComment is a comment on a changed file.
type RewrittenFileComment struct {
	ReviewID  string `json:"review_id"`
	CommentID string `json:"comment_id"`
	File      string `json:"file"`
}

// RewrittenRepo is what changed in a repo's history.
type RewrittenRepo struct {
	Repo RepoID
	// Commits maps each removed commit to its replacement.
	Commits map[string]string
	// Files are the paths whose content changed; nil when there were too
	// many to list.
	Files []string
}

// AppliedRewrite is what the audit log says of a rewrite. It names no file:
// a name can be the content being removed.
type AppliedRewrite struct {
	Repo           RepoID
	ID             string
	ActorULID      string
	Reason         string
	OldTip, NewTip string // the default branch's
	Rewritten      int    // commits
}

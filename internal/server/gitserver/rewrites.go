package gitserver

import (
	"context"
	"io"
	"net/url"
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
	// tried before it returns, or after with req.Background, and again every
	// so often (Rewrite.Steps). Applying one that was applied already returns
	// it as it is.
	ApplyRewrite(ctx context.Context, req ApplyRewriteRequest) (Rewrite, error)
	// CancelRewrite drops a rewrite that waits to be applied.
	CancelRewrite(ctx context.Context, repo RepoID, id string) error
	// ResumeRewrite tries the steps left of an applied rewrite now, which
	// the server otherwise does every so often. A step that fails again is
	// in the result, not an error.
	ResumeRewrite(ctx context.Context, req ResumeRewriteRequest) (Rewrite, error)
	// ListRewrites lists the repo's rewrites, newest first.
	ListRewrites(ctx context.Context, repo RepoID) ([]Rewrite, error)
	// GetRewrite is one of them. For one that waits it also says which refs
	// changed since (Rewrite.Moved). RewriteNotFound.
	GetRewrite(ctx context.Context, repo RepoID, id string) (Rewrite, error)
	// RewriteCommits lists the commits a rewrite gives a new id, each once,
	// under the first branch that has it: the default branch, then the
	// others by name, lanes, tags, and last the ones only reviews keep.
	// Titles are the new commits', since an old one can hold what was
	// removed. Nothing for a rewrite that was dropped or taken back.
	RewriteCommits(ctx context.Context, req RewriteCommitsRequest) ([]RewrittenBranch, error)
	// RewriteFiles lists how the first limit files of a waiting rewrite's
	// report change in the newest commit each one changes in. A file whose
	// commit is not on record (RewrittenFile.Old) is listed as it changes at
	// the default branch's tip, or left out. RewriteNotFound once the
	// rewrite no longer waits.
	RewriteFiles(ctx context.Context, repo RepoID, id string, limit int) ([]RewrittenFileChange, error)

	// RemovedFiles returns those of blobs, object ids, that a rewrite
	// removed, whether an owner let them back in or not. A path can be what
	// was removed, so only an owner may see it.
	RemovedFiles(ctx context.Context, repo RepoID, blobs []string) ([]RemovedFile, error)
	// AllowRemovedFiles lets files that a rewrite removed back in: a push
	// may bring blobs, their object ids, again. RewriteFileNotRemoved when
	// no rewrite holds any of them out.
	AllowRemovedFiles(ctx context.Context, repo RepoID, blobs []string, actorULID string) error

	// GitHubOpen reports whether GitHub still lacks the repo's rewritten
	// history: nothing is fetched from it, and nothing lands.
	GitHubOpen(ctx context.Context, repo RepoID) (bool, error)
	// AnyRewritten reports whether any repo of the server is on a rewritten
	// history. A build from before rewrites cannot find those repos.
	AnyRewritten(ctx context.Context) (bool, error)

	// The ways out, for an operator.

	// UndoRewrite moves the repo back to the history it had before its last
	// rewrite. It is refused once any ref changed after the rewrite
	// (RewriteRefsMoved), since that work would be lost, and once the old
	// files are deleted (RewriteFilesGone).
	UndoRewrite(ctx context.Context, repo RepoID, id, actorULID string) (Rewrite, error)
	// SkipRewriteStep gives up a step that keeps failing, so the ones after
	// it go on. RewriteStepsSkippable are the ones it takes.
	SkipRewriteStep(ctx context.Context, repo RepoID, id, step, actorULID string) (Rewrite, error)
	// RecoverRewrite applies a rewrite again that the database has
	// forgotten, because it was restored to before it. The repo is offline
	// until then. RewriteNotFound when there is nothing to recover.
	RecoverRewrite(ctx context.Context, repo RepoID, actorULID string) (Rewrite, error)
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
	// Background returns once the repo has moved, with the steps after that
	// still running.
	Background bool
}

// ResumeRewriteRequest names a rewrite with steps left. With Background
// they run after the return, and the steps that failed read as not tried
// until they have an answer.
type ResumeRewriteRequest struct {
	Repo       RepoID
	ID         string
	Background bool
}

// The states of a Rewrite.
const (
	RewriteVerified  = "verified"  // waits to be applied
	RewriteSwitched  = "switched"  // applied, with steps left
	RewriteDone      = "done"      // applied
	RewriteCancelled = "cancelled" // dropped, or left past RewriteWait
	RewriteUndoing   = "undoing"   // taken back, with steps left
	RewriteUndone    = "undone"    // applied, then taken back
)

// Rewrite is one history rewrite of a repo.
type Rewrite struct {
	ID        string        `json:"id"`
	State     string        `json:"state"`
	Report    RewriteReport `json:"report"`
	CreatedAt time.Time     `json:"created_at"`
	CreatedBy string        `json:"created_by"`
	AppliedAt time.Time     `json:"applied_at,omitzero"`
	AppliedBy string        `json:"applied_by,omitempty"`
	Reason    string        `json:"reason,omitempty"`
	DeleteNow bool          `json:"delete_now,omitempty"`
	UndoneAt  time.Time     `json:"undone_at,omitzero"`
	UndoneBy  string        `json:"undone_by,omitempty"`
	// Steps are the steps after the switch, or after the undo, by name
	// (RewriteStep*).
	Steps map[string]RewriteStep `json:"steps,omitempty"`
	// Moved are the refs that changed since a waiting rewrite was made, so
	// it can no longer be applied. Only GetRewrite fills it in.
	Moved []string `json:"moved,omitempty"`
	// Allowed are the files it removed that an owner let back in, newest
	// first. Only GetRewrite fills it in.
	Allowed []RemovedFile `json:"allowed,omitempty"`
}

// RemovedFile is a file a rewrite removed: its object id, and a path it had,
// "" when there is none on record.
type RemovedFile struct {
	ID        string `json:"id"`
	Path      string `json:"path,omitempty"`
	RewriteID string `json:"rewrite_id"`
	// AllowedAt is zero, and AllowedBy "", until an owner lets it back in.
	AllowedAt time.Time `json:"allowed_at,omitzero"`
	AllowedBy string    `json:"allowed_by,omitempty"`
}

// AllowFilesMax is how many files one visit of the page that lets removed
// files back in takes.
const AllowFilesMax = 5

// AllowFilesPath is the address of the page where an owner of repo lets blobs
// back in: the first AllowFilesMax of them.
func AllowFilesPath(repo RepoID, blobs []string) string {
	q := url.Values{"file": blobs[:min(len(blobs), AllowFilesMax)]}
	return "/" + repo.String() + "/settings/removed-file?" + q.Encode()
}

// RewriteCommitsRequest asks for a rewrite's commits: Limit of them in all,
// with every branch's count, or with Ref set, Limit of that one's after the
// first Skip.
type RewriteCommitsRequest struct {
	Repo        RepoID
	ID          string
	Ref         string
	Skip, Limit int
}

// RewrittenInReviews is the RewrittenBranch.Ref of the commits no branch or
// tag has any more, and only reviews keep.
const RewrittenInReviews = "refs/gitstack/reviews"

// RewrittenBranch is the commits of a rewrite listed under one ref, newest
// first. Total counts them all.
type RewrittenBranch struct {
	Ref     string
	Total   int
	Commits []RewrittenCommit
}

// RewrittenCommit is a commit's old and new id, its title, and the review it
// landed with or is the tip of, if any.
type RewrittenCommit struct {
	Old, New string
	Title    string
	ReviewID string
}

// The steps after the switch, in the order they run.
const (
	RewriteStepMarker = "marker" // mark the old store in the bucket
	RewriteStepApp    = "app"    // the app's own tables
	RewriteStepGitHub = "github" // give the GitHub mirror the new history
	RewriteStepFiles  = "files"  // let the old files be deleted
)

// RewriteStepOrder is every step, in order.
var RewriteStepOrder = []string{RewriteStepMarker, RewriteStepApp, RewriteStepGitHub, RewriteStepFiles}

// RewriteStepsSkippable are the steps SkipRewriteStep takes. Without the
// app's step some pages show old ids, which lead on to the new ones.
// Without GitHub's, the mirror keeps the old history on the branches and
// tags that were not pushed, and GitStack goes back to following it.
var RewriteStepsSkippable = []string{RewriteStepApp, RewriteStepGitHub}

// RewriteStep is how one step stands. It is finished once DoneAt is set.
type RewriteStep struct {
	DoneAt    time.Time `json:"done_at,omitzero"`
	SkippedBy string    `json:"skipped_by,omitempty"`
	Error     string    `json:"error,omitempty"`
	Tries     int       `json:"tries,omitempty"`
	TriedAt   time.Time `json:"tried_at,omitzero"`
	// Code says which of the cases below the GitHub step is in, "" for any
	// other. Branches are the ones it is about.
	Code     string   `json:"code,omitempty"`
	Branches []string `json:"branches,omitempty"`
}

// The RewriteStep.Codes.
const (
	// RewriteGitHubPushing: nothing failed, and the pushes go on.
	RewriteGitHubPushing = "pushing"
	// RewriteGitHubAhead: Branches have commits there that GitStack lacks,
	// and wait for a person.
	RewriteGitHubAhead = "ahead"
	// RewriteGitHubNone: finished with no mirror to push to.
	RewriteGitHubNone = "no_mirror"
)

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
	RewriteFilesGone       = "rewrite_files_gone"
	RewriteStepRequired    = "rewrite_step_required"
	RewriteFileNotRemoved  = "file_not_removed"

	// RewriteGitHubOpen is the code of the Refusal of a fetch from GitHub,
	// and of a land, while a rewrite's GitHub step is open.
	RewriteGitHubOpen = "rewrite_github_open"
)

// RewriteRefusal is a rewrite the server does not take. Items names what it
// is about (refs or commits), the first few of them.
type RewriteRefusal struct {
	Code, Message string
	Items         []string
	// Allow are the removed files an owner would have to let back in for a
	// RewriteBringsBack to pass, nil when that would not do.
	Allow []string
}

func (r *RewriteRefusal) Error() string {
	if len(r.Items) == 0 {
		return r.Message
	}
	return r.Message + ": " + strings.Join(r.Items, ", ")
}

// RewriteReport is what the owner reads before confirming. Once the rewrite
// is applied or cancelled it no longer names the files, since a name can be
// what was removed: FileCount stays, and Comments keep their ids.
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
	// GitHub is what happens on the mirror, nil for a repo with none.
	GitHub *RewriteGitHub `json:"github,omitempty"`
}

// RewriteGitHub is a rewrite's part on the repo's GitHub mirror.
type RewriteGitHub struct {
	Repo string `json:"repo"` // owner/name
	// Branches and Tags are force-pushed there: GitHub has each at a commit
	// the rewrite replaces.
	Branches []string `json:"branches,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	// Ahead are the branches with commits GitStack does not have. Nothing
	// overwrites them, and the step waits until a person settles them.
	Ahead []string `json:"ahead,omitempty"`
	// Unknown are other branches and tags at something GitStack does not
	// have: it cannot tell whether they hold what is being removed.
	Unknown []string `json:"unknown,omitempty"`
	// Pulls are the pull requests whose head is a commit the rewrite
	// replaces, and PullsUnknown counts those at one GitStack does not have.
	// GitHub keeps a pull request's commits, and takes no push over them.
	Pulls        []int `json:"pulls,omitempty"`
	PullsUnknown int   `json:"pulls_unknown,omitempty"`
	// Rules are, by branch, GitHub's rules that refuse the push.
	Rules map[string]string `json:"rules,omitempty"`
	// Error says what could not be read there.
	Error string `json:"error,omitempty"`
}

// RewrittenFile is one path of a RewriteReport. Old is the newest commit
// whose copy of it changes, and New what that commit becomes; both are empty
// in a report from before they were kept.
type RewrittenFile struct {
	Path    string `json:"path"`
	Commits int    `json:"commits"`
	Old     string `json:"old,omitempty"`
	New     string `json:"new,omitempty"`
}

// RewrittenFileChange is how a file differs between Old, a commit, and New,
// the one that replaces it.
type RewrittenFileChange struct {
	FileChange
	Old, New string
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
	// Undone is set for one taken back, whose NewTip is the old history's,
	// and Recovered for one applied again to a restored database.
	Undone, Recovered bool
}

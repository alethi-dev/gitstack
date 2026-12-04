package gitserver

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Lifecycle creates, imports, deletes and repairs repos. Scratch sweeps,
// land-journal recovery at startup, the push-state repair the reconcile
// poll runs and other janitor work are the git side's own background
// jobs, not operations.
//
// Create and import run before the app registers the repo, and the app
// deletes what they made (DeleteRepo) when its own half fails. Both refuse
// with ErrRepoExists when something already occupies the repo's place,
// which the app must never delete: it is a leftover the operator inspects.
// A failed import leaves nothing behind; a create that fails past the
// existence check may leave the repo, for the caller to delete or keep.
type Lifecycle interface {
	// CreateRepo makes an empty repo whose HEAD names DefaultBranch
	// ("main" when empty), with one empty commit on main when Seed is
	// set. Failures past the existence check are *StepError
	// ("git_init", "default_branch", "hook_install").
	CreateRepo(ctx context.Context, req CreateRepoRequest) error
	// ImportRepo mirrors Remote into a new repo, dropping refs outside
	// branches and tags, points HEAD at DefaultBranch and installs the
	// hooks. It refuses past MaxBytes (*RepoTooLargeError) or, with
	// StopOnLowDisk, when the volume runs low on space mid-clone
	// (ErrLowDisk). Failures past the clone are *StepError
	// ("default_branch", "hook_install").
	ImportRepo(ctx context.Context, req ImportRepoRequest) (ImportResult, error)
	// DeleteRepo removes the repo and forgets every per-repo state the
	// git side holds for it. Deleting a repo that is already gone
	// succeeds.
	DeleteRepo(ctx context.Context, repo RepoID) error
	// Repair runs an operator repair on one repo.
	Repair(ctx context.Context, req RepairRequest) (RepairReport, error)
	// MeasureRepo measures the repo on disk now, without reporting it: the
	// quota measure (git's transient scratch left out, what RepoSize
	// reports) or, with Raw, every file's bytes. A repo with nothing on disk
	// measures 0; the walk is best-effort and never fails.
	MeasureRepo(ctx context.Context, req MeasureRequest) (int64, error)
	// SeedRepo writes fixed content the app ships (the demo repo) into a
	// repo: commits built from whole file trees, and a stack of open reviews
	// over them with its manifest and branch. It is never fed what a user
	// sends: it bypasses the push path and its gates. Unless the repo
	// exists already, it is made with no seed commit and main as its
	// default branch, as CreateRepo makes it. The seed is then one write
	// to the repo, and nothing is published. A repo the seed cannot create
	// or lock fails as CreateRepo would; any other failure is a *StepError
	// naming the step: "build commits", "build reviews", "write manifest"
	// or "write branch ref".
	SeedRepo(ctx context.Context, req SeedRepoRequest) (SeedRepoResult, error)
	// RenameRepo renames the repo within its namespace
	// (docs/design/2026-12-01-repo-rename.md): under the repo's write
	// lease, so no push, land or stack operation is in flight, it stamps
	// the new name into the repo's review records and has the app commit
	// the rename (RenameCallbacks.CommitRename). The repo stays where its
	// id places it. It refuses with ErrRepoBusy while a push of the repo
	// has not finished (its post-receive would run under the old name),
	// and returns the app's error as it is.
	RenameRepo(ctx context.Context, req RenameRepoRequest) error
	// ArchiveRepo archives the repo, or unarchives it: under the repo's
	// write lease, so nothing that started before an archive finishes
	// after it, it has the app record the change
	// (ArchiveCallbacks.CommitArchive) and returns the app's error as it
	// is.
	ArchiveRepo(ctx context.Context, req ArchiveRepoRequest) error
}

// ArchiveRepoRequest archives the repo (Archived) or unarchives it, by
// the user ActorULID.
type ArchiveRepoRequest struct {
	Repo      RepoID
	Archived  bool
	ActorULID string
}

// ArchiveCallbacks is the app's part of an archive: the git side calls it
// with the repo's write lease held.
type ArchiveCallbacks interface {
	CommitArchive(ctx context.Context, repo RepoID, archived bool, actorULID string) error
}

// RenameRepoRequest names the repo and the name it takes in its
// namespace.
type RenameRepoRequest struct {
	Repo    RepoID
	NewName string
}

// RenameCallbacks is the app's part of a rename: the git side calls it
// with the repo's write lease held, after the review records carry the new
// name. CommitRename records the new name (the registry row and the old
// name's redirect). An error undoes the records' new name.
type RenameCallbacks interface {
	CommitRename(ctx context.Context, repo RepoID, newName string) error
}

// SeedRepoRequest is the content SeedRepo writes.
type SeedRepoRequest struct {
	Repo RepoID
	// Commits are written in order. Parent is the index of an earlier
	// commit, or -1 for a root commit.
	Commits []SeedCommit
	// Stacks open a review per SeedReview, stack by stack in order, so
	// review ids follow the slice (landed stacks first reads like the
	// repo's history).
	Stacks []SeedStack
}

// SeedCommit is one commit: Files is its whole tree, path to contents
// (paths may name subdirectories). Times are RFC 3339.
type SeedCommit struct {
	Files          map[string]string
	Parent         int
	AuthorName     string
	AuthorEmail    string
	AuthorWhen     string
	CommitterName  string
	CommitterEmail string
	CommitterWhen  string
	Message        string
	// Branch, when set, is created at the commit right after it is written.
	// A branch that already exists keeps its tip, which then stands in for
	// the commit: as a later commit's parent and in the result.
	Branch string
}

// SeedStack is a stack of reviews, one commit each, bottom first, on
// Branch over the commit Base. An open stack's Branch is created at the
// top review's commit once the reviews and the manifest are written.
type SeedStack struct {
	Branch     string
	BaseBranch string
	Base       int
	CreatedAt  string
	AuthorULID string
	Reviews    []SeedReview
	// Landed, when set, records every review as landed: their commits are
	// the squash commits already on BaseBranch, and no branch or manifest
	// is written.
	Landed *SeedLanding
	// Description is the open stack's description (gs stack describe),
	// dated CreatedAt; "" writes none.
	Description string
}

// SeedLanding is how a landed SeedStack landed: when, by whom, and the
// land id its reviews share.
type SeedLanding struct {
	At     string
	ByULID string
	LandID string
}

// SeedReview is one review of a SeedStack: its title, its commit (an
// index into Commits) and its first patchset's push id.
type SeedReview struct {
	Title  string
	Commit int
	PushID string
	// CreatedAt dates the review and its patchset; "" uses the stack's.
	CreatedAt string
	// ReviewerULIDs are the review's requested reviewers.
	ReviewerULIDs []string
}

// SeedRepoResult is what SeedRepo wrote: each commit's id and tree, in
// request order, and each stack's review ids, bottom first.
type SeedRepoResult struct {
	Commits   []string
	Trees     []string
	ReviewIDs [][]string
}

// MeasureRequest names the repo to measure and how.
type MeasureRequest struct {
	Repo RepoID
	Raw  bool
}

var (
	// ErrRepoExists: something already occupies the new repo's place.
	ErrRepoExists = errors.New("bare repo directory already exists")
	// ErrLowDisk: the git side's volume ran low on free space mid-write,
	// so the write was abandoned and its partial output removed.
	ErrLowDisk = errors.New("data volume low on free space")
)

// RepoTooLargeError refuses an import whose clone grew past
// ImportRepoRequest.MaxBytes. Size is what was measured on disk.
type RepoTooLargeError struct {
	Size int64
}

func (e *RepoTooLargeError) Error() string { return "repository too large" }

// CreateRepoRequest names the new repo.
type CreateRepoRequest struct {
	Repo          RepoID
	DefaultBranch string
	Seed          bool
}

// ImportRepoRequest names the new repo and where to copy it from.
// MaxBytes 0 means no cap.
type ImportRepoRequest struct {
	Repo          RepoID
	Remote        Remote
	DefaultBranch string
	MaxBytes      int64
	StopOnLowDisk bool
}

// ImportResult describes the imported repo.
type ImportResult struct {
	// PrunedRefs counts the refs dropped for being outside branches and
	// tags.
	PrunedRefs int
}

// RepairKind selects an operator repair.
type RepairKind string

const (
	// RepairAudit reports invalid review records; RepairPruneInvalid
	// deletes them.
	RepairAudit        RepairKind = "audit"
	RepairPruneInvalid RepairKind = "prune_invalid"
	// RepairRestoreBase moves BaseBranch back to SHA. It refuses
	// (*Refusal) once any review has landed (landed_history_exists),
	// when SHA is not a commit in the repo (unknown_commit), or when SHA
	// is not an ancestor of every open review's tip (base_not_ancestor).
	RepairRestoreBase RepairKind = "restore_base"
	// RepairRemeasure measures the repo on disk and reports its size
	// (RepoSize), for a size that went stale behind the git side's back
	// (an operator edit on disk) and for the app's first-boot backfill.
	// The report's Bytes is the measurement.
	RepairRemeasure RepairKind = "remeasure"
	// RepairPushState runs the push-state repair a receive-pack advertise
	// runs (issue #263: patchset pins left at missing objects), for a repo
	// nobody is pushing to. Changed reports a
	// repair. Like the advertise's, it takes the repo lock itself and
	// reports no size.
	RepairPushState RepairKind = "push_state"
	// RepairSkipPush force-records Branch on a repo whose review data is
	// in Postgres, for a branch whose catch-up keeps failing: every
	// manifest row whose tip is not its review's latest patchset gets a
	// patchset attributed to the system user (force_push, which resets
	// LGTMs, or initial for a review with none), and the recorded manifest
	// moves to the manifest ref. With DryRun it only reports what it would
	// write. BaseBranch is the repo's default branch. The report's
	// SkipPush says what it found and wrote.
	RepairSkipPush RepairKind = "skip_push"
	// RepairRaiseCounters raises the repo's review database counters past
	// every review number its git refs name (patchset pins and manifests)
	// and past Floor, and its push counter past every P<n> its records
	// hold: what a Postgres restore needs before the server serves again
	// (gitstack-server reviews raise-counters). The report's Counters
	// holds the counters it raised to.
	RepairRaiseCounters RepairKind = "raise_counters"
)

// RepairRequest is one repair. Branch, BaseBranch and SHA are used by the
// kinds that name them.
type RepairRequest struct {
	Repo       RepoID
	Kind       RepairKind
	Branch     string
	BaseBranch string
	SHA        string
	DryRun     bool
	// Floor is the highest review number the app's tables name for the
	// repo, for RepairRaiseCounters; for
	// RepairRestoreBase, the highest number the restoring clone's stack
	// names, which the review counter is raised to.
	Floor int
}

// RepairReport is what a repair found or changed.
type RepairReport struct {
	// Changed reports a write.
	Changed bool
	// Before and After are the base tips around a RepairRestoreBase.
	Before string
	After  string
	// Audit is RepairAudit's finding.
	Audit *store.AuditReport
	// Prune is what RepairPruneInvalid deleted, or would delete.
	Prune *store.PruneReport
	// Bytes is RepairRemeasure's measurement.
	Bytes int64
	// SkipPush is what RepairSkipPush found and wrote, or would write.
	SkipPush *SkipPushReport
	// Counters is what RepairRaiseCounters set.
	Counters *ReviewCountersReport
}

// ReviewCountersReport is the counters raise-counters left in the review
// database.
type ReviewCountersReport struct {
	NextReview int `json:"next_review"`
	NextPush   int `json:"next_push"`
}

// SkipPushReport is a RepairSkipPush: the branch's state before, and the
// patchsets it writes (or, on a dry run, would).
type SkipPushReport struct {
	Branch string `json:"branch"`
	// Manifest is the branch's manifest ref; Recorded the manifest its
	// records reflected before, "" for none.
	Manifest string `json:"manifest"`
	Recorded string `json:"recorded"`
	// Failures and LastError are the branch's catch-up failures in a row
	// and the last one's text.
	Failures  int    `json:"failures"`
	LastError string `json:"last_error,omitempty"`
	// Unreadable says why the manifest could not be read, when it could
	// not: then no patchset is written and the manifest is recorded as one
	// with no rows.
	Unreadable string            `json:"unreadable,omitempty"`
	Patchsets  []SkippedPatchset `json:"patchsets"`
	DryRun     bool              `json:"dry_run"`
	// Written is true when the records and the recorded manifest were
	// written.
	Written bool `json:"written"`
}

// SkippedPatchset is one patchset a skip-push writes.
type SkippedPatchset struct {
	ReviewID string `json:"review_id"`
	Num      int    `json:"num"`
	Kind     string `json:"kind"`
	// FromTip is the review's latest tip before ("" for none), ToTip the
	// manifest row's.
	FromTip string `json:"from_tip,omitempty"`
	ToTip   string `json:"to_tip"`
	// Created is true when the review had no record and gets one.
	Created bool `json:"created"`
	// Unreadable says why git cannot read the row's slice, when it cannot
	// (a tip gc pruned): then no patchset is written (Num and Kind are
	// zero) and landing the review is refused until it is pushed again.
	Unreadable string `json:"unreadable,omitempty"`
}

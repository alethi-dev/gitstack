package gitserver

import (
	"context"
	"errors"
	"io"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Diffs is what the diff pages read: a review patchset's compare bases,
// file lists, per-file diffs, the files either side of a diff, the commit
// page's diff, the uncovered segment above a stack and the branch-delta
// preview. Commit and tree ids cross as full hex ids. The diff caches
// (file lists, name-status, replayed bases) live here, with the repos;
// rendering (highlighting, hunk parsing) stays with the app.
type Diffs interface {
	// ReviewDiffBase resolves the compare bases a review patchset can be
	// viewed against and the one req.Base selects. A "patchset:N" base
	// whose patchset sat on a different base is replayed onto the
	// current patchset's base (a tree id, cached), so the diff shows the
	// review's own evolution rather than the drift below it; a replay
	// that conflicts keeps the prior tip. ErrReviewNotFound,
	// ErrPatchsetNotFound, ErrUnknownDiffBase.
	ReviewDiffBase(ctx context.Context, req ReviewDiffBaseRequest) (ReviewDiffTarget, error)
	// PatchsetDiff resolves a review patchset's own diff, the one gs
	// review diff shows: from the patchset's recorded base (for a review
	// synced from a GitHub pull request, the commit the PR branched from
	// that base), or for a bottom review recorded with no base, the
	// merge-base of its tip with the base branch, to its tip. The review
	// page's default compare base is the same commit on a review's latest
	// patchset. With req.Stat it also sizes the diff, counted as FileList
	// counts it and cached by base and tip. ErrReviewNotFound,
	// ErrPatchsetNotFound.
	PatchsetDiff(ctx context.Context, req PatchsetDiffRequest) (PatchsetDiff, error)
	// ReviewSizes sizes the latest patchset's own diff of each of revs,
	// by review id: the size PatchsetDiff with Stat gives it. A review
	// with no patchset, or whose size could not be read, is left out.
	// The sizes are kept in memory by what decides each diff, so sizing
	// the same reviews again runs no git.
	ReviewSizes(ctx context.Context, repo RepoID, revs []*store.Review) (map[string]DiffStat, error)
	// FileList summarizes what changed across rng, one row per file in
	// git's order, with renames detected.
	FileList(ctx context.Context, repo RepoID, rng DiffRange) (FileList, error)
	// FileDiff streams the unified diff of one file across req.Range to
	// w, pairing a rename with its old path. It stops after req.MaxBytes
	// and reports the cut in Truncated. ErrPathNotFound when the file is
	// not part of the diff.
	FileDiff(ctx context.Context, req FileDiffRequest, w io.Writer) (FileDiffInfo, error)
	// DiffBlob streams the file at req.Path in req.Commit, which may name
	// a commit or a tree (a replayed compare base is a tree), looked up
	// the way git does for <rev>:<path>. ErrPathNotFound when there is
	// no such object. The reader fails with ErrBlobTooLarge once more
	// than req.MaxBytes (when > 0) have been read, and Close reports a
	// read git could not finish.
	DiffBlob(ctx context.Context, req BlobRequest) (BlobInfo, io.ReadCloser, error)
	// CommitDiff resolves rev to a commit and the base the commit page
	// diffs it against: its first parent, or the empty tree for a root
	// commit. ErrUnknownRev.
	CommitDiff(ctx context.Context, repo RepoID, rev string) (CommitDiff, error)
	// CommitTree is the tree id of a commit.
	CommitTree(ctx context.Context, repo RepoID, commit string) (string, error)
	// MergeBase is the best common ancestor of commits a and b (full
	// ids), the base a three-dot compare diffs from. found is false
	// when the two share no history.
	MergeBase(ctx context.Context, repo RepoID, a, b string) (base string, found bool, err error)
	// UncoveredDiff is the diff target of branch's uncovered commits (the
	// ones above its manifest's top review); found is false when there
	// are none.
	UncoveredDiff(ctx context.Context, repo RepoID, branch string) (target UncoveredDiff, found bool, err error)
	// UncoveredSegment is the run of commits on branch above base (the
	// manifest's top review tip the caller holds), nil when there is
	// none.
	UncoveredSegment(ctx context.Context, repo RepoID, branch, base string) (*Segment, error)
	// PreviewBranchDelta sizes the review CreateReview would open over
	// the commits req.Compare has and req.Base lacks, under the same
	// rules. A pair the rules refuse comes back as the *StackError
	// CreateReview would return. It takes no lock, so its verdict is
	// advisory until the create re-checks.
	PreviewBranchDelta(ctx context.Context, req BranchDeltaRequest) (BranchDeltaPreview, error)
}

// ErrUnknownDiffBase: a compare base key the review patchset does not
// offer.
var ErrUnknownDiffBase = errors.New("unknown review diff base")

// DiffRange is the two sides of a diff. Base is a commit or tree id; ""
// means the merge-base of Tip and BaseBranch (a bottom review recorded
// with no base).
type DiffRange struct {
	Base       string
	Tip        string
	BaseBranch string
	// Rewrite is the id of a history rewrite that waits to be confirmed:
	// Base and Tip may then be commits of the repo or of the history it
	// would get. RewriteNotFound once it no longer waits.
	Rewrite string
}

// FileList is a diff's files and the base it was computed from (Base
// resolved when the range left it "").
type FileList struct {
	Base  string
	Files []FileChange
}

// FileChange is one file's row in a file list.
type FileChange struct {
	Path string
	// OldPath is a rename's or copy's source path.
	OldPath string
	// Status is git's name-status letter: A, M, D, R, C or T ("M" for a
	// row git's name-status did not report).
	Status  string
	Added   int
	Removed int
	// Binary is true when git counts no lines for the file.
	Binary bool
}

// FileDiffRequest names one file to diff.
type FileDiffRequest struct {
	Repo     RepoID
	Range    DiffRange
	Path     string
	MaxBytes int64
}

// FileDiffInfo reports how a streamed diff ended.
type FileDiffInfo struct {
	// Base is the resolved base of the range.
	Base string
	// Change is the file's row: its status and, for a rename, old path.
	Change    FileChange
	Truncated bool
}

// ReviewDiffBaseRequest names a review patchset and the compare base to
// select ("branch", "parent", "recorded" or "patchset:N"; "" picks the
// default: the parent review's tip mid-stack, else the base branch).
type ReviewDiffBaseRequest struct {
	Repo     RepoID
	ReviewID string
	Patchset int
	Base     string
	// Review is the review as the caller already read it (the review
	// page's aggregate); nil has the git side read the review and its
	// branch's manifest itself.
	Review *DiffReview
}

// PatchsetDiffRequest names a review patchset (0 for the latest).
type PatchsetDiffRequest struct {
	Repo     RepoID
	ReviewID string
	Patchset int
	// Review is the review as the caller already read it; nil has the git
	// side read the review record itself. PatchsetDiff reads its
	// BaseBranch, Origin, LandedBaseSHA and Patchsets.
	Review *DiffReview
	// Stat asks for the diff's size too.
	Stat bool
}

// PatchsetDiff is a patchset's own diff: Base to Tip, both commit ids.
type PatchsetDiff struct {
	Patchset int
	Base     string
	Tip      string
	// Stat is the diff's size, set when the request asked for it.
	Stat *DiffStat
}

// DiffStat sizes a diff: its changed files and their added and removed
// lines (a binary file counts no lines).
type DiffStat struct {
	Files   int
	Added   int
	Removed int
}

// DiffReview is the part of a review its compare bases depend on.
type DiffReview struct {
	BranchName      string
	BaseBranch      string
	Origin          string
	PositionInStack int
	// LandedBaseSHA is the commit a landed review's commits sit on
	// (store.Review.LandedBaseSHA); a bottom review whose tip is already
	// on its base branch diffs from it.
	LandedBaseSHA string
	// Patchsets need Num, TipSHA, TipTreeSHA, BaseSHA and BaseTreeSHA.
	Patchsets []store.Patchset
	Manifest  *manifest.Manifest
}

// ReviewDiffTarget is a patchset's resolved diff: the selected base, its
// tip, and every base it could be viewed against.
type ReviewDiffTarget struct {
	BaseSHA     string
	BaseTreeSHA string
	TipSHA      string
	TipTreeSHA  string
	BaseBranch  string
	Selected    DiffBase
	Options     []DiffBase
}

// DiffBase is one compare base on offer.
type DiffBase struct {
	Key         string
	Label       string
	Detail      string
	BaseSHA     string
	BaseTreeSHA string
	IsDefault   bool
	IsSelected  bool
}

// CommitDiff is a commit and the base its page diffs it against.
type CommitDiff struct {
	Commit   Commit
	Base     string
	BaseTree string
}

// UncoveredDiff is the diff target of a branch's uncovered commits.
type UncoveredDiff struct {
	Segment     Segment
	BaseTreeSHA string
	// BaseReview is the stack's top review, the segment's base.
	BaseReview string
}

// BranchDeltaRequest names the pair a branch-delta review would cover.
type BranchDeltaRequest struct {
	Repo          RepoID
	Base          string
	Compare       string
	DefaultBranch string
}

// BranchDeltaPreview sizes a branch-delta review.
type BranchDeltaPreview struct {
	Commits int
	Files   int
	Added   int
	Removed int
	// DefaultTitle is the title the review gets when the form leaves it
	// blank: the compare tip's subject, else "compare → base".
	DefaultTitle string
}

package gitserver

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ReviewChecks are the reads a review write makes before AppendOps, so
// each write keeps refusing in the order it always has (a thread that does
// not exist before a body that does not parse). They read the same git
// state AppendOps then writes to, without a lock, as the app always has:
// per-user op refs are lock-free by design.
type ReviewChecks interface {
	// Comment finds a comment by id among every reviewer's ops on a
	// review. ErrCommentNotFound when there is none.
	Comment(ctx context.Context, repo RepoID, reviewID, commentID string) (projection.Comment, error)
	// OwnComment finds a comment by id among actorULID's own ops on a
	// review, the only comments that actor may edit or delete.
	// ErrCommentNotFound when there is none.
	OwnComment(ctx context.Context, repo RepoID, reviewID, actorULID, commentID string) (projection.Comment, error)
	// LGTMs is a review's LGTM state by reviewer.
	LGTMs(ctx context.Context, repo RepoID, reviewID string) (map[string]projection.LGTM, error)
	// TouchesConfig reports whether rev's latest patchset edits a .gitstack
	// file that needs an owner's LGTM.
	TouchesConfig(ctx context.Context, repo RepoID, rev store.Review) (bool, error)
	// ChangedFiles lists the files rev's latest patchset changes against
	// its base: whether a review with no policy.star in force adds one.
	ChangedFiles(ctx context.Context, repo RepoID, rev store.Review) ([]string, error)
}

// PolicyChange is what a review changes, as its policy.star sees it. Its
// Key (policyscript.Change.Key) names it: RepoFacts and ReviewSnapshot
// carry it without its Diffs (WithoutDiffs), and the app reads the whole
// change (ReviewReads.PolicyChange) only for a script whose result on it
// is not memoized.
type PolicyChange struct {
	policyscript.Change
	// TouchesScript: the review's latest patchset adds, changes, deletes
	// or renames policyscript.Path.
	TouchesScript bool `json:"touches_script,omitempty"`
	// NewScript is the review's own policy.star, its body at the tip,
	// when TouchesScript and the file is there; nil otherwise.
	NewScript []byte `json:"new_script,omitempty"`
}

// WithoutDiffs is pc with its Diffs left out, as RepoFacts and
// ReviewSnapshot carry it: a review's diff can be a MiB, and a script
// whose result is memoized by Key never reads it.
func (pc PolicyChange) WithoutDiffs() PolicyChange {
	pc.Diffs = nil
	return pc
}

var (
	// ErrCommentNotFound: no comment has that id.
	ErrCommentNotFound = errors.New("comment not found")
	// ErrBranchNotFound: the repo has no such branch.
	ErrBranchNotFound = errors.New("branch not found")
	// ErrOpIDCollision: an op id in an AppendOps request is already on the
	// actor's op ref, or appears twice in the request. The error text
	// names the id.
	ErrOpIDCollision = ops.ErrOpIDCollision
	// ErrOpContention: AppendOps lost its compare-and-swap on the actor's
	// op ref to concurrent writers too many times in a row.
	ErrOpContention = refs.ErrRefContention
	// ErrInvalidText: an op or a description holds text review data cannot
	// store (a NUL character, or text that is not valid UTF-8). The error
	// text names the field.
	ErrInvalidText = ops.ErrInvalidText
	// ErrLGTMOutdated: an LGTM names a patchset that a later patchset of a
	// kind that resets LGTMs replaced. Only review data on Postgres checks
	// it. The error text names both patchsets.
	ErrLGTMOutdated = store.ErrLGTMOutdated
)

// PushFacts reads what a ref update outside a review changes, for the
// base branch's push(p).
type PushFacts interface {
	// PushChange is the change from base to tip (full commit ids): its
	// files with their diffs, capped as a review's are, and its commits,
	// as push(p) reads them in p.files and p.commits.
	PushChange(ctx context.Context, repo RepoID, base, tip string) (policyscript.Change, error)
}

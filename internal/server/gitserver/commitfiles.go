package gitserver

import (
	"errors"
	"path"
	"strings"
	"unicode/utf8"
)

// CommitFilesRequest is a commit built on the server from file contents,
// with no clone: POST /commits, which `gs repo commit` sends.
//
// The commit's parent is Base, a full commit id, never whatever Branch
// holds when the request arrives. An existing Branch must still be at
// Base, so a commit never overwrites work its author did not see; a new
// Branch may start from any commit.
//
// On a branch with a stack, the commit extends the top review (a new
// patchset), unless NewReview opens a review on top of it. On a branch
// with no stack, NewReview opens the branch's first review; without it the
// branch just moves. The result is what a `gs push` of the same commit
// would record. An edit below the top of a stack is refused: it needs a
// clone.
type CommitFilesRequest struct {
	Repo   RepoID
	Branch string
	Base   string
	Edits  []FileEdit
	// Message is the commit message; its first line titles a new review
	// when Title is "".
	Message string
	// Author is the commit's author and committer.
	Author CommitAuthor
	// ActorULID is the user committing: the review's author and the
	// pusher the patchset records.
	ActorULID string
	// ActorAgent is set when ActorULID committed with an agent's token:
	// the patchset is recorded as pushed by an agent.
	ActorAgent bool
	// ActorToken is the scoped token ActorULID committed with, "" for any
	// other credential: the push is then held to the token's branches as
	// a git push made with it is (PushAuthorization.TokenID).
	ActorToken string
	NewReview  bool
	Title      string
	// DefaultBranch is the repo's default branch, which a new stack lands
	// into.
	DefaultBranch string
}

// FileEdit sets one file's contents, or deletes it. A modified file keeps
// its mode; a new one is a regular file (100644).
type FileEdit struct {
	Path    string
	Content []byte
	Delete  bool
}

// CommitAuthor is a commit's author identity.
type CommitAuthor struct {
	Name  string
	Email string
}

// CommitFilesResult is the commit CommitFiles wrote and where it went.
type CommitFilesResult struct {
	Commit string
	Branch string
	// Base is the commit's parent.
	Base string
	// CreatedBranch is true when the commit created Branch.
	CreatedBranch bool
	// Review is the review the commit opened or extended, nil when it is
	// in none (a branch with no stack, or commits above the top review).
	Review *CommittedReview
	// Warning is set when the commit is on Branch but recording it on its
	// review failed, as a push whose post-receive fails; Review is then
	// nil.
	Warning string
}

// CommittedReview is the review a commit landed in and the patchset it
// allocated there.
type CommittedReview struct {
	ReviewID string
	Patchset int
	// Kind is the patchset's classification (initial, fast_forward, ...).
	Kind    string
	Created bool
}

// MaxCommitPathBytes caps a path in a CommitFiles edit.
const MaxCommitPathBytes = 4096

// ValidateCommitPath reports whether p may be written by a commit: a clean
// path relative to the repo root, with no ".", ".." or ".git" segment, no
// backslash, no control byte, and valid UTF-8.
func ValidateCommitPath(p string) error {
	switch {
	case p == "":
		return errors.New("empty path")
	case len(p) > MaxCommitPathBytes:
		return errors.New("path is too long")
	case !utf8.ValidString(p):
		return errors.New("path is not valid UTF-8")
	case strings.HasPrefix(p, "/"):
		return errors.New("path must be relative to the repo root")
	case strings.Contains(p, "\\"):
		return errors.New("path must not contain a backslash")
	case path.Clean(p) != p:
		return errors.New("path must be clean (no empty segments or trailing slash)")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return errors.New("path must not contain control characters")
		}
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return errors.New("path must not contain . or .. segments")
		}
		// git refuses a .git segment in any spelling a case-insensitive or
		// Windows file system reads as .git.
		if lower := strings.TrimRight(strings.ToLower(seg), ". "); lower == ".git" || lower == "git~1" {
			return errors.New("path must not contain a .git segment")
		}
	}
	return nil
}

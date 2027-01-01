package gitserver

import (
	"context"
	"io"
	"time"
)

// Reads serves repo content: refs, trees, files and history. The code
// browser, repo home and history pages are built from it.
//
// A rev is in the reads' grammar (ParseRev: a branch, tag or commit id
// with plain ~N/^N steps; anything else is ErrInvalidRev); a branch name
// wins over a tag or commit prefix of the same spelling.
// Reads that take a commit want the full id ResolveRev returned, so one
// page reads one snapshot even if the branch moves mid-request.
type Reads interface {
	// Refs lists the repo's branches and names its default branch.
	Refs(ctx context.Context, repo RepoID) (Refs, error)
	// Tags lists the repo's tags, name to object (the tag object of an
	// annotated tag).
	Tags(ctx context.Context, repo RepoID) (map[string]string, error)
	// ResolveRev resolves rev to a commit id. A branch resolves from its
	// ref alone, so a branch that names no commit is only reported
	// (ErrUnknownRev) by the reads that then use the id.
	ResolveRev(ctx context.Context, repo RepoID, rev string) (ResolvedRev, error)
	// ListTrees lists several directories of one commit in one call (the
	// code browser's pane plus every open sidebar folder). A path that is
	// missing or is a file is reported in its listing's State, not as an
	// error.
	ListTrees(ctx context.Context, req ListTreesRequest) ([]TreeListing, error)
	// StatBlob describes a file without reading its bytes.
	StatBlob(ctx context.Context, req BlobRequest) (BlobInfo, error)
	// OpenBlob streams a file's bytes. It refuses a file larger than
	// req.MaxBytes with ErrBlobTooLarge before reading any. The caller
	// closes the reader.
	OpenBlob(ctx context.Context, req BlobRequest) (BlobInfo, io.ReadCloser, error)
	// Commits describes the commit each rev names, in order (a repo
	// home's branch tips in one call). A rev that resolves to nothing
	// gets a zero Commit.
	Commits(ctx context.Context, repo RepoID, revs []string) ([]Commit, error)
	// Log walks history back from a commit, newest first.
	Log(ctx context.Context, req LogRequest) ([]Commit, error)
	// CountCommits counts, per range, the commits reachable from Include
	// but not from Exclude. A range whose revs do not resolve counts -1.
	CountCommits(ctx context.Context, repo RepoID, ranges []CommitRange) ([]int, error)
}

// Refs is a repo's branch list.
type Refs struct {
	// DefaultBranch is the branch HEAD names, or "" when HEAD is detached
	// or names no existing branch.
	DefaultBranch string
	// Branches is every branch, sorted by name.
	Branches []Branch
}

// Branch is one branch and the commit it points at.
type Branch struct {
	Name string
	SHA  string
}

// ResolvedRev is a rev resolved to its commit.
type ResolvedRev struct {
	SHA string
	// Branch is true when the rev named a branch, not a fixed commit.
	Branch bool
}

// ListTreesRequest names the directories to list. "" is the root.
type ListTreesRequest struct {
	Repo   RepoID
	Commit string
	Paths  []string
	// WithSizes fills each file entry's Size, which costs an object
	// lookup per file.
	WithSizes bool
}

// TreeState says whether a requested directory could be listed.
type TreeState string

const (
	TreeListed  TreeState = "listed"
	TreeMissing TreeState = "missing"
	TreeNotADir TreeState = "not_a_dir"
)

// TreeListing is one directory: directories first, then files, each by
// name.
type TreeListing struct {
	Path    string
	State   TreeState
	Entries []TreeEntry
}

// EntryKind tells a directory from a file.
type EntryKind string

const (
	EntryTree EntryKind = "tree"
	// EntryBlob is any non-directory entry: files, symlinks, submodules.
	EntryBlob EntryKind = "blob"
)

// TreeEntry is one name in a directory listing.
type TreeEntry struct {
	Name string
	Kind EntryKind
	// Mode is git's octal file mode, e.g. "100644".
	Mode string
	// Size is a file's byte size when the listing asked for sizes.
	Size int64
	// SHA is the entry's object id: a file's blob id, so a client can tell
	// whether its copy differs without downloading the file.
	SHA string
}

// BlobRequest names one file in one commit.
type BlobRequest struct {
	Repo   RepoID
	Commit string
	Path   string
	// MaxBytes caps OpenBlob; 0 means no cap.
	MaxBytes int64
	// Rewrite is DiffRange.Rewrite, for DiffBlob alone.
	Rewrite string
}

// BlobInfo describes a file without its bytes.
type BlobInfo struct {
	BlobSHA string
	Mode    string
	Size    int64
}

// Commit describes one commit.
type Commit struct {
	SHA           string
	Parents       []string
	Subject       string
	Message       string
	AuthorName    string
	AuthorEmail   string
	AuthorTime    time.Time
	CommitterTime time.Time
}

// LogRequest walks history back from From, optionally only commits that
// touched Path (a literal path, not a pattern).
type LogRequest struct {
	Repo  RepoID
	From  string
	Path  string
	Limit int
}

// CommitRange is the commits reachable from Include but not Exclude.
type CommitRange struct {
	Include string
	Exclude string
}

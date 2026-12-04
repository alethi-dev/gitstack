package gitserver

import (
	"errors"
)

// RepoID names a repo across the boundary. ID is the repo's stable id
// (#304), minted when the repo is created and never changed: the git side
// places the repo by it alone, so a rename is the app's row update and
// touches no files. Namespace and Name are the repo's current name, for
// the review records, messages and logs the git side writes; they never
// locate the repo. Callers build it from the app's repo record and pass
// it back unchanged.
type RepoID struct {
	ID        string
	Namespace string
	Name      string
}

// RepoIDFor returns the RepoID of the repo with id, registered as ns/name.
func RepoIDFor(id, ns, name string) RepoID {
	return RepoID{ID: id, Namespace: ns, Name: name}
}

// NamespaceName returns the repo's current name; ok is false when either
// part is missing.
func (id RepoID) NamespaceName() (ns, name string, ok bool) {
	if id.Namespace == "" || id.Name == "" {
		return "", "", false
	}
	return id.Namespace, id.Name, true
}

// String is the repo's name, "ns/name", as records and logs spell it.
func (id RepoID) String() string {
	return id.Namespace + "/" + id.Name
}

// Errors every operation may return. They cross the boundary as values,
// so callers match them with errors.Is.
var (
	// ErrRepoNotFound: the ID names no repo the git side holds.
	ErrRepoNotFound = errors.New("repo not found")
	// ErrRepoBusy: the repo's write is held by another operation past
	// the time the caller waits for it (a push behind a long push under
	// the storage core). Nothing was done; a retry may succeed.
	ErrRepoBusy = errors.New("repo busy")
	// ErrUnknownRev: a rev or commit id names no commit.
	ErrUnknownRev = errors.New("unknown rev")
	// ErrPathNotFound: a path does not exist in the commit's tree.
	ErrPathNotFound = errors.New("path not found")
	// ErrNotATree: a path expected to be a directory is a file.
	ErrNotATree = errors.New("not a tree")
	// ErrNotABlob: a path expected to be a file is a directory.
	ErrNotABlob = errors.New("not a blob")
	// ErrBlobTooLarge: a file exceeds the caller's byte cap. It is
	// reported before any bytes are read.
	ErrBlobTooLarge = errors.New("blob too large")
	// ErrReviewNotFound: the repo holds no review with that id.
	ErrReviewNotFound = errors.New("review not found")
	// ErrPatchsetNotFound: the review has no patchset with that number.
	ErrPatchsetNotFound = errors.New("patchset not found")
	// ErrNotModified: a conditional read's ETag still matches.
	ErrNotModified = errors.New("not modified")
	// ErrStale: a write's expected state no longer holds; reread and
	// retry.
	ErrStale = errors.New("stale")
)

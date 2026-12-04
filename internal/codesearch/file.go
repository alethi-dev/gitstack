package codesearch

import (
	"context"
	"errors"
	"sort"
)

// Errors File returns for a path it will not serve.
var (
	// ErrNoFile is returned for a path that is not a file in the commit's
	// tree (or is a symlink).
	ErrNoFile = errors.New("codesearch: no such file")
	// ErrFileTooLarge is returned for a file over MaxBlobBytes.
	ErrFileTooLarge = errors.New("codesearch: file too large")
	// ErrBinaryFile is returned for a binary file.
	ErrBinaryFile = errors.New("codesearch: binary file")
)

// File returns the content of the text file at path in commit sha (a full
// commit id) of the bare repo at gitDir, and its blob id. It reads through
// the same listing, cat-file pool and blob cache as a search, so a file a
// search just matched is served from memory, and path is only ever
// compared against the listing: it never reaches git. content may be
// the cache's own copy; callers must not modify it.
func (e *Engine) File(ctx context.Context, gitDir, sha, path string) (content []byte, blobID string, err error) {
	if !ValidSHA(sha) {
		return nil, "", ErrBadRevision
	}
	l, err := e.Listing(ctx, gitDir, sha)
	if err != nil {
		return nil, "", err
	}
	i := sort.Search(len(l.Entries), func(i int) bool { return l.Entries[i].Path >= path })
	if i == len(l.Entries) || l.Entries[i].Path != path || l.Entries[i].IsSymlink() {
		return nil, "", ErrNoFile
	}
	ent := l.Entries[i]
	if ent.Size > e.opts.MaxBlobBytes {
		return nil, "", ErrFileTooLarge
	}
	var got blob
	if err := e.readBlobs(ctx, gitDir, []Entry{ent}, func(_ int, b blob) error {
		got = b
		return nil
	}); err != nil {
		return nil, "", err
	}
	if got.binary {
		return nil, "", ErrBinaryFile
	}
	return got.data, ent.Blob, nil
}

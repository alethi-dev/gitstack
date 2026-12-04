package gitserver

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/codesearch"
)

// Search runs code search, symbol search and go-to-references against one
// commit (a full id). Results reuse codesearch's plain-data types; the
// engine, its cat-file pool and its caches live on the git side with the
// repo, and its errors (codesearch.ErrBadPattern, ErrBusy, ...) come back
// as values for errors.Is.
type Search interface {
	Search(ctx context.Context, repo RepoID, commit string, q codesearch.Query) (*codesearch.Result, error)
	Symbols(ctx context.Context, repo RepoID, commit, query string, limit int) (*codesearch.Symbols, error)
	// References finds definitions and uses of name clicked at site in
	// file from. The enclosing-block scopes that resolve a click come
	// from the tree-sitter block query on the git side, cached by blob.
	References(ctx context.Context, repo RepoID, commit, name, from string, site codesearch.Site) (*codesearch.References, error)
	// Paths lists every file path in the commit, in the engine's listing
	// order (file finder, History path filter).
	Paths(ctx context.Context, repo RepoID, commit string) ([]string, error)
	// File reads one file as search reads it: from the engine's cache,
	// capped and text only (codesearch.ErrNoFile, ErrBinaryFile,
	// ErrFileTooLarge). It is a search hit's file, bounded by the
	// engine's cap, so it crosses whole.
	File(ctx context.Context, repo RepoID, commit, path string) (SearchFile, error)
}

// SearchFile is one file read through Search.
type SearchFile struct {
	Content []byte
	BlobID  string
}

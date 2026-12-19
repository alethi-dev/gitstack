package server

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/ui/testdata/diffviewer"
)

func TestHunkCacheRoundTripAndClone(t *testing.T) {
	reviewHunkCache = &hunkCacheStore{entries: map[string]*FileDiff{}}
	key := hunkCacheKey(gitserver.RepoIDFor("01J000000000000000000000R1", "r", "r"), "aaa", "bbb", "ttt", "main.go")
	if _, ok := reviewHunkCache.get(key); ok {
		t.Fatal("expected miss on empty cache")
	}

	op := "old.go"
	num := 3
	orig := &FileDiff{
		Path:    "main.go",
		OldPath: &op,
		Status:  "modified",
		Hunks: []DiffHunk{{
			OldStart: 1, NewStart: 1,
			Lines: []DiffLine{{Kind: "context", Content: "x", NewNum: &num}},
		}},
	}
	reviewHunkCache.put(key, orig)

	got, ok := reviewHunkCache.get(key)
	if !ok {
		t.Fatal("expected hit")
	}
	if got.Path != "main.go" || got.Status != "modified" || len(got.Hunks) != 1 || len(got.Hunks[0].Lines) != 1 {
		t.Fatalf("round-trip mismatch: %+v", got)
	}

	// Mutating the returned slice must not corrupt the cached value.
	got.Hunks[0].Lines = append(got.Hunks[0].Lines, DiffLine{Kind: "add", Content: "y"})
	got2, _ := reviewHunkCache.get(key)
	if len(got2.Hunks[0].Lines) != 1 {
		t.Fatalf("cache mutated through returned slice: got %d lines", len(got2.Hunks[0].Lines))
	}
}

func TestComputeFileDiffUsesHunkCache(t *testing.T) {
	reviewHunkCache = &hunkCacheStore{entries: map[string]*FileDiff{}}
	fx, err := diffviewer.Build(t.TempDir())
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}

	first, err := ComputeFileDiff(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.BaseSHA, fx.Patchset2TipSHA, fx.BaseTreeSHA, "", "added.txt")
	if err != nil {
		t.Fatalf("first compute: %v", err)
	}
	if len(reviewHunkCache.entries) != 1 {
		t.Fatalf("want exactly 1 cached entry after first compute, got %d", len(reviewHunkCache.entries))
	}

	// Poison the stored entry; a second call that hits the cache returns the
	// poisoned value, proving it served from cache instead of recomputing.
	for k := range reviewHunkCache.entries {
		reviewHunkCache.entries[k].Status = "POISONED"
	}
	second, err := ComputeFileDiff(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.BaseSHA, fx.Patchset2TipSHA, fx.BaseTreeSHA, "", "added.txt")
	if err != nil {
		t.Fatalf("second compute: %v", err)
	}
	if second.Status != "POISONED" {
		t.Fatalf("second call did not hit cache: status=%q (first=%q)", second.Status, first.Status)
	}
	if first.Status == "POISONED" {
		t.Fatal("first result aliased the cached entry; clone-on-put failed")
	}
}

// blobErrDiffs is a gitserver.Diffs whose DiffBlob fails with err.
type blobErrDiffs struct {
	gitserver.Diffs
	err error
}

func (d blobErrDiffs) DiffBlob(context.Context, gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	return gitserver.BlobInfo{}, nil, d.err
}

// TestComputeFileDiffSkipsCacheOnFailedBlobRead: a blob read that fails
// for any reason but the blob being absent or over the cap marks the diff
// incomplete and keeps it out of the cache, so the next request computes
// it in full.
func TestComputeFileDiffSkipsCacheOnFailedBlobRead(t *testing.T) {
	fx, err := diffviewer.Build(t.TempDir())
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	gitDiffs := testLocal(t, fx.BareRepoPath)
	repo := testRepo(t, fx.BareRepoPath)
	compute := func(diffs gitserver.Diffs) *FileDiff {
		t.Helper()
		fd, err := ComputeFileDiff(context.Background(), diffs, repo, fx.BaseSHA, fx.Patchset2TipSHA, fx.BaseTreeSHA, "", "modified.go")
		if err != nil {
			t.Fatalf("compute: %v", err)
		}
		return fd
	}
	highlighted := func(fd *FileDiff) bool {
		for _, h := range fd.Hunks {
			for _, ln := range h.Lines {
				if ln.HTML != "" {
					return true
				}
			}
		}
		return false
	}

	reviewHunkCache = &hunkCacheStore{entries: map[string]*FileDiff{}}
	fd := compute(blobErrDiffs{Diffs: gitDiffs, err: errors.New("transient")})
	if !fd.Incomplete {
		t.Fatal("a failed blob read must mark the diff incomplete")
	}
	if n := len(reviewHunkCache.entries); n != 0 {
		t.Fatalf("an incomplete diff was cached (%d entries)", n)
	}

	fd = compute(gitDiffs)
	if fd.Incomplete {
		t.Fatal("a diff whose reads succeed must be complete")
	}
	if !highlighted(fd) {
		t.Fatal("want at least one highlighted line once the reads succeed")
	}
	if n := len(reviewHunkCache.entries); n != 1 {
		t.Fatalf("want 1 cached entry after a complete compute, got %d", n)
	}

	// An absent blob is settled by the commits: complete, and cached.
	reviewHunkCache = &hunkCacheStore{entries: map[string]*FileDiff{}}
	fd = compute(blobErrDiffs{Diffs: gitDiffs, err: gitserver.ErrPathNotFound})
	if fd.Incomplete {
		t.Fatal("ErrPathNotFound must count as complete")
	}
	if n := len(reviewHunkCache.entries); n != 1 {
		t.Fatalf("want 1 cached entry for a settled read, got %d", n)
	}
}

package server

import (
	"context"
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

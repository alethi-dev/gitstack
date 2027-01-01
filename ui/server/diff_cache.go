package server

import (
	"sync"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

const reviewDiffCacheMaxEntries = 256

// repoKey is repo as a process-wide cache key: its stable id, so a repo
// deleted and created again under the same name starts cold, plus its
// name, so repos with no id (unregistered, which every read refuses) never
// share entries.
func repoKey(repo gitserver.RepoID) string {
	return repo.ID + "\x00" + repo.String()
}

// hunkCacheKey identifies one file's computed diff. The base/tip are commit
// SHAs (immutable content) and baseTree is part of the ETag identity, so a
// given key always maps to the same diff — entries never need invalidation.
// The base passed here must be the RESOLVED base SHA, not the (possibly empty)
// request base, or different base branches would collide.
func hunkCacheKey(repo gitserver.RepoID, base, tip, baseTree, file string) string {
	return repoKey(repo) + "\x00" + base + "\x00" + tip + "\x00" + baseTree + "\x00" + file
}

type hunkCacheStore struct {
	mu      sync.Mutex
	entries map[string]*FileDiff
	order   []string
}

var reviewHunkCache = &hunkCacheStore{entries: map[string]*FileDiff{}}

func init() {
	gitcaches.Register(reviewHunkCache.clear)
	gitcaches.Register(repoFactsCache.clear)
}

func (c *hunkCacheStore) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.order = nil
}

func (c *hunkCacheStore) get(key string) (*FileDiff, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fd, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	return cloneFileDiff(fd), true
}

func (c *hunkCacheStore) put(key string, fd *FileDiff) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok {
		c.order = append(c.order, key)
	}
	c.entries[key] = cloneFileDiff(fd)
	c.evictLocked()
}

func (c *hunkCacheStore) evictLocked() {
	for len(c.entries) > reviewDiffCacheMaxEntries && len(c.order) > 0 {
		victim := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, victim)
	}
}

// cloneFileDiff returns a copy whose Hunks/Lines slices are independent of the
// cached value, so a caller can't mutate the cache through the returned slice.
// The immutable pointer fields (OldPath, OldNum/NewNum) are shared by value.
func cloneFileDiff(in *FileDiff) *FileDiff {
	if in == nil {
		return nil
	}
	out := *in
	if in.Hunks != nil {
		out.Hunks = make([]DiffHunk, len(in.Hunks))
		for i, h := range in.Hunks {
			out.Hunks[i] = h
			if h.Lines != nil {
				lines := make([]DiffLine, len(h.Lines))
				copy(lines, h.Lines)
				out.Hunks[i].Lines = lines
			}
		}
	}
	return &out
}

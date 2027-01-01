package local

import (
	"maps"
	"slices"
	"sync"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// diffCacheMaxEntries bounds each diff cache; the oldest-inserted entry is
// evicted first. Every key is made of immutable object ids (a resolved
// base, never a branch name), so an entry never goes stale.
const diffCacheMaxEntries = 256

// diffPairKey names one base→tip diff of the repo at bare.
func diffPairKey(bare, base, tip string) string {
	return bare + "\x00" + base + "\x00" + tip
}

// fifoCache is a mutex-guarded map evicting in insertion order. clone
// copies a value in and out, so callers never share the cached one.
type fifoCache[V any] struct {
	mu      sync.Mutex
	entries map[string]V
	order   []string
	clone   func(V) V
	max     int
}

// newFIFOCache is a cache of diffCacheMaxEntries entries.
func newFIFOCache[V any](clone func(V) V) *fifoCache[V] {
	return newSizedFIFOCache(diffCacheMaxEntries, clone)
}

// newSizedFIFOCache is a cache of at most max entries.
func newSizedFIFOCache[V any](max int, clone func(V) V) *fifoCache[V] {
	c := &fifoCache[V]{entries: map[string]V{}, clone: clone, max: max}
	gitcaches.Register(c.clear)
	return c
}

func (c *fifoCache[V]) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.order = nil
}

func (c *fifoCache[V]) get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.entries[key]
	if !ok {
		return v, false
	}
	return c.clone(v), true
}

func (c *fifoCache[V]) put(key string, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok {
		c.order = append(c.order, key)
	}
	c.entries[key] = c.clone(v)
	for len(c.entries) > c.max && len(c.order) > 0 {
		victim := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, victim)
	}
}

var (
	// nameStatusCache holds `git diff -M --name-status` per base→tip,
	// shared by file lists and per-file diffs.
	nameStatusCache = newFIFOCache(maps.Clone[map[string]nameStatus])
	// fileListCache holds file lists per base→tip.
	fileListCache = newFIFOCache(slices.Clone[[]gitserver.FileChange])
	// replayTreeCache holds replayed patchset bases (see replayTree), ""
	// for a replay that failed.
	replayTreeCache = newFIFOCache(func(s string) string { return s })
)

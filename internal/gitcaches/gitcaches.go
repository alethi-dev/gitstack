// Package gitcaches empties the process's in-memory caches of things read
// from git.
//
// A commit, file or folder never changes, so those caches are keyed by
// its id and need no invalidation, with one exception: when a repo's
// history is rewritten to remove something, no cache may hand it out
// again. That is rare, so rather than work out which entries a rewrite
// concerns, every cache is emptied, and refills as it is used.
//
// Every cache whose values come from a repo's content registers itself
// where it is made.
package gitcaches

import "sync"

var (
	mu     sync.Mutex
	clears []func()
)

// Register adds a cache for the life of the process. clear drops every
// entry and is safe to call at any time.
func Register(clear func()) {
	mu.Lock()
	defer mu.Unlock()
	clears = append(clears, clear)
}

// Clear empties every registered cache. A read that began before it may
// still store what it read, so a caller that has to be sure clears again
// once those reads are done.
func Clear() {
	mu.Lock()
	fs := clears
	mu.Unlock()
	for _, f := range fs {
		f()
	}
}

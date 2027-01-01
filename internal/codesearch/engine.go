// Package codesearch is the in-process code search engine behind "find
// references" and the Code / Symbols sections of the navbar search.
//
// It reads a bare repo with exactly two git invocations, both through the
// hardened runner in internal/gitcmd (sanitized env, no global or system
// config, hooks off, pager off):
//
//   - `ls-tree -r -z -l --end-of-options <sha>`, where sha is a validated
//     full 40/64-hex commit id resolved by the caller, and
//   - a long-lived `cat-file --batch`, whose stdin only ever receives object
//     ids parsed (and hex-validated) out of that listing.
//
// No user string ever reaches git's argv, its stdin, or a shell: patterns,
// identifiers and path globs are matched in Go, with linear-time matchers
// only (bytes.Index and RE2). Every cache is keyed by the repo's git dir as
// well as the object id, so one repo's cached content is never served for
// another's.
package codesearch

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// ErrBadRevision is returned when a commit id is not a full 40- or 64-hex
// object id. Callers resolve branch names and short forms before calling in;
// nothing unresolved reaches git.
var ErrBadRevision = errors.New("codesearch: revision must be a full commit id")

// CommandFunc builds a git command. The engine's only runner is
// gitcmd.Command; tests wrap it to record every argv.
type CommandFunc func(ctx context.Context, opts gitcmd.Options, args ...string) *exec.Cmd

// Options tunes an Engine. Zero fields take the defaults below.
type Options struct {
	// Command builds git subprocesses. Default gitcmd.Command.
	Command CommandFunc
	// MaxListings bounds how many (repo, commit) tree listings stay
	// cached. Default 16.
	MaxListings int
	// MaxListingEntries bounds one listing; files past it are not
	// searched and the listing is marked truncated. Default 100,000.
	MaxListingEntries int
	// BlobCacheBytes bounds the bytes of blob content cached across all
	// repos. Default 128 MiB.
	BlobCacheBytes int64
	// MaxBlobBytes skips blobs larger than this; they are never read.
	// Default 1 MiB.
	MaxBlobBytes int64
	// ProcsPerRepo bounds the `cat-file --batch` processes one repo may
	// hold. Default 2.
	ProcsPerRepo int
	// MaxProcs bounds `cat-file --batch` processes across all repos.
	// Default 16.
	MaxProcs int
	// ProcIdleTimeout reaps a `cat-file --batch` process idle this long.
	// Default 60s.
	ProcIdleTimeout time.Duration
	// MaxConcurrentSearches bounds searches running at once; a search
	// waits (within its deadline) for a slot. Default half the CPUs,
	// between 2 and 8, so searches cannot take every core.
	MaxConcurrentSearches int
	// SearchTimeout is each search's deadline, the wait for a slot
	// included. Default 2s.
	SearchTimeout time.Duration
}

func (o Options) withDefaults() Options {
	if o.Command == nil {
		o.Command = gitcmd.Command
	}
	if o.MaxListings <= 0 {
		o.MaxListings = 16
	}
	if o.MaxListingEntries <= 0 {
		o.MaxListingEntries = 100_000
	}
	if o.BlobCacheBytes <= 0 {
		o.BlobCacheBytes = 128 << 20
	}
	if o.MaxBlobBytes <= 0 {
		o.MaxBlobBytes = 1 << 20
	}
	if o.ProcsPerRepo <= 0 {
		o.ProcsPerRepo = 2
	}
	if o.MaxProcs <= 0 {
		o.MaxProcs = 16
	}
	if o.ProcIdleTimeout <= 0 {
		o.ProcIdleTimeout = 60 * time.Second
	}
	if o.MaxConcurrentSearches <= 0 {
		o.MaxConcurrentSearches = min(8, max(2, runtime.GOMAXPROCS(0)/2))
	}
	if o.SearchTimeout <= 0 {
		o.SearchTimeout = 2 * time.Second
	}
	return o
}

// Engine searches bare repos. Its methods take the repo's git dir (the
// absolute bare path), which is also the repo's identity in every cache.
// Safe for concurrent use.
type Engine struct {
	opts     Options
	listings *listingCache
	blobs    *lru[blobKey, blob]
	procs    *procPool
	// refs caches References hits per (repo, commit, name).
	refs *lru[refsKey, *refHits]
	// symbols caches symbol indexes per (repo, commit).
	symbols *symbolCache
	// searches is the concurrent-search semaphore.
	searches chan struct{}
}

// New returns an Engine.
func New(opts Options) *Engine {
	opts = opts.withDefaults()
	e := &Engine{opts: opts}
	e.listings = newListingCache(opts.MaxListings)
	e.blobs = newLRU[blobKey, blob](opts.BlobCacheBytes)
	e.procs = newProcPool(opts)
	e.refs = newLRU[refsKey, *refHits](refsCacheBytes)
	e.symbols = newSymbolCache()
	e.searches = make(chan struct{}, opts.MaxConcurrentSearches)
	return e
}

// Close stops every `cat-file --batch` process. Later calls start new ones.
func (e *Engine) Close() {
	e.procs.closeIdle()
}

// ValidSHA reports whether s is a full lowercase 40-hex (SHA-1) or 64-hex
// (SHA-256) object id. It is the gate every revision and object id passes
// before it is handed to git.
func ValidSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ClearCaches forgets everything the engine read from any repo.
func (e *Engine) ClearCaches() {
	e.listings.lru.clear()
	e.blobs.clear()
	e.refs.clear()
	e.symbols.lru.clear()
}

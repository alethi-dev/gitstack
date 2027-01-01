// Package repocache keeps a server's disposable local copy of each active
// repo: a bare repo filled from the bucket (objstore) and the ref rows in
// Postgres (refstore), per docs/design/2026-10-17-cloud-storage.md, "The
// repo cache". Deleting a cache loses nothing.
//
// A read opens the repo's cache (Open), which syncs it first. A write
// takes the repo's write lease (BeginWrite), syncs, and keeps the cache
// current itself through the commit step (CommitStep), which turns the
// ref transactions git makes in the cache into refstore.Commit calls.
//
// storagecore.Install wires it into the write and read paths (pushes,
// lands, the other writes, repo create and import) at server boot: the
// core is the server's only storage.
package repocache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Options configures a Manager.
type Options struct {
	// Root is the folder that holds the caches, one bare repo per repo.
	// Nothing may gc or repack a cache: compaction replaces packs in the
	// bucket, and a cache only ever adds the packs its syncs download
	// (the state file records them).
	Root string
	// Refs and Objects are the truth.
	Refs    *refstore.Store
	Objects objstore.Store
	// Holder is this server's instance id: the lease holder it writes as.
	Holder string
	// HooksDir is the server's hooks folder, the only one a git command
	// under a write lease may run (gitcmd.Lease.HooksDir). It holds every
	// stub the write paths need: reference-transaction, which hands each
	// ref transaction to this manager's CommitStep, and pre-receive and
	// post-receive when receive-pack runs them. Every stub sends its git
	// dir, and the server resolves its operation with WriteForHook, which
	// refuses a stub running in any repo but the leased cache. BeginWrite refuses
	// without it; a Manager that only copies folders in (Copy) runs no
	// leased git command and needs none.
	HooksDir string
	// Logger takes the commit step's error reports; nil is slog.Default().
	Logger *slog.Logger
	// LeaseTTL is how long a write lease lives without a renewal; zero is
	// refstore.DefaultLeaseTTL. RenewEvery is the renewal period; zero is
	// a third of the TTL.
	LeaseTTL   time.Duration
	RenewEvery time.Duration
	// Budget is the disk use, in bytes, past which Evict deletes idle
	// caches. Zero never evicts.
	Budget int64
	// Replay finishes a push whose refs committed and whose post-receive
	// work never ran (replay.go). Nil replays nothing: the pending-push
	// rows stay.
	Replay ReplayFunc
	// ReplayAfter is how old a pending-push row must be before a write
	// other than its own replays it; zero is DefaultReplayAfter. A
	// positive age must be at least the lease's TTL (New refuses less):
	// a writer whose lease lapsed may still be running the push's
	// post-receive. A negative age replays a row of any age, and is for
	// tests only, which do not wait on Postgres's clock.
	ReplayAfter time.Duration
	// Forget empties what the process keeps in memory of the content it
	// read, for when a repo moves to another store. Nil is
	// gitcaches.Clear; a test that runs two servers in one process gives
	// the other one its own.
	Forget func()
}

// Manager owns one server's caches.
type Manager struct {
	opts Options

	mu     sync.Mutex
	caches map[string]*cache
	writes map[string]*Write // by lease token
	// stores is where the repos not under their own id are (stores.go).
	stores stores
	// queues are the writes waiting for a repo's lease on this server,
	// by repo id (queue.go).
	queues map[string]*writeQueue
	// leaseTries counts the times this server asked Postgres for a write
	// lease, for the tests of the queue in front of it.
	leaseTries atomic.Int64
	// pendingRepos replaces refstore's listing of the repos with pending
	// pushes (ReplayPending), for tests that share one database;
	// replayRepoTimeout replaces ReplayRepoTimeout.
	pendingRepos      func(ctx context.Context, olderThan time.Duration) ([]string, error)
	replayRepoTimeout time.Duration
	// afterState, when set, runs in every sync right after it read the
	// repo's state from the truth: the freshness tests hold a sync there.
	// afterArrive runs in every read's sync once it noted when the read
	// arrived, so they know a read has arrived.
	afterState  func(repoID string)
	afterArrive func(repoID string)

	// The caches' use of the disk (evict.go): evictMu runs eviction passes
	// one at a time; cacheBytes and cacheRepos are what the last pass
	// measured, kept up to date between passes by fills and evictions;
	// evictions and evictedBytes count what eviction removed. stuck is
	// set when a fill's pass ended still over its target (everything left
	// in use), so later fills skip the walk until EvictJob's next pass or
	// until the caches are back under the budget; passes counts the walks,
	// for the tests.
	evictMu      sync.Mutex
	cacheBytes   atomic.Int64
	cacheRepos   atomic.Int64
	evictions    atomic.Uint64
	evictedBytes atomic.Uint64
	stuck        atomic.Bool
	passes       atomic.Int64
	// filled wakes EvictJob after a full sync, so a freshly filled
	// cache gets its commit-graph now, not at the next pass (writeGraph).
	filled chan struct{}
	// coldFills counts the syncs that filled a cache from nothing;
	// requestColdFills the ones of those a request ran rather than a
	// background job (jobs.InJob), which the request waited on.
	coldFills        atomic.Uint64
	requestColdFills atomic.Uint64
}

// New returns a Manager over opts.Root, creating the folder. It checks the
// bucket's link to the database first (CheckLink) and fails when the
// bucket's marker names another database: a server pointed at a bucket
// another database owns does not start its storage core, so it neither
// deletes from that bucket nor uploads into it. A bucket with no marker
// yet starts the core unlinked: copies run, and every deleting job
// refuses (VerifyBinding) until an operator runs gsadmin storage bind.
// The server builds the storage core with New only, so this is the one
// gate.
//
// The contract: one Manager per cache root, built before any git runs on
// the caches in it. New clears what a dead process left there (its lock
// files and upload scratch, clearDeadLocks), which is only safe because
// no live process uses the folder.
func New(ctx context.Context, opts Options) (*Manager, error) {
	if opts.Refs == nil || opts.Objects == nil || opts.Holder == "" || opts.Root == "" {
		return nil, errors.New("repocache: Root, Refs, Objects and Holder are required")
	}
	linked, err := CheckLink(ctx, opts.Refs, opts.Objects)
	if err != nil {
		return nil, fmt.Errorf("repocache: the storage core cannot start: %w", err)
	}
	if opts.LeaseTTL <= 0 {
		opts.LeaseTTL = refstore.DefaultLeaseTTL
	}
	if opts.RenewEvery <= 0 {
		opts.RenewEvery = opts.LeaseTTL / 3
	}
	if opts.ReplayAfter > 0 && opts.ReplayAfter < opts.LeaseTTL {
		return nil, fmt.Errorf("repocache: ReplayAfter %s is shorter than the lease's TTL %s: a writer whose lease lapsed may still be finishing the push", opts.ReplayAfter, opts.LeaseTTL)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Forget == nil {
		opts.Forget = gitcaches.Clear
	}
	if !linked {
		opts.Logger.Warn("repocache: the bucket is not linked to this database; every delete is refused until gsadmin storage bind")
	}
	if err := os.MkdirAll(opts.Root, 0o755); err != nil {
		return nil, fmt.Errorf("repocache: %w", err)
	}
	// Cache folders are compared with the folder a hook names, so they
	// are kept free of symlinks (macOS's /var is one).
	root, err := filepath.EvalSymlinks(opts.Root)
	if err != nil {
		return nil, fmt.Errorf("repocache: %w", err)
	}
	opts.Root = root
	// Folders an eviction moved aside but did not finish deleting, and
	// storage jobs' scratch folders, from a process that died.
	for _, pattern := range []string{trashPrefix + "*", workPrefix + "*"} {
		if leftovers, err := filepath.Glob(filepath.Join(opts.Root, pattern)); err == nil {
			for _, d := range leftovers {
				os.RemoveAll(d)
			}
		}
	}
	clearDeadLocks(opts.Root, opts.Logger)
	return &Manager{opts: opts, caches: map[string]*cache{}, writes: map[string]*Write{}, queues: map[string]*writeQueue{},
		filled: make(chan struct{}, 1)}, nil
}

// clearDeadLocks removes what a process that died left in the caches
// under root (New's contract: no git runs on them yet). A git killed with
// its server in the middle of a ref transaction (waiting on the commit
// step's hook, say) leaves its refs/<ref>.lock, HEAD.lock or
// packed-refs.lock behind, and git refuses every later change of those
// refs while the file is there: every sync and write of the repo on this
// server would fail. The same goes for the reflog's, the commit-graph's
// and the multi-pack index's locks and a gc's gc.pid. A cache that had
// one is marked dirty, so its next sync rereads every ref, whatever the
// dead transaction did. The commit step's tmp_upload_ folders are
// removed too: they are scratch for an upload that never finished.
func clearDeadLocks(root string, logger *slog.Logger) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		repoID, ok := strings.CutSuffix(e.Name(), ".git")
		if !e.IsDir() || !ok || !repoIDRe.MatchString(repoID) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		locks := deadLocks(dir)
		uploads, _ := filepath.Glob(filepath.Join(dir, "objects", "pack", "tmp_upload_*"))
		for _, u := range uploads {
			os.RemoveAll(u)
		}
		if len(locks) == 0 {
			continue
		}
		for _, l := range locks {
			os.Remove(l)
		}
		c := &cache{dir: dir}
		switch st, err := c.readState(); {
		case err != nil:
			// The next sync reads the state again and fails the same way,
			// which it reports; nothing here can do better.
			logger.Error("repocache: read a cache's state after removing its locks", "cache", dir, "err", err)
		case st != nil && !st.Dirty:
			st.Dirty = true
			if err := c.writeState(*st); err != nil {
				logger.Error("repocache: mark a cache dirty", "cache", dir, "err", err)
			}
		}
		logger.Warn("repocache: removed the locks a dead process left", "cache", dir, "locks", len(locks))
	}
}

// deadLocks lists the lock files in the bare repo at dir: every *.lock at
// its top (HEAD, packed-refs, config, ...), under refs/ and logs/, the
// commit-graph's and the multi-pack index's, and gc.pid.
func deadLocks(dir string) []string {
	locks := refLocks(dir)
	for _, pattern := range []string{"*.lock", "gc.pid",
		filepath.Join("objects", "info", "commit-graph.lock"),
		filepath.Join("objects", "info", "commit-graphs", "*.lock"),
		filepath.Join("objects", "pack", "multi-pack-index.lock")} {
		found, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, l := range found {
			if !slices.Contains(locks, l) {
				locks = append(locks, l)
			}
		}
	}
	return locks
}

// cache is one repo's bare repo on this server.
type cache struct {
	repoID string
	dir    string

	// syncMu makes syncs of one repo on this server run one at a time.
	syncMu sync.Mutex
	// checked is when the last sync that read the truth began, guarded
	// by syncMu: a read that arrived before it is served by it
	// (syncRead).
	checked time.Time
	// stateMu guards the state file's read-modify-writes.
	stateMu sync.Mutex

	mu       sync.Mutex
	inUse    int
	writer   *Write
	lastUsed time.Time
	// graphed is the newest object file time the last commit-graph write
	// covered (writeGraph). git writes nothing when no new commit is
	// reachable, so the graph's own files cannot say so.
	graphed time.Time
	// inflight holds the versions the commit step committed to Postgres
	// whose committed callback has not come yet; stale is set when the
	// cache's refs may differ from the truth at its recorded version.
	// Either one keeps the cache dirty.
	inflight map[int64]bool
	stale    bool
	// tainted is set when the commit step refused objects that are in the
	// cache already: it is deleted once nothing uses it (dropTainted).
	tainted bool
	// packsChecked is set once a sync of this process has checked the
	// cache's recorded packs; MarkStale clears it.
	packsChecked bool
	// admitted is the repo's state as the last admission read it
	// (Locker.Exists), for the next read's sync to take in place of its
	// own read (syncRead).
	admitted *stateRead
	// stagedRead is the last read of it as a store set aside (OpenStaged).
	stagedRead time.Time
}

// stateRead is one read of a repo's state, with when the read began.
type stateRead struct {
	st refstore.State
	at time.Time
}

// noteAdmitted keeps an admission's read of the repo's state on its
// cache, when this server has one, for the next read's sync (syncRead).
// It never makes a cache: a request for a repo this server has no cache
// of fills none before it is admitted.
func (m *Manager) noteAdmitted(repoID string, st refstore.State, at time.Time) {
	m.mu.Lock()
	c := m.caches[repoID]
	m.mu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.admitted == nil || c.admitted.at.Before(at) {
		c.admitted = &stateRead{st: st, at: at}
	}
	c.mu.Unlock()
}

// takeAdmitted returns, and forgets, the admission's read noteAdmitted
// kept; nil when there is none.
func (c *cache) takeAdmitted() *stateRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.admitted
	c.admitted = nil
	return r
}

// diskState is what a cache records about itself, in <dir>/gitstack-cache.
// A cache without the file has never finished a sync: a cold cache.
type diskState struct {
	Version int64 `json:"version"`
	Dirty   bool  `json:"dirty"`
	// Packs are the checksums of the packs the syncs placed in the cache.
	// A sync finds a cache that lost one (disk damage, a partial delete)
	// and treats it as dirty, so a full sync downloads it again; a state
	// file written before the field has none to check.
	Packs []string `json:"packs,omitempty"`
}

const stateFile = "gitstack-cache"

var repoIDRe = regexp.MustCompile(`^[0-9A-Za-z_-]{1,64}$`)

// cacheFor returns repo's cache, counting one more user of it.
func (m *Manager) cacheFor(repoID string) (*cache, error) {
	return m.useCache(repoID, true)
}

// useCache is cacheFor; with stamp false the use leaves the cache's
// last-used time as it was, for upkeep that must not make a cache look
// recently used to eviction.
func (m *Manager) useCache(repoID string, stamp bool) (*cache, error) {
	if !repoIDRe.MatchString(repoID) {
		return nil, fmt.Errorf("repocache: bad repo id %q", repoID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.caches[repoID]
	if c == nil {
		c = &cache{repoID: repoID, dir: filepath.Join(m.opts.Root, repoID+".git"), inflight: map[int64]bool{}}
		m.caches[repoID] = c
	}
	c.mu.Lock()
	c.inUse++
	if stamp {
		c.lastUsed = time.Now()
	}
	c.mu.Unlock()
	return c, nil
}

// writing reports whether a write on this server holds repo's cache.
func (m *Manager) writing(repoID string) bool {
	m.mu.Lock()
	c := m.caches[repoID]
	m.mu.Unlock()
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writer != nil
}

func (c *cache) release() {
	c.mu.Lock()
	c.inUse--
	c.lastUsed = time.Now()
	c.mu.Unlock()
}

// Handle is one read's use of a cache. Close it when done; a cache in use
// is never evicted.
type Handle struct {
	c    *cache
	once sync.Once
}

// Dir is the cache's bare repo.
func (h *Handle) Dir() string { return h.c.dir }

// Close ends the use.
func (h *Handle) Close() { h.once.Do(h.c.release) }

// Open returns repo's cache for a read, synced to the truth first: one
// indexed read when it is already current. A repo with no row (purged)
// or a deleted one is refused, and its cache here deleted once nothing
// uses it. While one of this server's
// operations writes the repo under its lease the cache is not synced: the
// writer synced when it started and keeps it current. Reads that arrive
// while a sync runs share the next one (syncRead).
func (m *Manager) Open(ctx context.Context, repoID string) (*Handle, error) {
	c, err := m.cacheFor(repoID)
	if err != nil {
		return nil, err
	}
	if err := m.syncRead(ctx, c); err != nil {
		c.release()
		m.dropIfGone(repoID, err)
		return nil, err
	}
	return &Handle{c: c}, nil
}

// OpenStaged is Open for a store set aside for a repo to move to, which
// Open refuses. Nothing writes such a store, so a cache of it is whole once
// filled. It is kept between reads (DropRetired).
func (m *Manager) OpenStaged(ctx context.Context, store string) (*Handle, error) {
	c, err := m.cacheFor(store)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.stagedRead = time.Now()
	c.mu.Unlock()
	if err := m.syncStaged(ctx, c); err != nil {
		c.release()
		return nil, err
	}
	return &Handle{c: c}, nil
}

func (m *Manager) syncStaged(ctx context.Context, c *cache) error {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	sn, err := m.opts.Refs.StagedSnapshot(ctx, c.repoID)
	if err != nil {
		return err
	}
	defer sn.Close(ctx)
	local, err := c.readState()
	if err != nil {
		return err
	}
	if local != nil && !local.Dirty && local.Version == sn.State.Version && !c.isDirty() && len(c.lostPacks(local.Packs)) == 0 {
		return nil
	}
	created, err := c.ensureRepo(ctx)
	if err != nil {
		return err
	}
	if created {
		m.cacheRepos.Add(1)
	}
	if _, err := m.syncFrom(ctx, c, local, true, sn); err != nil {
		return err
	}
	c.mu.Lock()
	c.stale = false
	c.mu.Unlock()
	return nil
}

// stagedInUse reports whether a store set aside was read a short while ago.
func (m *Manager) stagedInUse(store string) bool {
	m.mu.Lock()
	c := m.caches[store]
	m.mu.Unlock()
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Since(c.stagedRead) < stagedIdle
}

// stagedIdle is how long a cache of a store set aside outlives its last
// read: a person going through its page reads it again and again.
const stagedIdle = 15 * time.Minute

// dropIfGone deletes the cache of a repo the truth has no row for (a
// purged repo), or marks deleted, once nothing uses it: neither serves
// again (a deleted repo restored fills a cache afresh).
func (m *Manager) dropIfGone(repoID string, err error) {
	if errors.Is(err, refstore.ErrRepoNotFound) || errors.Is(err, refstore.ErrRepoDeleted) {
		m.Drop(repoID)
	}
}

// SyncResult says what a sync did.
type SyncResult struct {
	// Version is the cache's version afterwards.
	Version int64
	// Current is true when the cache was already current (one read).
	Current bool
	// Full is true when the sync read every live pack and ref: a cold or
	// dirty cache, one older than the tombstone horizon, or an
	// incremental sync that could not apply.
	Full bool
	// Packs is the number of packs downloaded; Refs the number of ref
	// changes applied.
	Packs, Refs int
	// PendingPushes is set when the repo has a pending-push row, of any
	// age (refstore.State.PendingPushes).
	PendingPushes bool
}

// sync brings c up to the truth, following the design's numbered steps.
// With w nil it is a read's sync, skipped while one of this server's
// writes holds the cache. With w set it is the sync a write starts with,
// and on success w becomes the cache's writer before any other sync can
// run.
func (m *Manager) sync(ctx context.Context, c *cache, w *Write) (SyncResult, error) {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	return m.syncHeld(ctx, c, w, nil)
}

// syncHeld is sync with c.syncMu held. admitted, for a read's sync, is
// the repo's state as its request's admission read it, which the sync
// takes in place of its own read.
func (m *Manager) syncHeld(ctx context.Context, c *cache, w *Write, admitted *stateRead) (SyncResult, error) {
	c.mu.Lock()
	writer := c.writer
	c.mu.Unlock()
	if writer != nil && writer.Err() != nil {
		// A writer whose lease is lost no longer keeps the cache current
		// and can commit nothing more: stop treating it as the writer, so
		// reads sync again and a new write can start, even before it ends.
		c.mu.Lock()
		if c.writer == writer {
			c.writer = nil
		}
		c.mu.Unlock()
		writer = nil
	}
	if w == nil && writer != nil {
		// The write keeps the cache, so a read here may lag the write's
		// own in-flight commit (the freshness rule's exception): between
		// the commit step committing a transaction and git renaming the
		// ref, and, when git aborts a transaction the commit step had
		// committed, until the write ends (the cache is marked stale, and
		// its first sync after the write rereads every ref).
		return SyncResult{Current: true}, nil
	}
	if w != nil && writer != nil {
		return SyncResult{}, fmt.Errorf("repocache: %s already has a writer on this server", c.repoID)
	}

	start := time.Now()
	sctx, endSync := tracing.Start(ctx, "storage.sync")
	var known *refstore.State
	switch {
	case w != nil:
		// A write's first sync takes the state its lease's acquire
		// returned, which no other writer can change while it holds it.
		known = &w.state
	case admitted != nil:
		// A read's takes the state its admission read, and the cache
		// counts as checked when that read began.
		known, start = &admitted.st, admitted.at
	}
	if w != nil {
		// A dead lock on a ref the sync need not move would pass it and
		// fail the write instead.
		m.clearDeadRefLocks(c)
	}
	res, err := m.syncLocked(sctx, c, known)
	if err != nil && refLocked(err) && m.clearDeadRefLocks(c) {
		res, err = m.syncLocked(sctx, c, known)
	}
	trace.SpanFromContext(sctx).SetAttributes(attribute.Bool("current", res.Current), attribute.Bool("full", res.Full),
		attribute.Int("packs", res.Packs), attribute.Bool("write", w != nil))
	endSync()
	if err != nil {
		return SyncResult{}, err
	}
	c.checked = start
	if w != nil {
		c.mu.Lock()
		c.writer = w
		c.mu.Unlock()
	}
	if res.Full {
		select {
		case m.filled <- struct{}{}:
		default: // a pass is already due
		}
	}
	return res, nil
}

// syncLocked is sync with c.syncMu held and no writer active. known, when
// set, is the repo's state read already, and the sync does not read it
// again.
func (m *Manager) syncLocked(ctx context.Context, c *cache, known *refstore.State) (SyncResult, error) {
	local, err := c.readState()
	if err != nil {
		return SyncResult{}, err
	}
	// 1. One indexed read: a clean cache at the repo's version is current.
	// A cold or dirty cache syncs in full whatever the version, so it
	// opens its snapshot at once and takes the snapshot's read of the
	// state as this one: one read of the state, not two.
	var (
		st refstore.State
		sn *refstore.Snapshot
	)
	defer func() {
		if sn != nil {
			sn.Close(ctx)
		}
	}()
	switch {
	case known != nil:
		st = *known
	case local == nil || local.Dirty || c.isDirty():
		sn, err = m.opts.Refs.Snapshot(ctx, c.repoID)
		if m.afterState != nil {
			m.afterState(c.repoID)
		}
		if err != nil {
			return SyncResult{}, err
		}
		st = sn.State
	default:
		st, err = m.opts.Refs.State(ctx, c.repoID)
		if m.afterState != nil {
			m.afterState(c.repoID)
		}
		if err != nil {
			return SyncResult{}, err
		}
	}
	if st.Deleted {
		return SyncResult{}, fmt.Errorf("%w: %s", refstore.ErrRepoDeleted, c.repoID)
	}
	// Once per cache per process (the first sync after a start, and after
	// MarkStale): a cache loses packs only by damage from outside, which
	// a restart is when it shows, and checking every sync would cost a
	// stat per recorded pack on every read.
	// A cold or dirty cache's first sync is a full one, which checks every
	// pack anyway.
	if first := c.firstPackCheck(); first && local != nil && !local.Dirty {
		if lost := c.lostPacks(local.Packs); len(lost) > 0 {
			// The objects those packs held are gone; only a full sync,
			// which downloads every live pack the cache lacks, brings them
			// back.
			m.opts.Logger.Warn("repocache: a cache lost packs it had synced; syncing it in full", "repo", c.repoID, "lost", lost)
			local.Dirty = true
		}
	}
	if local != nil && !local.Dirty && local.Version == st.Version && !c.isDirty() {
		return SyncResult{Version: local.Version, Current: true, PendingPushes: st.PendingPushes}, nil
	}
	created, err := c.ensureRepo(ctx)
	if err != nil {
		return SyncResult{}, err
	}
	if created {
		m.cacheRepos.Add(1)
	}
	full := local == nil || local.Dirty || c.isDirty()
	res, err := m.syncFrom(ctx, c, local, full, sn)
	if err != nil && !full {
		// An incremental sync that cannot apply (a ref the cache holds
		// with no row, in a D/F conflict with a new one) falls back to a
		// full one, which also deletes refs that have no row.
		res, err = m.syncFrom(ctx, c, local, true, nil)
	}
	if err != nil {
		return SyncResult{}, err
	}
	if local == nil {
		m.coldFills.Add(1)
		if _, ok := jobs.InJob(ctx); !ok {
			m.requestColdFills.Add(1)
		}
	}
	c.mu.Lock()
	c.inflight = map[int64]bool{}
	c.stale = false
	c.mu.Unlock()
	res.PendingPushes = st.PendingPushes
	return res, nil
}

// syncFrom runs sync steps 2 to 6 against one snapshot: sn, when the
// caller opened it already, else a new one. It closes the snapshot.
func (m *Manager) syncFrom(ctx context.Context, c *cache, local *diskState, full bool, sn *refstore.Snapshot) (SyncResult, error) {
	// 2. Version, packs and refs from one moment.
	var err error
	if sn == nil {
		if sn, err = m.opts.Refs.Snapshot(ctx, c.repoID); err != nil {
			return SyncResult{}, err
		}
	}
	defer sn.Close(ctx)
	v := sn.State.Version
	var since int64
	if local != nil {
		since = local.Version
	}
	// A cache older than the horizon has missed deletes whose tombstones
	// are gone; one newer than the truth (a restored database) cannot be
	// patched forward. Both read everything.
	if !full && (since < sn.State.TombstoneHorizon || since > v) {
		full = true
	}
	var (
		packs []refstore.PackFile
		refs  []refstore.Ref
	)
	if full {
		packs, err = sn.LivePacks(ctx)
		if err == nil {
			refs, err = sn.LiveRefs(ctx)
		}
	} else {
		packs, err = sn.PacksSince(ctx, since)
		if err == nil {
			refs, err = sn.RefsSince(ctx, since)
		}
	}
	if err != nil {
		return SyncResult{}, err
	}
	branch := sn.State.DefaultBranch
	sn.Close(ctx)

	// 3. Packs to temporary names, checked, .pack before .idx. A fill that
	// would take the caches past their budget evicts idle ones first.
	packDir := filepath.Join(c.dir, "objects", "pack")
	removeTempPacks(packDir)
	if local == nil {
		if err := m.notReplaced(ctx, c.repoID); err != nil {
			return SyncResult{}, err
		}
	}
	need := missingBytes(packDir, packs)
	m.makeRoom(ctx, c.repoID, need)
	placed := map[string]bool{}
	if !full && local != nil {
		for _, sum := range local.Packs {
			placed[sum] = true
		}
	}
	if err := fetchPacks(ctx, m.opts.Objects, c.repoID, packs, packDir); err != nil {
		return SyncResult{}, err
	}
	for _, p := range packs {
		if sum, err := packChecksum(p.File); err == nil {
			placed[sum] = true
		}
	}
	m.cacheBytes.Add(need)

	// 4. Refs, hooks off, deletes then creates and updates. A cold cache
	// with no refs yet gets them as one packed-refs file; one that has some
	// (a fill that died partway) gets the difference, then packs it.
	// Nothing reads a cold cache before this sync ends, so either is safe.
	cold := local == nil
	if cold {
		// A git an earlier sync's context killed (a client gone mid-fill)
		// can leave its lock behind, and a cold cache would then fail every
		// fill until a restart cleared it. Nothing else runs git here, and
		// that git was waited for.
		for _, l := range deadLocks(c.dir) {
			os.Remove(l)
		}
	}
	have, err := localRefs(ctx, c.dir)
	if err != nil {
		return SyncResult{}, err
	}
	if cold && len(have) == 0 {
		n, err := writePackedRefs(c.dir, refs)
		if err != nil {
			return SyncResult{}, err
		}
		return m.finishSync(ctx, c, v, branch, placed, packs, n)
	}
	var deletes, updates []string
	if full {
		want := make(map[string]bool, len(refs))
		for _, r := range refs {
			want[r.Name] = true
		}
		for name := range have {
			if !want[name] && Stored(name) {
				deletes = append(deletes, name)
			}
		}
	}
	for _, r := range refs {
		switch {
		case r.Target == "":
			if _, ok := have[r.Name]; ok {
				deletes = append(deletes, r.Name)
			}
		case have[r.Name] != r.Target:
			updates = append(updates, r.Name+" "+r.Target)
		}
	}
	if err := applyRefs(ctx, c.dir, deletes, updates); err != nil {
		return SyncResult{}, err
	}
	if cold && len(deletes)+len(updates) > 0 {
		if err := packRefs(ctx, c.dir); err != nil {
			return SyncResult{}, err
		}
	}
	res, err := m.finishSync(ctx, c, v, branch, placed, packs, len(deletes)+len(updates))
	res.Full = full
	return res, err
}

// finishSync is sync steps 5 and 6, once the refs are in.
func (m *Manager) finishSync(ctx context.Context, c *cache, v int64, branch string, placed map[string]bool, packs []refstore.PackFile, refs int) (SyncResult, error) {
	// 5. HEAD names the default branch; it is never a row.
	if _, err := git(ctx, c.dir, nil, "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		return SyncResult{}, err
	}

	// 6. Record the version.
	c.stateMu.Lock()
	err := c.writeState(diskState{Version: v, Packs: slices.Sorted(maps.Keys(placed))})
	c.stateMu.Unlock()
	if err != nil {
		return SyncResult{}, err
	}
	return SyncResult{Version: v, Full: true, Packs: len(packs), Refs: refs}, nil
}

// firstPackCheck reports whether the cache's recorded packs are still to
// be checked in this process, and marks them checked.
func (c *cache) firstPackCheck() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	first := !c.packsChecked
	c.packsChecked = true
	return first
}

// lostPacks lists the recorded packs whose files are no longer in the
// cache.
func (c *cache) lostPacks(sums []string) []string {
	var lost []string
	for _, sum := range sums {
		if !packPlaced(filepath.Join(c.dir, "objects", "pack"), sum) {
			lost = append(lost, sum)
		}
	}
	return lost
}

// storedNamespace is where every ref the truth stores lives, and
// unstoredNamespaces the per-worktree namespaces inside it that it does
// not store (Stored).
const storedNamespace = "refs/"

var unstoredNamespaces = []string{"refs/worktree/", "refs/rewritten/", "refs/bisect/"}

// Stored reports whether the commit step stores a ref: every name under
// refs/ except the per-worktree refs/worktree/, refs/rewritten/ and
// refs/bisect/. HEAD, ORIG_HEAD and the other pseudo-refs are never rows.
func Stored(name string) bool {
	if !strings.HasPrefix(name, storedNamespace) {
		return false
	}
	for _, p := range unstoredNamespaces {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	return true
}

// StoredNamespaces is the rule Stored applies, as prefixes: a name is
// stored when it starts with stored and with none of unstored. The
// lease's reference-transaction stub (stubs.InstallLeaseStubs) applies
// the same rule in sh, built from these, so that a transaction naming no
// stored ref is accepted without a call to the commit step.
func StoredNamespaces() (stored string, unstored []string) {
	return storedNamespace, slices.Clone(unstoredNamespaces)
}

func (c *cache) isDirty() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stale || len(c.inflight) > 0
}

// ensureRepo makes the bare repo on first use, and reports whether it
// made it.
func (c *cache) ensureRepo(ctx context.Context) (bool, error) {
	if _, err := os.Stat(filepath.Join(c.dir, "objects")); err == nil {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(c.dir), 0o755); err != nil {
		return false, fmt.Errorf("repocache: %w", err)
	}
	if err := initBare(ctx, c.dir); err != nil {
		return false, err
	}
	return true, nil
}

func (c *cache) readState() (*diskState, error) {
	b, err := os.ReadFile(filepath.Join(c.dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("repocache: %w", err)
	}
	var st diskState
	if err := json.Unmarshal(b, &st); err != nil {
		// A torn write: treat the cache as dirty, which rereads everything.
		return &diskState{Dirty: true}, nil
	}
	return &st, nil
}

// writeState records st atomically.
func (c *cache) writeState(st diskState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := filepath.Join(c.dir, stateFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fmt.Errorf("repocache: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(c.dir, stateFile)); err != nil {
		return fmt.Errorf("repocache: %w", err)
	}
	return nil
}

// localRefs reads every ref under refs/ in the cache.
func localRefs(ctx context.Context, dir string) (map[string]string, error) {
	out, err := git(ctx, dir, nil, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		oid, name, ok := strings.Cut(l, " ")
		if ok {
			refs[name] = oid
		}
	}
	return refs, nil
}

// applyRefs applies a sync's ref changes to the cache, hooks off. They go
// in one update-ref transaction, so a read in the cache never sees the
// deletes done and the updates not yet. git refuses a transaction that
// deletes refs/heads/a and creates refs/heads/a/b (or the other way
// round), so when the deletes and updates clash as a directory and a
// file they go in two, deletes first, and a read in between briefly sees
// the deleted refs gone and their replacements not yet there.
func applyRefs(ctx context.Context, dir string, deletes, updates []string) error {
	if dfConflict(deletes, updates) {
		if err := updateRefs(ctx, dir, "delete", deletes); err != nil {
			return err
		}
		return updateRefs(ctx, dir, "update", updates)
	}
	if len(deletes)+len(updates) == 0 {
		return nil
	}
	var in bytes.Buffer
	for _, d := range deletes {
		in.WriteString("delete " + d + "\n")
	}
	for _, u := range updates {
		in.WriteString("update " + u + "\n")
	}
	_, err := git(ctx, dir, &in, "update-ref", "--stdin")
	return err
}

// dfConflict reports whether a deleted ref and an updated one ("<ref>
// <oid>") are a directory and a file of each other: one's name is a
// folder of the other's.
func dfConflict(deletes, updates []string) bool {
	if len(deletes) == 0 || len(updates) == 0 {
		return false
	}
	names := func(lines []string) map[string]bool {
		set := make(map[string]bool, len(lines))
		for _, l := range lines {
			name, _, _ := strings.Cut(l, " ")
			set[name] = true
		}
		return set
	}
	under := func(a, b map[string]bool) bool {
		for name := range a {
			for p := name; ; {
				i := strings.LastIndexByte(p, '/')
				if i <= 0 {
					break
				}
				p = p[:i]
				if b[p] {
					return true
				}
			}
		}
		return false
	}
	del, upd := names(deletes), names(updates)
	return under(del, upd) || under(upd, del)
}

// updateRefs runs one update-ref --stdin transaction of verb lines
// ("delete <ref>" or "update <ref> <oid>"), hooks off: sync copies the
// truth into the cache and is not a write.
func updateRefs(ctx context.Context, dir, verb string, lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	var in bytes.Buffer
	for _, l := range lines {
		in.WriteString(verb + " " + l + "\n")
	}
	_, err := git(ctx, dir, &in, "update-ref", "--stdin")
	return err
}

// git runs a git command in the bare repo dir and returns its trimmed
// stdout. Hooks are off even when ctx carries a lease: these are the
// cache's own reads and its sync, never an operation's write.
func git(ctx context.Context, dir string, stdin *bytes.Buffer, args ...string) (string, error) {
	return gitEnv(ctx, dir, nil, stdin, args...)
}

// killed reports a git that ended on a signal (exec.CommandContext kills
// it when its context is done).
func killed(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	ws, ok := exit.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled()
}

// gitEnv is git with env added to the command's environment.
func gitEnv(ctx context.Context, dir string, env []string, stdin *bytes.Buffer, args ...string) (string, error) {
	// A span a process, so a step's time splits by git command
	// (sandboxperf keeps storage.* spans).
	ctx, endSpan := tracing.Start(ctx, "storage.git."+args[0])
	defer endSpan()
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: dir, Env: env, Hooks: gitcmd.HooksOff}, args...)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		// A git the context stopped (never started, or killed) is ctx's
		// error, so callers can tell a stop from a failure; a git that
		// exited with a status on its own is not, ctx done or not.
		if cerr := ctx.Err(); cerr != nil && (errors.Is(err, cerr) || killed(err)) {
			return "", fmt.Errorf("repocache: git %s: %w (%v)", strings.Join(args, " "), cerr, err)
		}
		return "", fmt.Errorf("repocache: git %s: %v\n%s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

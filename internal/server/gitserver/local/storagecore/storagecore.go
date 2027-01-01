// Package storagecore installs the cloud storage core as the server's
// repo storage (docs/design/2026-10-17-cloud-storage.md, step 6, the
// flip): Postgres and the bucket become the truth, and every write runs
// in this server's cache of a repo under the repo's write lease.
//
// Install is the one way in, for the tests and for the server (the
// storage node), whose only storage the core is: it builds the core's repocache.Manager with pending-push replay
// (Options.Replay = socket.Replay), writes the hooks folder every leased
// git command runs (stubs.InstallLeaseStubs), serves the commit step on
// the hook socket (ServeCommitStep), makes the Manager's Locker
// repolock's backend, and starts the storage jobs, ReplayJob among them.
package storagecore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/hooks/stubs"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// HookPath is the commit step's route on the hook socket, which the
// hooks folder's reference-transaction stub posts to.
const HookPath = repocache.HookPath

// Options configures Install.
type Options struct {
	// Refs and Objects are the truth: the ref tables' Postgres and the
	// bucket.
	Refs    *refstore.Store
	Objects objstore.Store
	// Root holds the caches, one bare repo per repo, and HooksDir is the
	// hooks folder Install writes there for every leased git command.
	// Both belong on the server's own disk, never the volume.
	Root     string
	HooksDir string
	// Holder is this process's lease holder id (ProcessHolder): Install
	// frees the leases a dead process under it left, so it must be the
	// same for a restart of a crashed process and differ between a
	// deploy's old and new processes, which run side by side while the
	// old one drains.
	Holder string
	// HookSocket is the unix socket the hook server listens on, which
	// serves ServeCommitStep beside the push hooks. The hooks folder's
	// stubs reach it.
	HookSocket string
	// Config and Callbacks are the hook server's (socket.NewHandler's):
	// the replay of a push whose post-receive never ran does
	// post-receive's work as the hooks would have. Callbacks may be nil
	// when the app's are built after the core is installed (the server's
	// wiring): Core.SetCallbacks hands them over, and until then a replay
	// refuses to run and its row waits for a later write.
	Config    *config.Config
	Callbacks gitserver.Callbacks
	// LeaseTTL and ReplayAfter are repocache.Options'; zero is the
	// default.
	LeaseTTL    time.Duration
	ReplayAfter time.Duration
	// CacheBudget is the caches' budget on the disk, in bytes
	// (repocache.Options.Budget): the eviction job evicts idle caches down
	// to it, and a fill that would pass it evicts first. Zero never
	// evicts; the server always sets one (GITSTACK_STORAGE_CACHE_BUDGET).
	CacheBudget int64
	// Jobs, when set, returns the other storage jobs to start beside the
	// replay (the checks and maintenance, StorageJobs), built
	// over the core's Manager.
	Jobs func(m *repocache.Manager) []jobs.Job
	// Logger takes the core's reports; nil is slog.Default().
	Logger *slog.Logger
	// StallAfterUpload and StallAfterCommit, when set, hold every commit
	// step this long, under the repo's lease, between its upload and its
	// Postgres transaction, or between that transaction and its answer to
	// git: the local crash drill (GITSTACK_STORAGE_STALL_AFTER_UPLOAD and
	// _AFTER_COMMIT, dev auth only), the windows `mage storage e2e --core`
	// kills the server in and holds a lease for.
	StallAfterUpload, StallAfterCommit time.Duration
	// LinkNew links a new install's store to the database before the
	// core starts (repocache.BindNew): set for a folder store, a
	// self-host's, whose first start then needs no gsadmin storage bind.
	LinkNew bool
	// SpoolDir is where a push keeps its upload before it takes the
	// repo's lease (local.UsePushSpool), on the server's own disk beside
	// the caches; "" leaves it in the system's temporary folder.
	SpoolDir string
}

// Core is the installed storage core.
type Core struct {
	Manager *repocache.Manager
	Locker  *repocache.Locker

	cfg     *config.Config
	objects objstore.Store
	replay  atomic.Pointer[repocache.ReplayFunc]
	step    *repocache.CommitStep
	restore func()
}

// errNoCallbacks is a replay's refusal while the app's callbacks are not
// handed over yet: the pending row waits for a later write.
var errNoCallbacks = errors.New("storagecore: the app's callbacks are not wired yet")

// SetCallbacks hands the core the app's callbacks, for the replay of the
// pushes whose post-receive never ran, when they were not ready at
// Install.
func (c *Core) SetCallbacks(cb gitserver.Callbacks) {
	f := socket.Replay(c.cfg, cb)
	c.replay.Store(&f)
}

// replayPending is the Manager's Options.Replay: the replay SetCallbacks
// built, or a refusal before it.
func (c *Core) replayPending(ctx context.Context, dir, token string, p repocache.PendingPush) (func(context.Context), error) {
	f := c.replay.Load()
	if f == nil {
		return nil, errNoCallbacks
	}
	return (*f)(ctx, dir, token, p)
}

// active is the installed core's commit step, which ServeCommitStep
// serves; nil while none is installed.
var active atomic.Pointer[repocache.CommitStep]

// Install installs the storage core over opts and starts its jobs on r,
// which run until ctx is done. Writes from then on take the repo's lease
// and run in its cache (repolock.Acquire is the Locker's), so the server
// must serve ServeCommitStep on opts.HookSocket before any write. Only
// one core is installed at a time: Install swaps a process-wide backend,
// and Uninstall restores the backend that was in use before (repolock's
// none backend in production, which refuses every write).
func Install(ctx context.Context, r jobs.Runner, opts Options) (*Core, error) {
	if opts.HooksDir == "" || opts.HookSocket == "" {
		return nil, errors.New("storagecore: HooksDir and HookSocket are required")
	}
	if active.Load() != nil {
		return nil, errors.New("storagecore: a storage core is installed already")
	}
	if err := os.MkdirAll(opts.HooksDir, 0o755); err != nil {
		return nil, fmt.Errorf("storagecore: hooks folder: %w", err)
	}
	if err := stubs.InstallLeaseStubs(opts.HooksDir, opts.HookSocket); err != nil {
		return nil, fmt.Errorf("storagecore: hooks folder: %w", err)
	}
	if opts.SpoolDir != "" {
		if err := os.MkdirAll(opts.SpoolDir, 0o700); err != nil {
			return nil, fmt.Errorf("storagecore: push spool folder: %w", err)
		}
	}
	c := &Core{cfg: opts.Config, objects: opts.Objects}
	if c.cfg == nil {
		c.cfg = &config.Config{}
	}
	if opts.Callbacks != nil {
		c.SetCallbacks(opts.Callbacks)
	}
	if opts.LinkNew {
		linked, err := repocache.BindNew(ctx, opts.Refs, opts.Objects)
		if err != nil {
			return nil, fmt.Errorf("storagecore: link the new object store to the database: %w", err)
		}
		if linked {
			logger := opts.Logger
			if logger == nil {
				logger = slog.Default()
			}
			logger.Info("storage core: linked the new object folder to this database")
		}
	}
	m, err := repocache.New(ctx, repocache.Options{
		Root: opts.Root, Refs: opts.Refs, Objects: opts.Objects, Holder: opts.Holder,
		HooksDir: opts.HooksDir, LeaseTTL: opts.LeaseTTL, ReplayAfter: opts.ReplayAfter,
		Budget: opts.CacheBudget, Replay: c.replayPending, Logger: opts.Logger,
	})
	if err != nil && opts.LinkNew && (errors.Is(err, repocache.ErrBindingMismatch) || errors.Is(err, repocache.ErrBucketInUse)) {
		// A folder store's server is down, so gsadmin cannot reach it:
		// name the command that runs beside it.
		return nil, fmt.Errorf("%w; with the server stopped, run gitstack-server storage bind in its container: it names the id to adopt", err)
	}
	if err != nil {
		return nil, err
	}
	// After New, which refuses a bucket linked to another database, and
	// before anything here takes a lease: the leases a dead process of
	// this server left go now rather than at their TTL.
	if _, err := opts.Refs.ReleaseHolderLeases(ctx, opts.Holder); err != nil {
		return nil, fmt.Errorf("storagecore: free this server's old leases: %w", err)
	}
	c.Manager, c.Locker, c.step = m, repocache.NewLocker(m), repocache.NewCommitStep(m, crashDrill(ctx, opts), repocache.WithRemovedCheck(checkRemoved))
	if !active.CompareAndSwap(nil, c.step) {
		return nil, errors.New("storagecore: a storage core is installed already")
	}
	unuse := repolock.Use(c.Locker)
	unspool := func() {}
	if opts.SpoolDir != "" {
		unspool = local.UsePushSpool(opts.SpoolDir)
	}
	c.restore = func() {
		unspool()
		unuse()
		active.CompareAndSwap(c.step, nil)
	}
	for _, j := range c.jobs(opts) {
		r.Start(ctx, jobs.Traced(j))
	}
	return c, nil
}

// checkRemoved refuses new objects that a rewrite of the repo's history
// removed.
func checkRemoved(ctx context.Context, repoID string, objects []string) error {
	return store.CheckRemoved(ctx, store.Repo{ID: repoID}, objects)
}

// crashDrill is the commit step's crash drill: each step logs and waits
// opts.StallAfterUpload once its pack is in the bucket, before its
// Postgres transaction, and opts.StallAfterCommit once that transaction
// committed, before it answers git. A wait ends early when ctx, the
// core's, is done.
func crashDrill(ctx context.Context, opts Options) repocache.CommitStepOption {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return repocache.WithCrashPoints(func(p repocache.CrashPoint) error {
		var d time.Duration
		var between string
		switch p {
		case repocache.CrashAfterUpload:
			d, between = opts.StallAfterUpload, "its upload and its Postgres transaction"
		case repocache.CrashAfterCommit:
			d, between = opts.StallAfterCommit, "its Postgres transaction and its answer to git"
		default:
			return nil
		}
		if d <= 0 {
			return nil
		}
		logger.Warn("storage core: holding a commit step between "+between+" (crash drill)", "for", d.String())
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
		return nil
	})
}

// jobs is the core's own jobs, and the other storage jobs opts names.
// Install starts each one traced (jobs.Traced), so the bucket calls no
// request waits on show in the traces under the job that made them.
// The core's own are the replay of pushes whose post-receive never ran,
// and two over this server's caches: eviction down to the budget, and the
// sweep of the scratch a killed git left in an idle cache, which replaces
// the volume's scratch sweep.
func (c *Core) jobs(opts Options) []jobs.Job {
	out := []jobs.Job{c.Manager.ReplayJob(), c.Manager.EvictJob(), c.Manager.ScratchJob()}
	if opts.Jobs != nil {
		out = append(out, opts.Jobs(c.Manager)...)
	}
	return out
}

// CacheHealth is the caches' reading for server_health: their bytes on
// this server's disk, the budget, how many there are, what eviction
// removed and how many caches were filled from nothing since the core
// started.
func (c *Core) CacheHealth() health.StorageCache {
	st := c.Manager.CacheStats()
	return health.StorageCache{Bytes: st.Bytes, Repos: st.Repos, Budget: st.Budget,
		EvictionsTotal: st.Evictions, EvictedBytesTotal: st.EvictedBytes,
		ColdFillsTotal: st.ColdFills, RequestColdFillsTotal: st.RequestColdFills}
}

// BucketHealth is this server's traffic to the bucket for server_health:
// requests by billing class and bytes each way since the core started
// (objstore.Traffic). False for a bucket that keeps no count (a folder).
func (c *Core) BucketHealth() (health.StorageBucket, bool) {
	t, ok := objstore.TrafficOf(c.objects)
	if !ok {
		return health.StorageBucket{}, false
	}
	return health.StorageBucket{ClassATotal: t.ClassA, ClassBTotal: t.ClassB,
		BytesInTotal: t.BytesIn, BytesOutTotal: t.BytesOut}, true
}

// Uninstall restores the repolock backend that was in use before Install
// and stops serving the commit step. The jobs run until Install's ctx is done.
func (c *Core) Uninstall() { c.restore() }

// ServeCommitStep is the hook socket's route for the commit step
// (HookPath): the installed core's repocache.CommitStep. With no core
// installed it answers 503, which the hook takes as a refusal; nothing
// sends it one then, since no git command holds a lease.
func ServeCommitStep(w http.ResponseWriter, r *http.Request) {
	step := active.Load()
	if step == nil {
		http.Error(w, "the storage core is not installed", http.StatusServiceUnavailable)
		return
	}
	step.ServeHTTP(w, r)
}

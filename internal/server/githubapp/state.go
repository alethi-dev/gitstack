package githubapp

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// Bounds on the pending-state map. Entries are one-shot 10-minute OAuth
// bounces, so both caps sit far above legitimate concurrency; they exist so
// an authenticated account hammering the install/user-authorization start
// routes cannot grow the map for the life of the process.
const (
	// MaxPendingPerUser bounds in-flight installs/authorizations per user.
	MaxPendingPerUser = 10
	// MaxPending bounds the map globally across all users.
	MaxPending = 1000
)

type PendingInstall struct {
	UserULID     string
	Next         string
	NotifyOpener bool
	// ForInstall marks a user authorization that finishes an app install:
	// the install callback could not confirm the installation without the
	// user's own GitHub token, so it sent them through authorization first.
	// The completion page then reports an install, which is what the
	// waiting import tab listens for.
	ForInstall bool
	ExpiresAt  time.Time
}

// PendingStore holds PendingInstall entries keyed by random state token, in
// a ttlstore: in memory, or shared by every server (NewSharedPendingStore). It is
// single-use: Take returns and deletes in one step. A janitor job sweeps
// expired entries periodically (see Sweep), and Put enforces the per-user
// and global caps above.
type PendingStore struct {
	items ttlstore.Store[PendingInstall]
}

// NewPendingStore returns an empty in-memory PendingStore using the
// supplied clock.
func NewPendingStore(now func() time.Time) *PendingStore {
	return &PendingStore{items: ttlstore.NewMemory(now, pendingOptions)}
}

// SharedStoreName names the shared store of install bounces.
const SharedStoreName = "github_app_states"

// NewSharedPendingStore returns a PendingStore shared by every server on
// pg, so GitHub's redirect back finds an install another server started.
func NewSharedPendingStore(pg *ttlstore.Postgres, now func() time.Time) *PendingStore {
	return &PendingStore{items: ttlstore.NewShared(pg, SharedStoreName, now, pendingOptions)}
}

// pendingOptions are the store's caps, the same in memory and shared.
var pendingOptions = ttlstore.Options[PendingInstall]{
	MaxKeys:     MaxPending,
	EvictOldest: true,
	Group:       func(p PendingInstall) string { return p.UserULID },
	MaxPerGroup: MaxPendingPerUser,
}

// Put stores p under state, overwriting any entry under the same key. When
// the user is at MaxPendingPerUser or the map is at MaxPending, the oldest
// entry (by insertion order) in that scope is evicted first: deterministic,
// and it keeps the newest start valid for a user who retries the flow.
func (s *PendingStore) Put(ctx context.Context, state string, p PendingInstall) error {
	// The store evicts rather than refusing, so only a shared store's
	// database can fail it.
	return s.items.Put(ctx, state, p, p.ExpiresAt)
}

// Take returns and removes the entry under state in a single atomic step.
// Returns ok=false if the entry is missing, already taken, or expired
// against the store's clock, and an error when the store cannot say.
func (s *PendingStore) Take(ctx context.Context, state string) (PendingInstall, bool, error) {
	return s.items.Take(ctx, state)
}

// Sweep removes every expired entry, reclaiming state left behind by
// abandoned flows. Run periodically from a janitor job; safe to call from
// multiple goroutines.
func (s *PendingStore) Sweep(ctx context.Context) error {
	return s.items.Sweep(ctx)
}

// StartSweep starts a job on r that calls Sweep every interval until ctx
// is done. It is per-server, like the in-memory store it sweeps; a shared
// store is swept by its backend's cluster job, so it starts none. The
// githubapp graft node starts it; tests use Sweep directly.
func (s *PendingStore) StartSweep(ctx context.Context, r jobs.Runner, interval time.Duration) {
	// A shared store is swept by its backend's cluster job.
	if ttlstore.SweptByCluster(s.items) {
		return
	}
	r.Start(ctx, jobs.Job{
		Name:     "github-app-state-sweep",
		Scope:    jobs.PerServer,
		Interval: interval,
		Run: func(ctx context.Context) {
			if err := s.Sweep(ctx); err != nil {
				log.WarnContext(ctx, "github app state sweep", "err", err)
			}
		},
	})
}

// Len reports the number of pending entries. Exposed as the
// github_app_pending_states admin metric.
func (s *PendingStore) Len(ctx context.Context) (int, error) {
	return s.items.Len(ctx)
}

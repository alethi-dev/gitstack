package server

import (
	"context"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
)

// adminRepoListingTTL is how long the /admin/repos table serves one listing
// before re-measuring. Building it walks every repo's directory and scans
// its review refs (adminstate.ListRepoListings), seconds of work at a few
// hundred repos, so the table, its segment counts, and its disk sort all
// read one cached snapshot. A minute keeps a mirror failure or a new
// needs-rebase flag visible quickly without re-walking on every click.
const adminRepoListingTTL = time.Minute

// adminRepoListingCache memoizes the repo listing with stale-while-
// revalidate: the first read loads synchronously (concurrent cold readers
// wait for that one load), and once a snapshot is older than the TTL the
// next read serves it as-is and starts a single background reload. Only a
// cold cache ever makes an admin wait on the walk. A failed load is logged
// and never cached; the previous snapshot keeps serving.
type adminRepoListingCache struct {
	ttl  time.Duration
	load func(ctx context.Context) ([]adminstate.RepoListing, error)
	now  func() time.Time
	// spawn runs a background reload; tests make it synchronous.
	spawn func(func())

	loadMu sync.Mutex // serializes loads

	mu         sync.Mutex
	rows       []adminstate.RepoListing
	at         time.Time
	have       bool
	refreshing bool
}

func newAdminRepoListingCache(ttl time.Duration, load func(ctx context.Context) ([]adminstate.RepoListing, error)) *adminRepoListingCache {
	return &adminRepoListingCache{ttl: ttl, load: load, now: time.Now, spawn: func(f func()) { go f() }}
}

// Get returns the cached listing and when it was measured. The rows are
// shared: callers must not modify them.
func (c *adminRepoListingCache) Get(ctx context.Context) ([]adminstate.RepoListing, time.Time, error) {
	// Detach from the triggering request: a navigation cancelled mid-walk
	// must not fail the load every other admin is waiting on.
	ctx = context.WithoutCancel(ctx)
	c.mu.Lock()
	if c.have {
		rows, at := c.rows, c.at
		if c.now().Sub(at) >= c.ttl && !c.refreshing {
			c.refreshing = true
			c.spawn(func() { c.reload(ctx) })
		}
		c.mu.Unlock()
		return rows, at, nil
	}
	c.mu.Unlock()

	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	c.mu.Lock()
	if c.have {
		// Another reader finished the cold load while this one waited.
		rows, at := c.rows, c.at
		c.mu.Unlock()
		return rows, at, nil
	}
	c.mu.Unlock()
	rows, err := c.load(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	at := c.now()
	c.mu.Lock()
	c.rows, c.at, c.have = rows, at, true
	c.mu.Unlock()
	return rows, at, nil
}

// Peek returns the cached listing and when it was measured without ever
// loading it: ok is false while the cache is cold. Pages that only
// decorate with the listing (the rail, the user page) read it this way,
// so they never wait on the walk. The rows are shared, as with Get.
func (c *adminRepoListingCache) Peek() (rows []adminstate.RepoListing, at time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rows, c.at, c.have
}

// reload re-measures in the background and swaps the snapshot in.
func (c *adminRepoListingCache) reload(ctx context.Context) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	rows, err := c.load(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshing = false
	if err != nil {
		log.ErrorContext(ctx, "admin repos: refresh listing", "err", err)
		return
	}
	c.rows, c.at = rows, c.now()
}

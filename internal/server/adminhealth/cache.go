package adminhealth

import (
	"context"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

// RefreshInterval is how old a snapshot may be before a read refreshes it.
// The admin top-bar dot renders on every page an admin opens and the
// status read walks the database and the disk, so pages read the last
// snapshot, and one older than this starts a refresh in the background:
// while an admin browses, the dot is about half a minute behind at most,
// and while no admin does, nothing loads.
const RefreshInterval = 30 * time.Second

// Snapshot is one cached read: the facts and their roll-up.
type Snapshot struct {
	Facts  Facts
	Report Report
}

// Cache holds the last Rollup over a facts loader. The server loads the
// first one as it starts (Prime); a page reads it (Get) and never loads,
// waits for a load, or takes a lock
// (docs/design/2026-10-24-storage-performance.md, the retake's fix 2): a
// stale snapshot is refreshed in the background. Safe for concurrent use.
type Cache struct {
	load func(ctx context.Context) Facts
	now  func() time.Time
	snap atomic.Pointer[Snapshot]
	// refreshing is set while a read's background refresh runs, so reads
	// start one at a time. refreshed, when set, is told each one ended
	// (tests).
	refreshing atomic.Bool
	refreshed  func()
}

// NewCache returns a Cache that reloads through load.
func NewCache(load func(ctx context.Context) Facts) *Cache {
	return &Cache{load: load, now: time.Now}
}

// Get returns the last snapshot; before the first load it is the roll-up
// of no facts, the Server check alone. A missing snapshot, or one
// RefreshInterval old or older, starts a refresh in the background,
// unless one is running, and the read returns what there is: the next
// read sees the new one. The refresh is detached from the read's
// context, so it counts in no request's queries.
func (c *Cache) Get(context.Context) Snapshot {
	s := c.snap.Load()
	if s == nil || c.now().Sub(s.Report.At) >= RefreshInterval {
		c.refreshInBackground()
	}
	if s != nil {
		return *s
	}
	return Snapshot{Report: Rollup(Facts{}, c.now())}
}

// refreshInBackground starts a refresh unless one a read started is
// running.
func (c *Cache) refreshInBackground() {
	if c.refreshing.CompareAndSwap(false, true) {
		go func() {
			defer func() {
				// A provider that panics is logged, not fatal: no request
				// or job runner is above this goroutine to recover it.
				if r := recover(); r != nil {
					log.Error("admin health: the snapshot refresh panicked", "panic", r, "stack", string(debug.Stack()))
				}
				c.refreshing.Store(false)
				if c.refreshed != nil {
					c.refreshed()
				}
			}()
			c.refresh(context.Background())
		}()
	}
}

// Prime loads the first snapshot, bounded by ctx: the server calls it as it
// starts, so the first admin page has one.
func (c *Cache) Prime(ctx context.Context) { c.refresh(ctx) }

// Refresh loads a snapshot now and returns it: the overview's Refresh
// control, which wants the current state. Two loads may run at once (a
// click during a read's background refresh); the later-started one is
// kept.
func (c *Cache) Refresh(ctx context.Context) Snapshot {
	// Detach from a triggering request: a navigation cancelled mid-read
	// must not leave a degraded snapshot for every admin.
	return c.refresh(context.WithoutCancel(ctx))
}

func (c *Cache) refresh(ctx context.Context) Snapshot {
	at := c.now()
	facts := c.load(ctx)
	s := &Snapshot{Facts: facts, Report: Rollup(facts, at)}
	for {
		old := c.snap.Load()
		if old != nil && old.Report.At.After(at) {
			return *s
		}
		if c.snap.CompareAndSwap(old, s) {
			return *s
		}
	}
}

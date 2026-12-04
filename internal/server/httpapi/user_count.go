package httpapi

import (
	"context"
	"sync"
	"time"
)

// userCountTTL bounds how long a cached total-user count is served
// before it is refetched. The count backs the signup user cap (#249) and
// the admin overview's signups-open flag, both of which tolerate a briefly
// stale value: the cap can overshoot by at most the signups admitted in
// one TTL window (itself bounded by the signup throttle, #201), and a
// successful signup invalidates the cache anyway, so in practice the
// stale window only matters when users are deleted.
const userCountTTL = 30 * time.Second

// userCountFetchTimeout caps how long one fetch can hold the cache mutex
// (and therefore every concurrent gate check).
const userCountFetchTimeout = 500 * time.Millisecond

// userCountCache serves a TTL-cached total user count so the signup gate
// costs at most one COUNT query per TTL window instead of one per request. A nil *userCountCache is a
// valid "not wired" state (tests, minimal embedders): Count reports
// unknown and Invalidate is a no-op.
type userCountCache struct {
	fetch func(ctx context.Context) (int64, error)
	ttl   time.Duration
	now   func() time.Time

	mu        sync.Mutex
	count     int64
	fetchedAt time.Time
	valid     bool
}

// newUserCountCache wraps fetch (db.Queries.CountUsers in production) in
// a TTL cache. now is injectable for tests.
func newUserCountCache(fetch func(ctx context.Context) (int64, error), ttl time.Duration, now func() time.Time) *userCountCache {
	return &userCountCache{fetch: fetch, ttl: ttl, now: now}
}

// Count returns the cached total user count, refetching when the TTL has
// expired. A refresh failure serves the previous value (and restamps the
// TTL so a persistently failing store is probed once per window, not
// once per request); only a failure with no prior success returns an
// error. The mutex is held across the fetch, so concurrent callers on an
// expired entry share one query instead of racing.
func (c *userCountCache) Count(ctx context.Context) (int64, error) {
	if c == nil {
		return 0, errUserCountUnavailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.valid && c.now().Sub(c.fetchedAt) < c.ttl {
		return c.count, nil
	}
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), userCountFetchTimeout)
	defer cancel()
	n, err := c.fetch(fctx)
	if err != nil {
		if c.valid {
			c.fetchedAt = c.now()
			return c.count, nil
		}
		return 0, err
	}
	c.count = n
	c.fetchedAt = c.now()
	c.valid = true
	return n, nil
}

// Invalidate drops the cached value so the next Count refetches. Called
// after a successful signup so a server sitting at cap-1 closes the gate
// on the next check rather than a TTL later.
func (c *userCountCache) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.valid = false
}

// errUserCountUnavailable reports a nil (unwired) cache or a first fetch
// that failed. Callers of the cap check fail open on it: the cap is a
// capacity knob, not a security boundary, and the OAuth callback's own
// user-store read still fails the request when the DB is truly down.
var errUserCountUnavailable = errUserCount("user count unavailable")

type errUserCount string

func (e errUserCount) Error() string { return string(e) }

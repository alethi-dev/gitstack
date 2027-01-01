package aggregate

import (
	"sync"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
)

const reviewAggregateCacheMaxEntries = 128

// reviewAggregateCacheEntry is a built aggregate, the snapshot ETag it was
// built at (sent back as IfNoneMatch to learn whether it is still current)
// and the aggregate's own ETag.
type reviewAggregateCacheEntry struct {
	key     string
	agg     *Aggregate
	gitETag string
	etag    string
	// checksKey is Deps.ChecksVersion of checkReviews when the aggregate's
	// scripts read r.checks, which no git state covers; "" when they read
	// none.
	checksKey    string
	checkReviews []string
}

type reviewAggregateCacheStore struct {
	mu      sync.Mutex
	entries map[string]reviewAggregateCacheEntry
	order   []string
}

var reviewAggregateCache = &reviewAggregateCacheStore{
	entries: map[string]reviewAggregateCacheEntry{},
}

func init() { gitcaches.Register(clearReviewAggregateCache) }

// reviewAggregateCacheKey names one request shape. The snapshot ETag is
// not part of it: an entry is checked against the current ETag on every
// read and replaced when that moved.
func reviewAggregateCacheKey(repo, reviewID, viewPatchsetQ, filter, callerULID string) string {
	return repo + "\x00" + reviewID + "\x00" + viewPatchsetQ + "\x00" + filter + "\x00" + callerULID
}

func getCachedReviewAggregate(key string) (reviewAggregateCacheEntry, bool) {
	reviewAggregateCache.mu.Lock()
	defer reviewAggregateCache.mu.Unlock()
	entry, ok := reviewAggregateCache.entries[key]
	return entry, ok
}

func putCachedReviewAggregate(key string, agg *Aggregate, gitETag, etag, checksKey string, checkReviews []string) {
	reviewAggregateCache.mu.Lock()
	defer reviewAggregateCache.mu.Unlock()
	if _, ok := reviewAggregateCache.entries[key]; !ok {
		reviewAggregateCache.order = append(reviewAggregateCache.order, key)
	}
	reviewAggregateCache.entries[key] = reviewAggregateCacheEntry{
		key:     key,
		agg:     agg,
		gitETag: gitETag,
		etag:    etag,

		checksKey:    checksKey,
		checkReviews: checkReviews,
	}
	for len(reviewAggregateCache.entries) > reviewAggregateCacheMaxEntries && len(reviewAggregateCache.order) > 0 {
		victim := reviewAggregateCache.order[0]
		reviewAggregateCache.order = reviewAggregateCache.order[1:]
		delete(reviewAggregateCache.entries, victim)
	}
}

func clearReviewAggregateCache() {
	reviewAggregateCache.mu.Lock()
	defer reviewAggregateCache.mu.Unlock()
	reviewAggregateCache.entries = map[string]reviewAggregateCacheEntry{}
	reviewAggregateCache.order = nil
}

func reviewAggregateCacheSizeForTests() int {
	reviewAggregateCache.mu.Lock()
	defer reviewAggregateCache.mu.Unlock()
	return len(reviewAggregateCache.entries)
}

package health

import "math"

// StorageCache is one reading of the storage core's repo caches on this
// server's disk (docs/operations/storage.md, "Alerts"). A Snapshot holds it only under the core. Every
// figure is this server's own: each server keeps its own caches.
type StorageCache struct {
	// Bytes is what the caches take, as the last eviction pass (every
	// five minutes) measured it and fills and evictions since moved it;
	// Repos is how many caches there are, counted the same way.
	Bytes int64
	Repos int64
	// Budget is the bytes past which idle caches are evicted
	// (GITSTACK_STORAGE_CACHE_BUDGET).
	Budget int64
	// EvictionsTotal and EvictedBytesTotal count the caches evicted, and
	// their bytes, since the core started: by the eviction job and by
	// fills that made room. Cumulative.
	EvictionsTotal    uint64
	EvictedBytesTotal uint64
	// ColdFillsTotal counts the caches filled from nothing since the core
	// started; RequestColdFillsTotal the ones of those a request waited
	// on, not filled by a background job such as the warm-up after a
	// deploy. Cumulative.
	ColdFillsTotal        uint64
	RequestColdFillsTotal uint64
}

// usedPct is the share of the budget the caches take, rounded to one
// decimal; -1 with no budget.
func (c StorageCache) usedPct() float64 {
	if c.Budget <= 0 {
		return -1
	}
	return math.Round(float64(c.Bytes)/float64(c.Budget)*1000) / 10
}

// cacheProperties renders the reading and its deltas as storage_cache_*
// properties.
func (c StorageCache) cacheProperties(d Delta) map[string]any {
	return map[string]any{
		"storage_cache_bytes":                    c.Bytes,
		"storage_cache_budget_bytes":             c.Budget,
		"storage_cache_used_pct":                 c.usedPct(),
		"storage_cache_repos":                    c.Repos,
		"storage_cache_evictions_total":          c.EvictionsTotal,
		"storage_cache_evictions_delta":          d.StorageCacheEvictions,
		"storage_cache_evicted_bytes_total":      c.EvictedBytesTotal,
		"storage_cache_evicted_bytes_delta":      d.StorageCacheEvictedBytes,
		"storage_cache_cold_fills_total":         c.ColdFillsTotal,
		"storage_cache_cold_fills_delta":         d.StorageCacheColdFills,
		"storage_cache_request_cold_fills_total": c.RequestColdFillsTotal,
		"storage_cache_request_cold_fills_delta": d.StorageCacheRequestColdFills,
	}
}

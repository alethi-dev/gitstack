package health

import (
	"os"
	"strings"
	"testing"
)

func TestDiskUsageRealDir(t *testing.T) {
	total, free, err := DiskUsage(os.TempDir())
	if err != nil {
		t.Fatalf("DiskUsage(tmp): unexpected error: %v", err)
	}
	if total == 0 {
		t.Errorf("total bytes = 0, want > 0")
	}
	if free == 0 {
		t.Errorf("free bytes = 0, want > 0")
	}
	if free > total {
		t.Errorf("free %d > total %d", free, total)
	}
}

func TestDiskUsageMissingPath(t *testing.T) {
	if _, _, err := DiskUsage("/no/such/path/really/does/not/exist"); err == nil {
		t.Fatalf("DiskUsage(missing): want error, got nil")
	}
}

func TestUsedPct(t *testing.T) {
	s := Snapshot{DiskTotalBytes: 100, DiskFreeBytes: 25}
	if got := s.UsedPct(); got != 75 {
		t.Errorf("UsedPct() = %v, want 75", got)
	}
	// Zero total must not divide by zero.
	if got := (Snapshot{}).UsedPct(); got != 0 {
		t.Errorf("UsedPct() with zero total = %v, want 0", got)
	}
}

func TestDeltaFromSubtractsCounters(t *testing.T) {
	prev := Snapshot{GitCompletedTotal: 10, GitRejectedTotal: 2, AuthRateLimitedTotal: 5, SignupThrottledTotal: 1, CheckBackfillTotal: 4}
	cur := Snapshot{GitCompletedTotal: 17, GitRejectedTotal: 2, AuthRateLimitedTotal: 8, SignupThrottledTotal: 5, CheckBackfillTotal: 9}
	d := cur.DeltaFrom(prev)
	if d.GitCompleted != 7 {
		t.Errorf("GitCompleted delta = %d, want 7", d.GitCompleted)
	}
	if d.GitRejected != 0 {
		t.Errorf("GitRejected delta = %d, want 0", d.GitRejected)
	}
	if d.AuthRateLimited != 3 {
		t.Errorf("AuthRateLimited delta = %d, want 3", d.AuthRateLimited)
	}
	if d.SignupThrottled != 4 {
		t.Errorf("SignupThrottled delta = %d, want 4", d.SignupThrottled)
	}
	if d.CheckBackfill != 5 {
		t.Errorf("CheckBackfill delta = %d, want 5", d.CheckBackfill)
	}
}

func TestDeltaFromClampsOnCounterReset(t *testing.T) {
	// A process restart resets cumulative counters; prev can exceed cur.
	// The delta must floor at 0 rather than underflow uint64.
	prev := Snapshot{GitCompletedTotal: 100}
	cur := Snapshot{GitCompletedTotal: 3}
	if d := cur.DeltaFrom(prev); d.GitCompleted != 0 {
		t.Errorf("GitCompleted delta after reset = %d, want 0", d.GitCompleted)
	}
}

func TestPropertiesIncludesGaugesAndDeltas(t *testing.T) {
	s := Snapshot{
		UptimeSeconds:        120,
		Goroutines:           42,
		DiskTotalBytes:       100,
		DiskFreeBytes:        40,
		GitActive:            3,
		GitQueued:            1,
		GitCompletedTotal:    17,
		GitCompletedMSTotal:  4200,
		SignupThrottledTotal: 6,
		SignInEvictedTotal:   11,
		CheckBackfillTotal:   9,
	}
	d := Delta{GitCompleted: 7, GitRejected: 0, AuthRateLimited: 2, SignupThrottled: 3, SignInEvicted: 4, CheckBackfill: 5}
	p := s.Properties(d)

	// A few representative gauges round-trip.
	if p["uptime_seconds"] != int64(120) {
		t.Errorf("uptime_seconds = %v, want 120", p["uptime_seconds"])
	}
	if p["goroutines"] != 42 {
		t.Errorf("goroutines = %v, want 42", p["goroutines"])
	}
	if p["git_active"] != 3 {
		t.Errorf("git_active = %v, want 3", p["git_active"])
	}
	// Derived gauge.
	if p["disk_used_pct"] != float64(60) {
		t.Errorf("disk_used_pct = %v, want 60", p["disk_used_pct"])
	}
	// Per-interval deltas are emitted alongside the cumulative counters.
	if p["git_completed_total"] != uint64(17) {
		t.Errorf("git_completed_total = %v, want 17", p["git_completed_total"])
	}
	if p["git_completed_duration_ms_total"] != uint64(4200) {
		t.Errorf("git_completed_duration_ms_total = %v, want 4200", p["git_completed_duration_ms_total"])
	}
	if p["git_completed_delta"] != uint64(7) {
		t.Errorf("git_completed_delta = %v, want 7", p["git_completed_delta"])
	}
	if p["auth_rate_limited_delta"] != uint64(2) {
		t.Errorf("auth_rate_limited_delta = %v, want 2", p["auth_rate_limited_delta"])
	}
	if p["signup_throttled_total"] != uint64(6) {
		t.Errorf("signup_throttled_total = %v, want 6", p["signup_throttled_total"])
	}
	if p["signup_throttled_delta"] != uint64(3) {
		t.Errorf("signup_throttled_delta = %v, want 3", p["signup_throttled_delta"])
	}
	if p["signin_evicted_total"] != uint64(11) || p["signin_evicted_delta"] != uint64(4) {
		t.Errorf("signin_evicted = %v / %v, want 11 / 4", p["signin_evicted_total"], p["signin_evicted_delta"])
	}
	if p["check_backfill_total"] != uint64(9) {
		t.Errorf("check_backfill_total = %v, want 9", p["check_backfill_total"])
	}
	if p["check_backfill_delta"] != uint64(5) {
		t.Errorf("check_backfill_delta = %v, want 5", p["check_backfill_delta"])
	}
	// System events must not create/update a PostHog person for the
	// synthetic distinct_id.
	if p["$process_person_profile"] != false {
		t.Errorf("$process_person_profile = %v, want false", p["$process_person_profile"])
	}
}

// TestSyncOpsCountersDeltaAndProperties covers the sync metering counters end
// to end: they diff like every other cumulative counter, clamp on a process
// restart, and reach the server_health event payload under stable property
// names.
func TestSyncOpsCountersDeltaAndProperties(t *testing.T) {
	prev := Snapshot{
		SyncOpsRecordedTotal: 1200, SyncOpsRecordedPushTotal: 900,
		SyncOpsRecordedMirrorTotal: 300, SyncOpsThrottledTotal: 3,
	}
	cur := Snapshot{
		SyncOpsRecordedTotal: 1450, SyncOpsRecordedPushTotal: 1000,
		SyncOpsRecordedMirrorTotal: 450, SyncOpsThrottledTotal: 3,
	}
	d := cur.DeltaFrom(prev)
	if d.SyncOpsRecorded != 250 {
		t.Errorf("SyncOpsRecorded delta = %d, want 250", d.SyncOpsRecorded)
	}
	if d.SyncOpsThrottled != 0 {
		t.Errorf("SyncOpsThrottled delta = %d, want 0", d.SyncOpsThrottled)
	}
	// The split counters diff independently: a period that was all mirror
	// traffic must not read as push traffic, which is the whole point of
	// carrying the kind through to the metric.
	if d.SyncOpsRecordedPush != 100 {
		t.Errorf("SyncOpsRecordedPush delta = %d, want 100", d.SyncOpsRecordedPush)
	}
	if d.SyncOpsRecordedMirror != 150 {
		t.Errorf("SyncOpsRecordedMirror delta = %d, want 150", d.SyncOpsRecordedMirror)
	}

	// A restart resets the counters; every delta must floor at 0, not
	// underflow -- the split pair goes through monotonicDelta exactly as the
	// original pair does.
	restarted := Snapshot{
		SyncOpsRecordedTotal: 7, SyncOpsRecordedPushTotal: 2, SyncOpsRecordedMirrorTotal: 5,
	}.DeltaFrom(prev)
	if restarted.SyncOpsRecorded != 0 {
		t.Errorf("SyncOpsRecorded delta after reset = %d, want 0", restarted.SyncOpsRecorded)
	}
	if restarted.SyncOpsRecordedPush != 0 {
		t.Errorf("SyncOpsRecordedPush delta after reset = %d, want 0", restarted.SyncOpsRecordedPush)
	}
	if restarted.SyncOpsRecordedMirror != 0 {
		t.Errorf("SyncOpsRecordedMirror delta after reset = %d, want 0", restarted.SyncOpsRecordedMirror)
	}

	p := cur.Properties(d)
	for name, want := range map[string]any{
		"sync_ops_recorded_total":        uint64(1450),
		"sync_ops_recorded_delta":        uint64(250),
		"sync_ops_recorded_push_total":   uint64(1000),
		"sync_ops_recorded_push_delta":   uint64(100),
		"sync_ops_recorded_mirror_total": uint64(450),
		"sync_ops_recorded_mirror_delta": uint64(150),
		"sync_ops_throttled_total":       uint64(3),
		"sync_ops_throttled_delta":       uint64(0),
	} {
		got, ok := p[name]
		if !ok {
			t.Errorf("Properties is missing %q; the enforce-flip decision reads this metric", name)
			continue
		}
		if got != want {
			t.Errorf("Properties[%q] = %v, want %v", name, got, want)
		}
	}
}

func TestEntityCacheCountersDeltaAndProperties(t *testing.T) {
	prev := Snapshot{EntityCacheHitsTotal: 100, EntityCacheMissesTotal: 10, EntityCacheInvalidationsTotal: 4, EntityCacheEvictionsTotal: 1}
	cur := Snapshot{EntityCacheHitsTotal: 180, EntityCacheMissesTotal: 15, EntityCacheInvalidationsTotal: 6,
		EntityCacheEvictionsTotal: 1, EntityCacheEntries: 42}
	p := cur.Properties(cur.DeltaFrom(prev))
	for name, want := range map[string]any{
		"entity_cache_hits_delta":          uint64(80),
		"entity_cache_misses_delta":        uint64(5),
		"entity_cache_invalidations_delta": uint64(2),
		"entity_cache_evictions_delta":     uint64(0),
		"entity_cache_entries":             42,
	} {
		if got := p[name]; got != want {
			t.Errorf("%s = %v (%T), want %v", name, got, got, want)
		}
	}
	// A restart resets the counters: the deltas floor at 0.
	if d := (Snapshot{EntityCacheHitsTotal: 3}).DeltaFrom(prev); d.EntityCacheHits != 0 {
		t.Errorf("hits delta after a restart = %d, want 0", d.EntityCacheHits)
	}
}

func TestEventsCountersDeltaAndProperties(t *testing.T) {
	prev := Snapshot{EventsDroppedTotal: 2, EventsOversizedTotal: 5}
	cur := Snapshot{EventsDroppedTotal: 3, EventsOversizedTotal: 5}
	p := cur.Properties(cur.DeltaFrom(prev))
	for name, want := range map[string]uint64{
		"events_dropped_total":   3,
		"events_dropped_delta":   1,
		"events_oversized_total": 5,
		"events_oversized_delta": 0,
	} {
		if got := p[name]; got != want {
			t.Errorf("%s = %v (%T), want %v", name, got, got, want)
		}
	}
}

// The event names the build, and with a jobs reading carries its
// running, longest and stuck figures and the panics with their delta.
// Without one, no jobs_* properties.
func TestBuildAndJobsProperties(t *testing.T) {
	prev := Snapshot{Jobs: &Jobs{PanicsTotal: 1}}
	cur := Snapshot{Build: "0.12.4+2026.11.22.abc1234", Jobs: &Jobs{Total: 30, Running: 2, LongestSeconds: 1200,
		Stuck: []string{"github-inbound", "storage-replay-pushes"}, PanicsTotal: 3}}
	p := cur.Properties(cur.DeltaFrom(prev))
	for name, want := range map[string]any{
		"build":                        "0.12.4+2026.11.22.abc1234",
		"jobs_total":                   30,
		"jobs_running":                 2,
		"jobs_longest_running_seconds": int64(1200),
		"jobs_stuck":                   "github-inbound,storage-replay-pushes",
		"jobs_stuck_count":             2,
		"jobs_panics_total":            uint64(3),
		"jobs_panics_delta":            uint64(2),
	} {
		if got := p[name]; got != want {
			t.Errorf("%s = %v (%T), want %v", name, got, got, want)
		}
	}
	for name := range (Snapshot{}).Properties(Delta{}) {
		if strings.HasPrefix(name, "jobs_") {
			t.Errorf("without a jobs reading the event has %s", name)
		}
	}
}

// Under the storage core the event carries the bucket's traffic: requests
// by billing class and bytes each way, each with its delta, floored at 0
// after a restart. Without it, none of it.
func TestStorageBucketDeltaAndProperties(t *testing.T) {
	prev := Snapshot{StorageBucket: &StorageBucket{ClassATotal: 10, ClassBTotal: 100, BytesInTotal: 1000, BytesOutTotal: 50}}
	cur := Snapshot{StorageBucket: &StorageBucket{ClassATotal: 12, ClassBTotal: 130, BytesInTotal: 4000, BytesOutTotal: 80}}
	p := cur.Properties(cur.DeltaFrom(prev))
	for name, want := range map[string]any{
		"storage_bucket_class_a_total":   uint64(12),
		"storage_bucket_class_a_delta":   uint64(2),
		"storage_bucket_class_b_total":   uint64(130),
		"storage_bucket_class_b_delta":   uint64(30),
		"storage_bucket_bytes_in_total":  uint64(4000),
		"storage_bucket_bytes_in_delta":  uint64(3000),
		"storage_bucket_bytes_out_total": uint64(80),
		"storage_bucket_bytes_out_delta": uint64(30),
	} {
		if got := p[name]; got != want {
			t.Errorf("%s = %v (%T), want %v", name, got, got, want)
		}
	}
	if d := (Snapshot{StorageBucket: &StorageBucket{ClassBTotal: 1}}).DeltaFrom(prev); d.StorageBucket.ClassBTotal != 0 {
		t.Errorf("class B delta after a restart = %d, want 0", d.StorageBucket.ClassBTotal)
	}
	off := Snapshot{}.Properties(Delta{})
	for name := range p {
		if _, ok := off[name]; ok && (strings.HasPrefix(name, "storage_bucket_class_") || strings.HasPrefix(name, "storage_bucket_bytes_")) {
			t.Errorf("without the bucket's reading the event has %s", name)
		}
	}
}

// Under the storage core the event carries the caches' reading: bytes,
// budget, the share of it used, repos, and evictions and cold fills with
// their deltas.
// Without the core, none of it.
func TestStorageCacheDeltaAndProperties(t *testing.T) {
	prev := Snapshot{StorageCache: &StorageCache{EvictionsTotal: 3, EvictedBytesTotal: 300,
		ColdFillsTotal: 20, RequestColdFillsTotal: 1}}
	cur := Snapshot{StorageCache: &StorageCache{Bytes: 750, Repos: 4, Budget: 1000, EvictionsTotal: 5, EvictedBytesTotal: 900,
		ColdFillsTotal: 28, RequestColdFillsTotal: 2}}
	p := cur.Properties(cur.DeltaFrom(prev))
	for name, want := range map[string]any{
		"storage_cache_bytes":                    int64(750),
		"storage_cache_budget_bytes":             int64(1000),
		"storage_cache_used_pct":                 75.0,
		"storage_cache_repos":                    int64(4),
		"storage_cache_evictions_total":          uint64(5),
		"storage_cache_evictions_delta":          uint64(2),
		"storage_cache_evicted_bytes_total":      uint64(900),
		"storage_cache_evicted_bytes_delta":      uint64(600),
		"storage_cache_cold_fills_total":         uint64(28),
		"storage_cache_cold_fills_delta":         uint64(8),
		"storage_cache_request_cold_fills_total": uint64(2),
		"storage_cache_request_cold_fills_delta": uint64(1),
	} {
		if got := p[name]; got != want {
			t.Errorf("%s = %v (%T), want %v", name, got, got, want)
		}
	}
	// A restart resets the counters: the deltas floor at 0.
	if d := (Snapshot{StorageCache: &StorageCache{EvictionsTotal: 1}}).DeltaFrom(prev); d.StorageCacheEvictions != 0 {
		t.Errorf("evictions delta after a restart = %d, want 0", d.StorageCacheEvictions)
	}
	off := Snapshot{}.Properties(Delta{})
	for name := range p {
		if _, ok := off[name]; ok && strings.HasPrefix(name, "storage_cache_") {
			t.Errorf("without the core the event has %s", name)
		}
	}
}

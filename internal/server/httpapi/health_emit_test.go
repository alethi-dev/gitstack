package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/health"
)

func TestRunHealthOnceEmitsServerHealthWithDeltas(t *testing.T) {
	t.Parallel()
	_, s := newTestServer(t)

	var gotEvent string
	var gotProps map[string]any
	calls := 0
	sink := func(event string, props map[string]any) {
		calls++
		gotEvent, gotProps = event, props
	}

	prev := health.Snapshot{GitCompletedTotal: 3, AuthRateLimitedTotal: 1}
	next := s.runHealthOnce(context.Background(), prev, sink)

	if calls != 1 {
		t.Fatalf("sink called %d times, want 1", calls)
	}
	if gotEvent != "server_health" {
		t.Errorf("event = %q, want server_health", gotEvent)
	}
	// System event must not materialize a person for the synthetic id.
	if gotProps["$process_person_profile"] != false {
		t.Errorf("$process_person_profile = %v, want false", gotProps["$process_person_profile"])
	}
	// Per-interval deltas and derived gauges are present.
	if _, ok := gotProps["git_completed_delta"]; !ok {
		t.Errorf("props missing git_completed_delta: %v", gotProps)
	}
	if _, ok := gotProps["disk_used_pct"]; !ok {
		t.Errorf("props missing disk_used_pct: %v", gotProps)
	}
	// The returned snapshot becomes the next prev and reflects live state.
	if next.GitCompletedTotal != s.gitGov.metrics().Completed {
		t.Errorf("returned snapshot GitCompletedTotal = %d, want live %d",
			next.GitCompletedTotal, s.gitGov.metrics().Completed)
	}
}

// TestHealthEmitJobBaselinesBeforeEmitting: the job's start-up run only takes
// the baseline, so the first event carries per-interval deltas rather than
// counts since startup; every later run emits once.
func TestHealthEmitJobBaselinesBeforeEmitting(t *testing.T) {
	t.Parallel()
	_, s := newTestServer(t)
	calls := 0
	j := s.healthEmitJob(healthEmitInterval, func(string, map[string]any) { calls++ })
	if !j.Immediate || j.Interval != healthEmitInterval {
		t.Fatalf("health emit job must baseline at start then run every interval: %+v", j)
	}
	j.Run(t.Context())
	if calls != 0 {
		t.Fatalf("start-up run emitted %d events, want 0 (baseline only)", calls)
	}
	j.Run(t.Context())
	j.Run(t.Context())
	if calls != 2 {
		t.Fatalf("two interval runs emitted %d events, want 2", calls)
	}
}

// With the storage shadow wired, every emitted event carries its reading
// (taken by the emitter only); without it, none.
func TestHealthEmitCarriesTheStorageReading(t *testing.T) {
	_, s := newTestServer(t)
	var got map[string]any
	sink := func(_ string, props map[string]any) { got = props }

	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	t.Setenv("RAILWAY_REPLICA_ID", "replica-a")
	s.runHealthOnce(t.Context(), health.Snapshot{}, sink)
	if got["environment"] != "production" || got["host"] != "replica-a" {
		t.Fatalf("environment and host: %v %v", got["environment"], got["host"])
	}
	if _, ok := got["storage_alarms"]; ok {
		t.Fatalf("no storage view, but the event has storage properties: %v", got)
	}

	// A review data setting the server cannot use raises it too.
	s.WithReviewDataProblem("GITSTACK_DATABASE_URL is not a postgres:// URL")
	s.runHealthOnce(t.Context(), health.Snapshot{}, sink)
	if got["storage_alarm"] != health.AlarmConfigError || got["review_data_config_error"] != "GITSTACK_DATABASE_URL is not a postgres:// URL" {
		t.Fatalf("review data setting in error: %v", got)
	}
	s.WithReviewDataProblem("")

	fake := &fakeStorage{health: health.Storage{NotLinked: 1}}
	s.WithStorage(fake)
	prev := s.runHealthOnce(t.Context(), health.Snapshot{}, sink)
	if prev.Storage == nil || got["storage_not_linked"] != 1 || got["storage_alarm"] != health.AlarmNotLinked || got["storage_mode"] != "core" {
		t.Fatalf("a storage reading: %v", got)
	}
}

// Under the storage core the snapshot reads the caches (in memory, so the
// admin status endpoint has it too), and the event carries the
// storage_cache_* properties; without the core, none.
func TestHealthCarriesTheStorageCaches(t *testing.T) {
	t.Parallel()
	_, s := newTestServer(t)
	if snap := s.collectHealth(t.Context()); snap.StorageCache != nil {
		t.Fatalf("no core, but a cache reading: %+v", snap.StorageCache)
	}
	reading := health.StorageCache{Bytes: 10, Repos: 2, Budget: 100, EvictionsTotal: 1}
	s.WithStorageCache(func() health.StorageCache { return reading })
	var got map[string]any
	s.runHealthOnce(t.Context(), health.Snapshot{}, func(_ string, props map[string]any) { got = props })
	if got["storage_cache_bytes"] != int64(10) || got["storage_cache_budget_bytes"] != int64(100) || got["storage_cache_repos"] != int64(2) ||
		got["storage_cache_evictions_total"] != uint64(1) {
		t.Fatalf("the event under the core: %v", got)
	}
}

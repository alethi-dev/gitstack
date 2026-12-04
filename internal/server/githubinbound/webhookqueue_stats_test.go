package githubinbound

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// second is one second expressed in the unix-nanosecond units webhook_events
// stores received_at/processed_at in; oneHour is 3600 of them.
const (
	second  = int64(1_000_000_000)
	oneHour = 3600 * second
)

// seedWebhookEvents enqueues four deliveries at a common receipt time and drives
// them to terminal states with known apply latencies, so the aggregate queries
// have a deterministic shape to assert:
//
//	check_run/done    x2, latencies 2s and 4s (avg 3s, max 4s)
//	check_run/failed  x1, latency 1s, last_error "boom: apply failed"
//	issues/pending    x1, never processed (no latency)
//
// It returns the common base receipt time (unix nanos).
func seedWebhookEvents(t *testing.T, q *WebhookQueue) int64 {
	t.Helper()
	ctx := context.Background()
	base := int64(1_700_000_000) * second // a plausible unix-nanos receipt time

	enq := func(delivery, eventType string) {
		if err := q.Enqueue(ctx, delivery, eventType, []byte("{}"), base); err != nil {
			t.Fatalf("Enqueue %s: %v", delivery, err)
		}
	}
	enq("d1", "check_run")
	enq("d2", "check_run")
	enq("d3", "check_run")
	enq("d4", "issues")

	claimed, err := q.ClaimPending(ctx, 100)
	if err != nil {
		t.Fatalf("ClaimPending: %v", err)
	}
	id := map[string]int64{}
	for _, c := range claimed {
		id[c.DeliveryID] = c.ID
	}

	if err := q.MarkDone(ctx, id["d1"], base+2*second); err != nil {
		t.Fatalf("MarkDone d1: %v", err)
	}
	if err := q.MarkDone(ctx, id["d2"], base+4*second); err != nil {
		t.Fatalf("MarkDone d2: %v", err)
	}
	// maxAttempts=1 so the first failure parks the row as 'failed'.
	if err := q.MarkFailed(ctx, id["d3"], 1, "boom: apply failed", base+1*second); err != nil {
		t.Fatalf("MarkFailed d3: %v", err)
	}
	// d4 stays pending.
	return base
}

func findStat(stats []WebhookEventStat, eventType, status string) (WebhookEventStat, bool) {
	for _, s := range stats {
		if s.EventType == eventType && s.Status == status {
			return s, true
		}
	}
	return WebhookEventStat{}, false
}

func TestWebhookQueueStatsGroupsAndLatency(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	base := seedWebhookEvents(t, q)
	ctx := context.Background()

	stats, err := q.Stats(ctx, base-second, "")
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}

	done, ok := findStat(stats, "check_run", "done")
	if !ok {
		t.Fatalf("no check_run/done bucket in %+v", stats)
	}
	if done.Total != 2 || done.Processed != 2 {
		t.Errorf("check_run/done counts = total %d processed %d; want 2/2", done.Total, done.Processed)
	}
	if done.AvgLatencySecs != 3 || done.MaxLatencySecs != 4 {
		t.Errorf("check_run/done latency = avg %v max %v; want avg 3 max 4", done.AvgLatencySecs, done.MaxLatencySecs)
	}

	failed, ok := findStat(stats, "check_run", "failed")
	if !ok {
		t.Fatalf("no check_run/failed bucket in %+v", stats)
	}
	if failed.Total != 1 || failed.Processed != 1 || failed.MaxLatencySecs != 1 {
		t.Errorf("check_run/failed = %+v; want total 1 processed 1 max 1s", failed)
	}

	pending, ok := findStat(stats, "issues", "pending")
	if !ok {
		t.Fatalf("no issues/pending bucket in %+v", stats)
	}
	// A never-processed bucket must report no latency, not a spurious average.
	if pending.Total != 1 || pending.Processed != 0 || pending.AvgLatencySecs != 0 || pending.MaxLatencySecs != 0 {
		t.Errorf("issues/pending = %+v; want total 1 processed 0 latency 0", pending)
	}
}

func TestWebhookQueueStatsEventFilterAndWindow(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	base := seedWebhookEvents(t, q)
	ctx := context.Background()

	// Filtering to check_run drops the issues bucket entirely.
	only, err := q.Stats(ctx, base-second, "check_run")
	if err != nil {
		t.Fatalf("Stats(check_run): %v", err)
	}
	for _, s := range only {
		if s.EventType != "check_run" {
			t.Errorf("event filter leaked %q into %+v", s.EventType, only)
		}
	}
	if _, ok := findStat(only, "issues", "pending"); ok {
		t.Error("issues bucket present despite check_run filter")
	}

	// A cutoff past every receipt time yields nothing.
	future, err := q.Stats(ctx, base+oneHour, "")
	if err != nil {
		t.Fatalf("Stats(future): %v", err)
	}
	if len(future) != 0 {
		t.Errorf("future window = %+v; want empty", future)
	}
}

func TestWebhookQueueFailureReasons(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	base := seedWebhookEvents(t, q)
	ctx := context.Background()

	reasons, err := q.FailureReasons(ctx, base-second, "", 10)
	if err != nil {
		t.Fatalf("FailureReasons: %v", err)
	}
	if len(reasons) != 1 || reasons[0].Error != "boom: apply failed" || reasons[0].Count != 1 {
		t.Fatalf("reasons = %+v; want one boom/1", reasons)
	}
}

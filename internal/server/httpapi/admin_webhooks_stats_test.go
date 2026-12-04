package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

// webhookStatsServer wires a Server whose only optional dependency is an async
// webhook queue over a fresh migrated DB, so the stats handler has real
// webhook_events rows to aggregate.
func webhookStatsServer(t *testing.T) (*Server, *githubinbound.WebhookQueue) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	s := &Server{cfg: &config.Config{}, sqlDB: sqlDB}
	q := githubinbound.NewWebhookQueue(sqlDB)
	s.webhookQueue = q
	return s, q
}

// seedProcessedCheckRun enqueues one check_run delivery received `latency`
// before now and marks it done, so it falls inside the default 24h window with
// a known apply latency.
func seedProcessedCheckRun(t *testing.T, q *githubinbound.WebhookQueue, delivery string, latency time.Duration) {
	t.Helper()
	ctx := context.Background()
	received := time.Now().Add(-time.Hour).UnixNano()
	if err := q.Enqueue(ctx, delivery, "check_run", []byte("{}"), received); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	claimed, err := q.ClaimPending(ctx, 100)
	if err != nil {
		t.Fatalf("ClaimPending: %v", err)
	}
	for _, c := range claimed {
		if c.DeliveryID == delivery {
			if err := q.MarkDone(ctx, c.ID, received+latency.Nanoseconds()); err != nil {
				t.Fatalf("MarkDone: %v", err)
			}
		}
	}
}

func getWebhookStats(t *testing.T, s *Server, rawQuery string) *httptest.ResponseRecorder {
	t.Helper()
	url := "/api/v1/admin/webhooks/stats"
	if rawQuery != "" {
		url += "?" + rawQuery
	}
	r := httptest.NewRequest("GET", url, nil)
	w := httptest.NewRecorder()
	s.handleAdminWebhookStats(w, r)
	return w
}

func TestHandleAdminWebhookStatsAggregatesProcessedDeliveries(t *testing.T) {
	t.Parallel()
	s, q := webhookStatsServer(t)
	seedProcessedCheckRun(t, q, "d1", 2*time.Second)

	w := getWebhookStats(t, s, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp adminWebhookStatsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.SinceSecs != 86400 {
		t.Errorf("SinceSecs = %d; want the 24h default (86400)", resp.SinceSecs)
	}
	if len(resp.Stats) != 1 {
		t.Fatalf("stats = %+v; want one bucket", resp.Stats)
	}
	st := resp.Stats[0]
	if st.EventType != "check_run" || st.Status != "done" || st.Total != 1 || st.Processed != 1 {
		t.Errorf("stat = %+v; want check_run/done total 1 processed 1", st)
	}
	if st.MaxLatencySecs != 2 {
		t.Errorf("MaxLatencySecs = %v; want 2", st.MaxLatencySecs)
	}
}

func TestHandleAdminWebhookStatsEventFilter(t *testing.T) {
	t.Parallel()
	s, q := webhookStatsServer(t)
	seedProcessedCheckRun(t, q, "d1", time.Second)
	// An unrelated event type that must be filtered out by ?event=check_run.
	if err := q.Enqueue(context.Background(), "d2", "issues", []byte("{}"), time.Now().Add(-time.Hour).UnixNano()); err != nil {
		t.Fatalf("Enqueue issues: %v", err)
	}

	w := getWebhookStats(t, s, "event=check_run")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp adminWebhookStatsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Event != "check_run" {
		t.Errorf("Event = %q; want check_run echoed back", resp.Event)
	}
	for _, st := range resp.Stats {
		if st.EventType != "check_run" {
			t.Errorf("event filter leaked %q into %+v", st.EventType, resp.Stats)
		}
	}
}

func TestHandleAdminWebhookStatsFailureReasons(t *testing.T) {
	t.Parallel()
	s, q := webhookStatsServer(t)
	ctx := context.Background()
	received := time.Now().Add(-time.Hour).UnixNano()
	if err := q.Enqueue(ctx, "d1", "check_run", []byte("{}"), received); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	claimed, err := q.ClaimPending(ctx, 100)
	if err != nil {
		t.Fatalf("ClaimPending: %v", err)
	}
	if err := q.MarkFailed(ctx, claimed[0].ID, 1, "apply check: deadline exceeded", received+time.Second.Nanoseconds()); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}

	w := getWebhookStats(t, s, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp adminWebhookStatsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Failures) != 1 || resp.Failures[0].Error != "apply check: deadline exceeded" || resp.Failures[0].Count != 1 {
		t.Fatalf("failures = %+v; want one deadline-exceeded/1", resp.Failures)
	}
}

func TestHandleAdminWebhookStatsBadParams(t *testing.T) {
	t.Parallel()
	s, _ := webhookStatsServer(t)
	for _, raw := range []string{"since_secs=0", "since_secs=-5", "since_secs=abc", "limit=0", "limit=abc"} {
		w := getWebhookStats(t, s, raw)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%q status = %d; want 400", raw, w.Code)
		}
	}
	// Over the cap is clamped, not rejected.
	if w := getWebhookStats(t, s, "limit=99999"); w.Code != http.StatusOK {
		t.Errorf("limit over cap status = %d; want 200 (clamped)", w.Code)
	}
}

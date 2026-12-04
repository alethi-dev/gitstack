package httpapi

import (
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Operator observability for inbound GitHub webhook health: how many check_run
// (and other) deliveries land, fail, or stall, and how slowly they apply. The
// webhook path persists each delivery to webhook_events and a background worker
// drains it into gh_checks; when that path lags, check results only surface
// after the reconcile poll. gsadmin webhooks stats reads these aggregates to
// measure how often that happens. Read-only; never writes.

const (
	adminWebhookStatsDefaultSince = 24 * time.Hour
	adminWebhookStatsDefaultLimit = 10
	adminWebhookStatsMaxLimit     = 100
)

// adminWebhookEventStat is one (event_type, status) aggregate in the stats
// payload. AvgLatencySecs/MaxLatencySecs are apply latency in seconds over the
// Processed rows; both are 0 for a bucket with nothing processed yet (e.g. a
// 'pending' bucket).
type adminWebhookEventStat struct {
	EventType      string  `json:"event_type"`
	Status         string  `json:"status"`
	Total          int64   `json:"total"`
	Processed      int64   `json:"processed"`
	AvgLatencySecs float64 `json:"avg_latency_secs"`
	MaxLatencySecs float64 `json:"max_latency_secs"`
}

// adminWebhookFailureReason is one distinct last_error among failed deliveries
// in the window, with how many deliveries carry it.
type adminWebhookFailureReason struct {
	Error string `json:"error"`
	Count int64  `json:"count"`
}

// adminWebhookStatsResponse is GET /admin/webhooks/stats' payload: the window
// and filter echoed back, the per-bucket aggregates, and the top failure
// reasons.
type adminWebhookStatsResponse struct {
	SinceSecs int64                       `json:"since_secs"`
	Event     string                      `json:"event"`
	Stats     []adminWebhookEventStat     `json:"stats"`
	Failures  []adminWebhookFailureReason `json:"failures"`
}

// handleAdminWebhookStats serves GET /admin/webhooks/stats: webhook_events
// aggregated by (event_type, status) over a recent window, plus the top
// last_error values among failed deliveries. ?event= restricts to one event
// type (e.g. check_run), ?since_secs= sets the window (default 24h), ?limit=
// caps the failure-reason list (default 10, max 100). 503 when the async
// webhook queue is not wired: sync mode never populates webhook_events, so
// there is nothing to aggregate.
func (s *Server) handleAdminWebhookStats(w http.ResponseWriter, r *http.Request) {
	if s.webhookQueue == nil {
		writeErr(w, http.StatusServiceUnavailable, "webhooks_disabled", "async webhook queue is not enabled")
		return
	}
	query := r.URL.Query()
	sinceSecs, err := parseAdminWebhookSince(query.Get("since_secs"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_since", err.Error())
		return
	}
	limit, err := parseAdminLimit(query.Get("limit"), adminWebhookStatsDefaultLimit, adminWebhookStatsMaxLimit)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_limit", err.Error())
		return
	}
	event := query.Get("event")

	ctx := r.Context()
	since := time.Now().Add(-time.Duration(sinceSecs) * time.Second).UnixNano()
	stats, err := s.webhookQueue.Stats(ctx, since, event)
	if err != nil {
		writeInternalErr(r.Context(), w, "webhook_stats", err)
		return
	}
	failures, err := s.webhookQueue.FailureReasons(ctx, since, event, limit)
	if err != nil {
		writeInternalErr(r.Context(), w, "webhook_failures", err)
		return
	}

	resp := adminWebhookStatsResponse{
		SinceSecs: sinceSecs,
		Event:     event,
		Stats:     make([]adminWebhookEventStat, 0, len(stats)),
		Failures:  make([]adminWebhookFailureReason, 0, len(failures)),
	}
	for _, st := range stats {
		resp.Stats = append(resp.Stats, adminWebhookEventStat{
			EventType: st.EventType, Status: st.Status, Total: st.Total, Processed: st.Processed,
			AvgLatencySecs: st.AvgLatencySecs, MaxLatencySecs: st.MaxLatencySecs,
		})
	}
	for _, f := range failures {
		resp.Failures = append(resp.Failures, adminWebhookFailureReason{Error: f.Error, Count: f.Count})
	}
	writeJSON(w, http.StatusOK, resp)
}

// parseAdminWebhookSince parses ?since_secs=: empty defaults to
// adminWebhookStatsDefaultSince, and the value must be a positive integer
// number of seconds.
func parseAdminWebhookSince(raw string) (int64, error) {
	if raw == "" {
		return int64(adminWebhookStatsDefaultSince / time.Second), nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("since_secs must be an integer")
	}
	if n <= 0 {
		return 0, fmt.Errorf("since_secs must be positive")
	}
	return n, nil
}

// parseAdminLimit parses an admin endpoint's ?limit=: empty defaults to def,
// and anything over max is clamped down to it. Its errors are the 400 body.
func parseAdminLimit(raw string, def, max int) (int, error) {
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("limit must be an integer")
	}
	if n <= 0 {
		return 0, fmt.Errorf("limit must be positive")
	}
	if n > max {
		n = max
	}
	return n, nil
}

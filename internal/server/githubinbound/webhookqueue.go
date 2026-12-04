package githubinbound

import (
	"context"
	"database/sql"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// WebhookQueue is the durable inbox for inbound GitHub webhook deliveries. The
// HTTP handler enqueues each raw delivery (deduped by GitHub's delivery id) and
// returns immediately; a Worker drains it, so a slow DB or processing step never
// blocks GitHub's ~10s webhook-delivery timeout.
type WebhookQueue struct {
	q  *db.Queries // reads (read pool)
	qw *db.Queries // writes (write pool)
}

// NewWebhookQueue binds both reads and writes to a single handle. Kept for tests
// and the single-pool path; production wiring uses NewWebhookQueueRW.
func NewWebhookQueue(sqlDB *sql.DB) *WebhookQueue {
	q := db.New(sqlDB)
	return &WebhookQueue{q: q, qw: q}
}

// NewWebhookQueueRW splits the queue across the read/write pools: ClaimPending is
// a SELECT served by the read pool; Enqueue/MarkDone/MarkFailed write via qw.
func NewWebhookQueueRW(readDB, writeDB *sql.DB) *WebhookQueue {
	return &WebhookQueue{q: db.New(readDB), qw: db.New(writeDB)}
}

// QueuedWebhook is one pending delivery claimed for processing.
type QueuedWebhook struct {
	ID         int64
	DeliveryID string
	EventType  string
	Payload    []byte
	Attempts   int64
}

// Enqueue persists a raw delivery. Duplicate delivery ids are ignored (GitHub
// redelivers on timeout), so this is idempotent per delivery.
func (wq *WebhookQueue) Enqueue(ctx context.Context, deliveryID, eventType string, payload []byte, receivedAt int64) error {
	return wq.qw.InsertWebhookEvent(ctx, db.InsertWebhookEventParams{
		DeliveryID: deliveryID,
		EventType:  eventType,
		Payload:    payload,
		ReceivedAt: receivedAt,
	})
}

// CountPending reports how many deliveries are awaiting processing, a backlog
// gauge for server health. Served by the read pool.
func (wq *WebhookQueue) CountPending(ctx context.Context) (int, error) {
	n, err := wq.q.CountPendingWebhookEvents(ctx)
	return int(n), err
}

// ClaimPending returns up to limit pending deliveries in arrival order.
func (wq *WebhookQueue) ClaimPending(ctx context.Context, limit int) ([]QueuedWebhook, error) {
	rows, err := wq.q.ClaimPendingWebhookEvents(ctx, int64(limit))
	if err != nil {
		return nil, err
	}
	out := make([]QueuedWebhook, 0, len(rows))
	for _, r := range rows {
		out = append(out, QueuedWebhook{
			ID:         r.ID,
			DeliveryID: r.DeliveryID,
			EventType:  r.EventType,
			Payload:    r.Payload,
			Attempts:   r.Attempts,
		})
	}
	return out, nil
}

// MarkDone marks a delivery applied.
func (wq *WebhookQueue) MarkDone(ctx context.Context, id, processedAt int64) error {
	return wq.qw.MarkWebhookEventDone(ctx, db.MarkWebhookEventDoneParams{ProcessedAt: processedAt, ID: id})
}

// MarkFailed records a processing error. The delivery stays pending (and is
// retried) until attempts reach maxAttempts, then it is parked as failed.
func (wq *WebhookQueue) MarkFailed(ctx context.Context, id int64, maxAttempts int, lastErr string, processedAt int64) error {
	return wq.qw.MarkWebhookEventFailed(ctx, db.MarkWebhookEventFailedParams{
		MaxAttempts: int64(maxAttempts),
		LastError:   lastErr,
		ProcessedAt: processedAt,
		ID:          id,
	})
}

// WebhookEventStat is one (event_type, status) aggregate over a time window: how
// many deliveries landed in that bucket, how many have been processed, and how
// slowly they applied. AvgLatencySecs/MaxLatencySecs are apply latency
// (processed_at - received_at) in seconds, measured only over the Processed
// rows; both are 0 for a bucket with nothing processed yet (e.g. status
// 'pending').
type WebhookEventStat struct {
	EventType      string
	Status         string
	Total          int64
	Processed      int64
	AvgLatencySecs float64
	MaxLatencySecs float64
}

// WebhookFailureReason is one distinct last_error among failed deliveries in the
// window, with how many deliveries carry it.
type WebhookFailureReason struct {
	Error string
	Count int64
}

// Stats aggregates webhook_events received at/after since (unix nanoseconds) by
// (event_type, status): delivery counts and apply-latency summaries. eventType
// "" aggregates every type; a non-empty value restricts to it. Served by the
// read pool.
func (wq *WebhookQueue) Stats(ctx context.Context, since int64, eventType string) ([]WebhookEventStat, error) {
	rows, err := wq.q.WebhookEventStats(ctx, db.WebhookEventStatsParams{Since: since, EventType: eventType})
	if err != nil {
		return nil, err
	}
	out := make([]WebhookEventStat, 0, len(rows))
	for _, r := range rows {
		out = append(out, WebhookEventStat{
			EventType:      r.EventType,
			Status:         r.Status,
			Total:          r.Total,
			Processed:      r.Processed,
			AvgLatencySecs: r.AvgLatencySeconds,
			MaxLatencySecs: r.MaxLatencySeconds,
		})
	}
	return out, nil
}

// FailureReasons returns the most common last_error values among failed
// deliveries received at/after since (unix nanoseconds), most frequent first, up
// to limit. eventType "" spans every type. Served by the read pool.
func (wq *WebhookQueue) FailureReasons(ctx context.Context, since int64, eventType string, limit int) ([]WebhookFailureReason, error) {
	rows, err := wq.q.WebhookEventFailureReasons(ctx, db.WebhookEventFailureReasonsParams{
		Since: since, EventType: eventType, Lim: int64(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]WebhookFailureReason, 0, len(rows))
	for _, r := range rows {
		out = append(out, WebhookFailureReason{Error: r.LastError, Count: r.Total})
	}
	return out, nil
}

// pruneBatch is how many rows one retention delete removes, so no single
// statement holds the write lock for long.
const pruneBatch = 1000

// PruneDone deletes the applied deliveries received before before, in
// batches, and reports how many it deleted. Pending and failed deliveries
// stay: a failed one is kept to be read and replayed. Nothing else prunes
// the table, and every delivery keeps its whole payload.
func (wq *WebhookQueue) PruneDone(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		n, err := wq.qw.DeleteDoneWebhookEventsBefore(ctx, db.DeleteDoneWebhookEventsBeforeParams{
			Before: before.UnixNano(), Lim: pruneBatch,
		})
		total += n
		if err != nil || n < pruneBatch {
			return total, err
		}
	}
}

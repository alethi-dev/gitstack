-- name: InsertWebhookEvent :exec
INSERT INTO webhook_events (delivery_id, event_type, payload, received_at)
VALUES (@delivery_id, @event_type, @payload, @received_at)
ON CONFLICT(delivery_id) DO NOTHING;

-- name: ClaimPendingWebhookEvents :many
SELECT id, delivery_id, event_type, payload, attempts
FROM webhook_events
WHERE status = 'pending'
ORDER BY id
LIMIT sqlc.arg(lim)::bigint;

-- name: CountPendingWebhookEvents :one
SELECT COUNT(*) FROM webhook_events WHERE status = 'pending';

-- name: MarkWebhookEventDone :exec
UPDATE webhook_events
SET status = 'done', processed_at = @processed_at
WHERE id = @id;

-- name: MarkWebhookEventFailed :exec
UPDATE webhook_events
SET status = CASE WHEN attempts + 1 >= @max_attempts THEN 'failed' ELSE 'pending' END,
    attempts = attempts + 1,
    last_error = @last_error,
    processed_at = @processed_at
WHERE id = @id;

-- name: WebhookEventStats :many
-- Aggregate deliveries received at/after @since (unix nanoseconds) into one row
-- per (event_type, status). apply latency = processed_at - received_at, in
-- seconds; it is measured only over processed rows (processed_at > 0), since a
-- still-pending row has no apply time yet. CASTs pin concrete Go types: bare
-- COUNT/AVG/MAX over CASE expressions decode as interface{} otherwise. An empty
-- @event_type matches every type; a non-empty one restricts to it.
SELECT
    event_type,
    status,
    COUNT(*) AS total,
    SUM(CASE WHEN processed_at > 0 THEN 1 ELSE 0 END)::bigint AS processed,
    COALESCE(AVG(CASE WHEN processed_at > 0 THEN (processed_at - received_at) / 1000000000.0 END), 0)::double precision AS avg_latency_seconds,
    COALESCE(MAX(CASE WHEN processed_at > 0 THEN (processed_at - received_at) / 1000000000.0 END), 0)::double precision AS max_latency_seconds
FROM webhook_events
WHERE received_at >= @since
  AND (@event_type = '' OR event_type = @event_type)
GROUP BY event_type, status
ORDER BY event_type, status;

-- name: WebhookEventFailureReasons :many
-- Top distinct last_error values among failed deliveries received at/after
-- @since (unix nanoseconds), most frequent first, capped at @lim. Empty errors
-- are excluded; an empty @event_type matches every type.
SELECT
    last_error,
    COUNT(*) AS total
FROM webhook_events
WHERE received_at >= @since
  AND status = 'failed'
  AND last_error != ''
  AND (@event_type = '' OR event_type = @event_type)
GROUP BY last_error
ORDER BY total DESC, last_error
LIMIT sqlc.arg(lim)::bigint;

-- name: DeleteDoneWebhookEventsBefore :execrows
-- The retention job's delete: up to @lim applied deliveries received before
-- @before (unix nanoseconds), oldest first. Pending and failed rows stay, so a
-- failed delivery can still be read and replayed. The job deletes in batches
-- so no one statement holds the write lock for long.
DELETE FROM webhook_events
WHERE webhook_events.id IN (
    SELECT w.id FROM webhook_events AS w
    WHERE w.status = 'done' AND w.received_at < @before
    ORDER BY w.id
    LIMIT sqlc.arg(lim)::bigint);

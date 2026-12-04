-- The email outbox (migration 00014_email_outbox.sql). now is the
-- caller's clock.

-- name: InsertEmailOutbox :execrows
-- A key already here makes this a no-op: the notice is queued or sent.
INSERT INTO email_outbox (key, kind, to_addr, subject, html, body_text, next_at, created_at)
VALUES (sqlc.arg(key), sqlc.arg(kind), sqlc.arg(to_addr), sqlc.arg(subject), sqlc.arg(html),
        sqlc.arg(body_text), sqlc.arg(now)::timestamptz, sqlc.arg(now)::timestamptz)
ON CONFLICT (key) DO NOTHING;

-- name: EmailOutboxHasKey :one
SELECT EXISTS (SELECT 1 FROM email_outbox WHERE key = $1);

-- name: ClaimEmailOutbox :one
-- Takes the next due row for sending. SKIP LOCKED: two drainers at once
-- each take a different row, never the same one.
UPDATE email_outbox SET state = 'sending', claimed_at = sqlc.arg(now)::timestamptz, attempts = attempts + 1
WHERE id = (
    SELECT o.id FROM email_outbox o
    WHERE o.state = 'pending' AND o.next_at <= sqlc.arg(now)::timestamptz
    ORDER BY o.next_at, o.id
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
RETURNING id, key, kind, to_addr, subject, html, body_text, attempts;

-- name: MarkEmailOutboxSent :exec
UPDATE email_outbox SET state = 'sent', sent_at = sqlc.arg(now)::timestamptz, last_error = ''
WHERE id = sqlc.arg(id) AND state = 'sending';

-- name: RetryEmailOutbox :exec
UPDATE email_outbox SET state = 'pending', next_at = sqlc.arg(next_at)::timestamptz, last_error = sqlc.arg(last_error)
WHERE id = sqlc.arg(id) AND state = 'sending';

-- name: FailEmailOutbox :exec
UPDATE email_outbox SET state = 'failed', last_error = sqlc.arg(last_error)
WHERE id = sqlc.arg(id) AND state = 'sending';

-- name: RequeueStuckEmailOutbox :execrows
-- Rows a server claimed and never finished (it died mid-send) go back to
-- pending, to be sent again under the same idempotency key.
UPDATE email_outbox SET state = 'pending', next_at = sqlc.arg(now)::timestamptz, last_error = 'interrupted while sending'
WHERE state = 'sending' AND claimed_at < sqlc.arg(cutoff)::timestamptz AND attempts < sqlc.arg(max_attempts)::integer;

-- name: FailStuckEmailOutbox :execrows
-- Rows left mid-send that have used every attempt.
UPDATE email_outbox SET state = 'failed', last_error = 'interrupted while sending'
WHERE state = 'sending' AND claimed_at < sqlc.arg(cutoff)::timestamptz AND attempts >= sqlc.arg(max_attempts)::integer;

-- name: ScrubEmailOutbox :execrows
-- Clears the address and bodies of finished rows created before before,
-- keeping the key so the notice is never queued again.
UPDATE email_outbox SET to_addr = '', subject = '', html = '', body_text = '', scrubbed = true
WHERE state IN ('sent', 'failed') AND NOT scrubbed AND created_at < sqlc.arg(before)::timestamptz;

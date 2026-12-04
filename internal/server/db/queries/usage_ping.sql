-- The usage ping's schedule (migration 00015_usage_ping.sql). now is the
-- caller's clock.

-- name: SeedUsagePing :exec
-- The first ping time, when there is none yet.
INSERT INTO usage_ping (id, next_at) VALUES (true, sqlc.arg(next_at)::timestamptz)
ON CONFLICT (id) DO NOTHING;

-- name: ClaimUsagePing :execrows
-- Takes the ping that is due, moving next_at on to next. SKIP LOCKED: of
-- two servers at once, one takes it and the other finds nothing due.
UPDATE usage_ping SET next_at = sqlc.arg(next)::timestamptz
WHERE id = (
    SELECT p.id FROM usage_ping p
    WHERE p.next_at <= sqlc.arg(now)::timestamptz
    FOR UPDATE SKIP LOCKED
);

-- Admin activity queries back adminstate.Activity: operator-facing usage
-- aggregates for the admin overview. Timestamps in users, devices and
-- identities are RFC3339 UTC strings, so lexicographic comparison orders
-- them chronologically and a plain >= against a cutoff string is a time
-- comparison. A device never seen or a method never used carries an empty
-- timestamp, which sorts before any real cutoff and is excluded.

-- CountActiveUsersSince counts the users seen since the cutoff: a device's
-- last call, a sign-in method's last use, or a session's sign-in (authed_at
-- is unix seconds, so the cutoff is cast for it). The admin users list
-- judges Last seen, Active and Dormant the same way.
-- name: CountActiveUsersSince :one
SELECT COUNT(*) FROM (
    SELECT user_ulid FROM devices WHERE last_seen_at >= sqlc.arg(since)::text
    UNION
    SELECT user_ulid FROM identities WHERE last_used_at >= sqlc.arg(since)::text
    UNION
    SELECT user_ulid FROM sessions
    WHERE authed_at > 0 AND authed_at >= EXTRACT(EPOCH FROM sqlc.arg(since)::text::timestamptz)
) AS active;

-- name: CountUsersCreatedSince :one
SELECT COUNT(*) FROM users WHERE created_at >= $1;

-- SumSyncOpsForMonth totals git sync ops across every namespace for one
-- month bucket. COALESCE, not sql.ErrNoRows: SUM over no rows is one NULL
-- row, so a server with no syncs this month reads as 0.
-- name: SumSyncOpsForMonth :one
SELECT COALESCE(SUM(ops), 0)::bigint AS ops
FROM sync_usage WHERE month = $1;

-- TopSyncNamespacesForMonth lists the heaviest namespaces for one month
-- bucket, busiest first; namespace breaks ties so the order is stable.
-- LIMIT is a parameter so the caller chooses the cut.
-- name: TopSyncNamespacesForMonth :many
SELECT namespace, SUM(ops)::bigint AS ops
FROM sync_usage
WHERE month = sqlc.arg(month)
GROUP BY namespace
ORDER BY ops DESC, namespace ASC
LIMIT sqlc.arg('limit')::bigint;

-- ServerCounts is the admin status's table sizes in one read, counted
-- rather than listed (docs/design/2026-10-24-storage-performance.md, the
-- retake's fix 2).
-- name: ServerCounts :one
SELECT
    (SELECT COUNT(*) FROM repos) AS repos,
    (SELECT COUNT(*) FROM users) AS users,
    (SELECT COUNT(*) FROM users WHERE is_admin = TRUE) AS admins,
    (SELECT COUNT(*) FROM sessions) AS sessions;

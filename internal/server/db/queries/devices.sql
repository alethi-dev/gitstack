-- name: GetDeviceByULID :one
SELECT * FROM devices WHERE ulid = $1;

-- name: GetDeviceByTokenHash :one
SELECT * FROM devices WHERE token_hash != '' AND token_hash = $1;

-- name: ListDevicesByUser :many
SELECT * FROM devices WHERE user_ulid = $1 ORDER BY created_at;

-- ListUserDeviceStats returns per-user device aggregates for the admin user
-- listing: how many devices each user has, the most recent last_seen_at
-- across them (empty string when no device has ever been seen), and the gs
-- version of the most recently seen device that reported one (empty string
-- when none has). One grouped scan instead of a query per user.
-- name: ListUserDeviceStats :many
SELECT user_ulid,
       COUNT(*) AS device_count,
       COALESCE(MAX(last_seen_at), '')::text AS last_seen_at,
       COALESCE((
           SELECT v.last_client_version FROM devices v
           WHERE v.user_ulid = devices.user_ulid AND v.last_client_version != ''
           ORDER BY v.last_seen_at DESC LIMIT 1
       ), '')::text AS gs_version
FROM devices GROUP BY user_ulid;

-- GetUserClientVersion returns the gs version of the user's most recently
-- seen device that reported one. No row when none has.
-- name: GetUserClientVersion :one
SELECT last_client_version FROM devices
WHERE user_ulid = $1 AND last_client_version != ''
ORDER BY last_seen_at DESC LIMIT 1;

-- name: InsertDevice :exec
INSERT INTO devices (ulid, user_ulid, name, token_hash, created_at, last_seen_at, last_seen_ip, agent)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: TouchDevice :execrows
UPDATE devices SET last_seen_at = $1, last_seen_ip = $2 WHERE ulid = $3;

-- name: SetDeviceClientVersion :execrows
UPDATE devices SET last_client_version = $1 WHERE ulid = $2;

-- name: DeleteDevice :execrows
DELETE FROM devices WHERE ulid = $1;


-- CountClientVersionsSince counts the devices seen since a cutoff (RFC3339
-- UTC text, as last_seen_at is) by the gs version each last reported, for
-- the usage ping. A device that never reported one is left out.
-- name: CountClientVersionsSince :many
SELECT last_client_version AS version, COUNT(*)::bigint AS devices
FROM devices
WHERE last_seen_at >= $1 AND last_client_version != ''
GROUP BY last_client_version
ORDER BY devices DESC, version;

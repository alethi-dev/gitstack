-- Recovery login links (migration 00004).

-- name: InsertLoginLink :exec
INSERT INTO login_links (token_hash, user_ulid, admin, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5);

-- DeleteUnusedLoginLinksByUser drops a user's links that were never used,
-- so a new link replaces the one before it.
-- name: DeleteUnusedLoginLinksByUser :execrows
DELETE FROM login_links WHERE user_ulid = $1 AND used_at = '';

-- DeleteExpiredLoginLinks drops every link past its expiry, used or not:
-- the audit log keeps the record of each.
-- name: DeleteExpiredLoginLinks :execrows
DELETE FROM login_links WHERE expires_at <= $1;

-- ConsumeLoginLink uses a link in one statement: it matches only a link
-- that is unused and unexpired, and marks it used. No row means the token
-- is unknown, used or expired, which the caller answers alike.
-- name: ConsumeLoginLink :one
UPDATE login_links SET used_at = sqlc.arg(used_at)
WHERE token_hash = sqlc.arg(token_hash) AND used_at = '' AND expires_at > sqlc.arg(now)
RETURNING user_ulid, admin;

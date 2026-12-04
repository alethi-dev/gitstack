-- name: ListSessions :many
SELECT * FROM sessions;

-- name: GetSession :one
SELECT * FROM sessions WHERE id = $1;

-- name: ListSessionsByUser :many
SELECT * FROM sessions WHERE user_ulid = $1;

-- name: UpsertSession :exec
INSERT INTO sessions (id, user_ulid, csrf_token, expires_at, authed_at, restricted)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET
    user_ulid = excluded.user_ulid,
    csrf_token = excluded.csrf_token,
    expires_at = excluded.expires_at,
    authed_at = excluded.authed_at,
    restricted = excluded.restricted;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE id = $1;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at <= $1;

-- name: DeleteSessionsByUser :execrows
DELETE FROM sessions WHERE user_ulid = $1;

-- name: DeleteSessionsByUserExcept :execrows
-- Every session of the user but the one kept: the revocation when a sign-in
-- method is removed or a recovery completes, which keeps the session that
-- did it.
DELETE FROM sessions WHERE user_ulid = $1 AND id <> $2;

-- name: RenewSession :one
-- An UPDATE, never an upsert: a renewal racing a logout must not bring
-- back the row the logout just deleted. It never moves the expiry back, so
-- a server whose clock or copy is behind cannot undo another server's
-- renewal. It returns the expiry the row has now.
UPDATE sessions SET expires_at = GREATEST(expires_at, sqlc.arg(expires_at)::bigint)
WHERE id = sqlc.arg(id) RETURNING expires_at;

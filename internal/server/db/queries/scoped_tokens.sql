-- name: InsertScopedToken :exec
INSERT INTO scoped_tokens (id, user_ulid, repo_id, name, hash, scopes, branches, expires_at, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetScopedTokenByHash :one
SELECT * FROM scoped_tokens WHERE hash = $1;

-- name: GetScopedToken :one
SELECT * FROM scoped_tokens WHERE id = $1;

-- name: ListScopedTokensByUser :many
SELECT * FROM scoped_tokens WHERE user_ulid = $1 ORDER BY created_at ASC, id ASC;

-- name: ListScopedTokensByRepo :many
SELECT * FROM scoped_tokens WHERE repo_id = $1 ORDER BY created_at ASC, id ASC;

-- name: DeleteScopedToken :execrows
DELETE FROM scoped_tokens WHERE id = $1;

-- name: TouchScopedToken :execrows
UPDATE scoped_tokens SET last_used_at = $2, last_used_ip = $3 WHERE id = $1;

-- name: DeleteScopedTokensByUser :execrows
DELETE FROM scoped_tokens WHERE user_ulid = $1;

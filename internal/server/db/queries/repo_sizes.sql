-- name: UpsertRepoSize :exec
-- Records a reported size; the latest report wins.
INSERT INTO repo_sizes (namespace, name, bytes, measured_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (namespace, name) DO UPDATE SET
    bytes = excluded.bytes, measured_at = excluded.measured_at;

-- name: DeleteRepoSize :exec
DELETE FROM repo_sizes WHERE namespace = $1 AND name = $2;

-- name: GetRepoSize :one
SELECT bytes FROM repo_sizes WHERE namespace = $1 AND name = $2;

-- name: ListRepoSizesByNamespace :many
SELECT name, bytes FROM repo_sizes WHERE namespace = $1;

-- name: ListReposWithoutSize :many
-- Registered repos the git side has never reported, for the startup
-- backfill.
SELECT r.id, r.namespace, r.name FROM repos r
LEFT JOIN repo_sizes s ON s.namespace = r.namespace AND s.name = r.name
WHERE s.name IS NULL
ORDER BY r.namespace, r.name;

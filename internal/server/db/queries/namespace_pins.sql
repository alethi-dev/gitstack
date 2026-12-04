-- name: ListNamespacePins :many
-- A namespace's pinned repo ids, in pin order.
SELECT repo_id FROM namespace_pins
WHERE namespace = $1
ORDER BY position ASC;

-- name: DeleteNamespacePins :exec
DELETE FROM namespace_pins WHERE namespace = $1;

-- name: InsertNamespacePin :exec
INSERT INTO namespace_pins (namespace, position, repo_id, created_at)
VALUES ($1, $2, $3, $4);

-- name: GetStackAutomerge :one
SELECT enabled FROM stack_automerge
WHERE namespace = $1 AND name = $2 AND branch = $3;

-- name: GetStackAutomergeState :one
SELECT enabled, expected_tips, disarm FROM stack_automerge
WHERE namespace = $1 AND name = $2 AND branch = $3;

-- name: UpsertStackAutomerge :exec
INSERT INTO stack_automerge (
    namespace, name, branch, enabled, created_at, updated_at, expected_tips, disarm
) VALUES ($1, $2, $3, $4, $5, $6, $7, '')
ON CONFLICT (namespace, name, branch) DO UPDATE SET
    enabled = excluded.enabled,
    updated_at = excluded.updated_at,
    expected_tips = excluded.expected_tips,
    disarm = '';

-- name: DisarmStackAutomerge :execrows
-- Turns a pinned automerge off only while it is still on with the pin
-- the caller compared, so a re-arm in between is never undone.
UPDATE stack_automerge
SET enabled = 0, disarm = $1, updated_at = $2
WHERE namespace = $3 AND name = $4 AND branch = $5 AND enabled = 1 AND expected_tips = $6 AND expected_tips <> '';

-- name: ListEnabledStackAutomergeBranches :many
SELECT branch FROM stack_automerge
WHERE namespace = $1 AND name = $2 AND enabled = 1
ORDER BY branch ASC;

-- name: ListAllEnabledStackAutomerge :many
SELECT namespace, name, branch FROM stack_automerge
WHERE enabled = 1
ORDER BY namespace ASC, name ASC, branch ASC;

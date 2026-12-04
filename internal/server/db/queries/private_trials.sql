-- name: StartPrivateTrial :one
-- The namespace's trial start, written as $2 when it has none. The no-op
-- update makes RETURNING answer for a row that was already there.
INSERT INTO private_trials (namespace, started_at) VALUES ($1, $2)
ON CONFLICT (namespace) DO UPDATE SET namespace = excluded.namespace
RETURNING started_at;

-- name: GetPrivateTrial :one
SELECT started_at FROM private_trials WHERE namespace = $1;

-- name: DeletePrivateTrial :exec
-- Called on user and org deletion, like DeleteAccountPlan: the next
-- claimant of a freed handle starts a trial of their own.
DELETE FROM private_trials WHERE namespace = $1;

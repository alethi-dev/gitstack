-- name: InsertCIRequest :one
-- Queues one request, or returns the one already queued for the same
-- integration, event, ref and commit (inserted is false then).
WITH ins AS (
    INSERT INTO ci_build_requests (id, repo_id, integration_id, event, ref, sha, review_id, stack,
                             state, attempt, next_at, expires_at, created_at, updated_at)
    VALUES (sqlc.arg(id), sqlc.arg(repo_id), sqlc.arg(integration_id), sqlc.arg(event), sqlc.arg(ref), sqlc.arg(sha),
            sqlc.arg(review_id), sqlc.arg(stack), 'pending', 0, sqlc.arg(next_at), sqlc.arg(expires_at), sqlc.arg(now), sqlc.arg(now))
    ON CONFLICT (integration_id, event, ref, sha) DO NOTHING
    RETURNING *
)
SELECT ins.*, true AS inserted FROM ins
UNION ALL
SELECT c.*, false AS inserted FROM ci_build_requests c
WHERE c.integration_id = sqlc.arg(integration_id) AND c.event = sqlc.arg(event) AND c.ref = sqlc.arg(ref) AND c.sha = sqlc.arg(sha)
  AND NOT EXISTS (SELECT 1 FROM ins);

-- name: ClaimCIRequests :many
-- Claims up to max_rows due requests for this server, moving their
-- next_at to lease_until so no other server sends them meanwhile; a
-- server that dies mid-delivery leaves them due again when the lease
-- ends.
UPDATE ci_build_requests SET next_at = sqlc.arg(lease_until), attempt = attempt + 1, updated_at = sqlc.arg(now)
WHERE id IN (
    SELECT id FROM ci_build_requests
    WHERE state = 'pending' AND next_at <= sqlc.arg(now)
    ORDER BY next_at
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: ClaimCIRequest :one
-- Claims one request by id when it is still pending, for the land's
-- inline delivery.
UPDATE ci_build_requests SET next_at = sqlc.arg(lease_until), attempt = attempt + 1, updated_at = sqlc.arg(now)
WHERE id = (SELECT id FROM ci_build_requests WHERE ci_build_requests.id = sqlc.arg(id) AND state = 'pending' FOR UPDATE SKIP LOCKED)
RETURNING *;

-- name: FinishCIRequest :exec
UPDATE ci_build_requests SET state = 'done', external_id = sqlc.arg(external_id), url = sqlc.arg(url),
    last_error = '', updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: RetryCIRequest :exec
-- A failed delivery: due again at next_at, or failed for good (state
-- failed) once next_at passes expires_at or the failure is final.
UPDATE ci_build_requests SET
    state = CASE WHEN sqlc.arg(final)::boolean OR sqlc.arg(next_at)::timestamptz > expires_at THEN 'failed' ELSE 'pending' END,
    next_at = sqlc.arg(next_at), last_error = sqlc.arg(last_error), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: GetCIRequest :one
SELECT * FROM ci_build_requests WHERE id = $1;

-- name: ListCIRequestsForRepo :many
-- A repo's newest requests, for the settings page and operators.
SELECT * FROM ci_build_requests WHERE repo_id = $1 ORDER BY created_at DESC LIMIT $2;

-- name: CIRequestSentForCommit :one
-- Whether the integration was sent (or was being sent) a build request or
-- a check request for the commit: a delivered request, or one tried at
-- least once.
SELECT EXISTS (
    SELECT 1 FROM ci_build_requests b
    WHERE b.integration_id = sqlc.arg(integration_id)::text AND b.sha = sqlc.arg(sha)::text
      AND (b.state = 'done' OR b.attempt > 0)
    UNION ALL
    SELECT 1 FROM check_requests c
    WHERE c.integration_id = sqlc.arg(integration_id)::text AND c.sha = sqlc.arg(sha)::text
      AND (c.state = 'sent' OR c.attempt > 0)
) AS sent;

-- name: ListCIRequestsForCommit :many
-- An integration's requests for one commit, newest first: the builds a
-- cancel may stop.
SELECT * FROM ci_build_requests WHERE integration_id = sqlc.arg(integration_id) AND sha = sqlc.arg(sha)
ORDER BY created_at DESC LIMIT 100;

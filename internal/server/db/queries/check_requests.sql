-- name: InsertCheckRequest :one
-- Queues one check request: one builder, one target, the checks wanted.
INSERT INTO check_requests (id, repo_id, integration_id, target, ref, before_sha, sha, base_sha, review_id, stack,
                            checks_json, deadline, delivery, state, attempt, next_at, expires_at, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id), sqlc.arg(integration_id), sqlc.arg(target), sqlc.arg(ref), sqlc.arg(before_sha),
        sqlc.arg(sha), sqlc.arg(base_sha), sqlc.arg(review_id), sqlc.arg(stack), sqlc.arg(checks_json), sqlc.arg(deadline),
        sqlc.arg(delivery), 'pending', 0, sqlc.arg(next_at), sqlc.arg(expires_at), sqlc.arg(now), sqlc.arg(now))
RETURNING *;

-- name: GetCheckRequest :one
SELECT * FROM check_requests WHERE id = $1;

-- name: ClaimCheckRequests :many
-- Claims up to max_rows due sends for this server, moving next_at to
-- lease_until so no other server sends them meanwhile.
UPDATE check_requests SET next_at = sqlc.arg(lease_until), attempt = attempt + 1, updated_at = sqlc.arg(now)
WHERE id IN (
    SELECT id FROM check_requests
    WHERE state = 'pending' AND next_at <= sqlc.arg(now)
    ORDER BY next_at
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: ClaimCheckRequest :one
-- Claims one send by id when it is still pending, for a caller that sends
-- it at once.
UPDATE check_requests SET next_at = sqlc.arg(lease_until), attempt = attempt + 1, updated_at = sqlc.arg(now)
WHERE id = (SELECT id FROM check_requests WHERE check_requests.id = sqlc.arg(id) AND state = 'pending' FOR UPDATE SKIP LOCKED)
RETURNING *;

-- name: FinishCheckRequest :exec
-- A delivered send. A request cancelled while it was being sent is sent
-- now, so its cancel is queued (cancel_delivery is the cancel's id).
UPDATE check_requests SET
    cancel_state = CASE WHEN state = 'cancelled' THEN 'pending' ELSE cancel_state END,
    cancel_delivery = CASE WHEN state = 'cancelled' THEN sqlc.arg(cancel_delivery) ELSE cancel_delivery END,
    cancel_next_at = CASE WHEN state = 'cancelled' THEN sqlc.arg(now) ELSE cancel_next_at END,
    state = 'sent', external_id = sqlc.arg(external_id), url = sqlc.arg(url), last_error = '', updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: RetryCheckRequest :exec
-- A failed send: due again at next_at, or failed for good once next_at
-- passes expires_at or the failure is final. A request cancelled
-- meanwhile stays cancelled.
UPDATE check_requests SET
    state = CASE WHEN state = 'cancelled' THEN 'cancelled'
                 WHEN sqlc.arg(final)::boolean OR sqlc.arg(next_at)::timestamptz > expires_at THEN 'failed'
                 ELSE 'pending' END,
    next_at = sqlc.arg(next_at), last_error = sqlc.arg(last_error), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: CancelCheckRequest :one
-- Cancels a request: one never sent is dropped (state cancelled), one
-- sent gets its cancel queued (cancel_state pending). Anything else
-- (failed, cancelled before) is left as it is. Every right-hand side reads
-- the row as it was.
UPDATE check_requests SET
    state = CASE WHEN state = 'pending' THEN 'cancelled' ELSE state END,
    cancel_state = CASE WHEN state = 'sent' AND cancel_state = '' THEN 'pending' ELSE cancel_state END,
    cancel_delivery = CASE WHEN state = 'sent' AND cancel_state = '' THEN sqlc.arg(cancel_delivery) ELSE cancel_delivery END,
    cancel_next_at = CASE WHEN state = 'sent' AND cancel_state = '' THEN sqlc.arg(now) ELSE cancel_next_at END,
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: ClaimCheckCancels :many
-- Claims up to max_rows due cancels for this server under a lease.
UPDATE check_requests SET cancel_next_at = sqlc.arg(lease_until), cancel_attempt = cancel_attempt + 1, updated_at = sqlc.arg(now)
WHERE id IN (
    SELECT id FROM check_requests
    WHERE cancel_state = 'pending' AND cancel_next_at <= sqlc.arg(now)
    ORDER BY cancel_next_at
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: FinishCheckCancel :exec
UPDATE check_requests SET cancel_state = 'sent', cancel_error = '', updated_at = sqlc.arg(now) WHERE id = sqlc.arg(id);

-- name: RetryCheckCancel :exec
-- A failed cancel: due again at next_at, or failed for good when final.
UPDATE check_requests SET
    cancel_state = CASE WHEN sqlc.arg(final)::boolean THEN 'failed' ELSE 'pending' END,
    cancel_next_at = sqlc.arg(next_at), cancel_error = sqlc.arg(last_error), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: ListCheckRequestsForCommit :many
-- An integration's check requests for one commit, newest first.
SELECT * FROM check_requests WHERE integration_id = sqlc.arg(integration_id) AND sha = sqlc.arg(sha)
ORDER BY created_at DESC, id DESC LIMIT 100;

-- name: ListCheckRequestsForReview :many
-- A review's per-review check requests, newest first.
SELECT * FROM check_requests WHERE repo_id = sqlc.arg(repo_id) AND review_id = sqlc.arg(review_id) AND target = 'review'
ORDER BY created_at DESC, id DESC LIMIT sqlc.arg(max_rows);

-- name: ListCheckRequestsForTarget :many
-- The requests of one builder for one target, newest first; an empty
-- ref matches any.
SELECT * FROM check_requests
WHERE integration_id = sqlc.arg(integration_id) AND target = sqlc.arg(target) AND sha = sqlc.arg(sha)
  AND review_id = sqlc.arg(review_id) AND (sqlc.arg(ref)::text = '' OR ref = sqlc.arg(ref)::text)
ORDER BY created_at DESC, id DESC LIMIT 20;

-- name: ListCheckRequestsPastDeadline :many
-- Requests whose deadline passed that the deadline job has not marked,
-- oldest first.
SELECT * FROM check_requests WHERE expired_at IS NULL AND deadline <= sqlc.arg(now)
ORDER BY deadline LIMIT sqlc.arg(max_rows);

-- name: MarkCheckRequestExpired :exec
UPDATE check_requests SET expired_at = sqlc.arg(now), updated_at = sqlc.arg(now) WHERE id = sqlc.arg(id);

-- name: LastCIDelivery :many
-- A CI integration's newest tried check request: whether it was sent, its
-- last error and when.
SELECT state, last_error, updated_at FROM check_requests
WHERE integration_id = sqlc.arg(integration_id)::text AND attempt > 0
ORDER BY updated_at DESC LIMIT 1;

-- name: CheckRequestSentForCommit :one
-- Whether the integration was sent (or was being sent) a check request
-- for the commit: a delivered request, or one tried at least once.
SELECT EXISTS (
    SELECT 1 FROM check_requests
    WHERE integration_id = sqlc.arg(integration_id)::text AND sha = sqlc.arg(sha)::text
      AND (state = 'sent' OR attempt > 0)
) AS sent;

-- name: ListCheckRequestsForRepoCommit :many
-- Every builder's check requests for one commit of a repo, any target,
-- newest first: what gs checks shows.
SELECT * FROM check_requests WHERE repo_id = sqlc.arg(repo_id) AND sha = sqlc.arg(sha)
ORDER BY created_at DESC, id DESC LIMIT 100;

-- name: ListOpenPushCheckRequests :many
-- A ref's push requests that are not cancelled, failed or past their
-- deadline, newest first: what a newer push of the ref may cancel.
SELECT * FROM check_requests
WHERE repo_id = sqlc.arg(repo_id) AND target = 'push' AND ref = sqlc.arg(ref)
  AND state IN ('pending', 'sent') AND cancel_state = '' AND expired_at IS NULL
ORDER BY created_at DESC, id DESC LIMIT 100;

-- name: ListCheckRequestsForStack :many
-- A stack's batch and per-review check requests that were not cancelled,
-- every builder's, newest first: what the check planner compares with
-- what policy.star wants.
SELECT * FROM check_requests
WHERE repo_id = sqlc.arg(repo_id) AND stack = sqlc.arg(stack) AND target IN ('batch', 'review')
  AND state <> 'cancelled' AND cancel_state = ''
ORDER BY created_at DESC, id DESC LIMIT sqlc.arg(max_rows);

-- name: LockCheckStack :exec
-- Takes the planner's lock on one stack until the transaction ends: an
-- advisory lock on the stack's key, so the check planner on every server
-- plans a stack one at a time.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(stack_key)::text, 0));

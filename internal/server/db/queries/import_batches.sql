-- name: CreateImportBatch :exec
INSERT INTO import_batches (id, owner_ulid, created_at) VALUES ($1, $2, $3);

-- name: CreateImportBatchItem :exec
INSERT INTO import_batch_items (
    id, batch_id, kind, namespace, github_owner, github_repo,
    owner_avatar_url, owner_github_id, installation_id, size_bytes, status, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'queued', $11);

-- name: GetImportBatch :one
SELECT * FROM import_batches WHERE id = $1;

-- name: ListImportBatchesForOwner :many
SELECT * FROM import_batches WHERE owner_ulid = sqlc.arg(owner_ulid)
ORDER BY created_at DESC, id DESC LIMIT sqlc.arg('limit')::bigint;

-- name: ListImportBatchItems :many
SELECT * FROM import_batch_items WHERE batch_id = $1 ORDER BY id;

-- ClaimImportBatchItem marks the next runnable item running and returns it:
-- queued, past its not_before, and not a repo whose org item in the same
-- batch has yet to finish. Org items go first, then items in creation order.
-- The outer WHERE checks the status again: under concurrent writers a claim
-- that lost the race to the same row must update nothing.
-- name: ClaimImportBatchItem :one
UPDATE import_batch_items
SET status = 'running', attempts = attempts + 1,
    started_at = sqlc.arg(now), not_before = ''
WHERE import_batch_items.id = (
    SELECT i.id FROM import_batch_items AS i
    WHERE i.status = 'queued' AND i.not_before <= sqlc.arg(now)
      AND NOT EXISTS (
        SELECT 1 FROM import_batch_items AS o
        WHERE o.batch_id = i.batch_id AND o.kind = 'org'
          AND o.namespace = i.namespace AND o.id != i.id
          AND o.status IN ('queued', 'running'))
    ORDER BY CASE i.kind WHEN 'org' THEN 0 ELSE 1 END, i.id
    LIMIT 1)
  AND import_batch_items.status = 'queued'
RETURNING *;

-- FinishImportBatchItem records a running item's outcome. A repo that
-- imported queues its backfill in the same write.
-- name: FinishImportBatchItem :execrows
UPDATE import_batch_items
SET status = sqlc.arg(status), error_code = sqlc.arg(error_code),
    error_message = sqlc.arg(error_message),
    result_namespace = sqlc.arg(result_namespace), result_name = sqlc.arg(result_name),
    backfill = sqlc.arg(backfill), finished_at = sqlc.arg(finished_at)
WHERE id = sqlc.arg(id) AND status = 'running';

-- RequeueImportBatchItem puts a running item back in the queue until
-- not_before, keeping the refusal that held it so the page can say why.
-- name: RequeueImportBatchItem :execrows
UPDATE import_batch_items
SET status = 'queued', not_before = sqlc.arg(not_before),
    error_code = sqlc.arg(error_code), error_message = sqlc.arg(error_message)
WHERE id = sqlc.arg(id) AND status = 'running';

-- FailWaitingImportBatchItems fails the queued repo items an org item's
-- failure leaves with nowhere to land.
-- name: FailWaitingImportBatchItems :execrows
UPDATE import_batch_items
SET status = 'failed', error_code = sqlc.arg(error_code),
    error_message = sqlc.arg(error_message), finished_at = sqlc.arg(finished_at)
WHERE batch_id = sqlc.arg(batch_id) AND namespace = sqlc.arg(namespace)
  AND kind = 'repo' AND status = 'queued';

-- ResetRunningImportBatchItems requeues the items a stopped process left
-- running, and the backfills it left running.
-- name: ResetRunningImportBatchItems :execrows
UPDATE import_batch_items SET status = 'queued', not_before = ''
WHERE status = 'running';

-- name: ResetRunningImportBackfills :execrows
UPDATE import_batch_items SET backfill = 'queued' WHERE backfill = 'running';

-- name: CancelQueuedImportBatchItem :execrows
UPDATE import_batch_items
SET status = 'canceled', finished_at = sqlc.arg(finished_at)
WHERE id = sqlc.arg(id) AND batch_id = sqlc.arg(batch_id) AND status = 'queued';

-- name: CancelQueuedImportBatchItems :execrows
UPDATE import_batch_items
SET status = 'canceled', finished_at = sqlc.arg(finished_at)
WHERE batch_id = sqlc.arg(batch_id) AND status = 'queued';

-- RetryImportBatchItem requeues a failed or canceled item from scratch.
-- name: RetryImportBatchItem :execrows
UPDATE import_batch_items
SET status = 'queued', attempts = 0, error_code = '', error_message = '',
    not_before = '', started_at = '', finished_at = ''
WHERE id = sqlc.arg(id) AND batch_id = sqlc.arg(batch_id)
  AND status IN ('failed', 'canceled');

-- name: RetryFailedImportBatchItems :execrows
UPDATE import_batch_items
SET status = 'queued', attempts = 0, error_code = '', error_message = '',
    not_before = '', started_at = '', finished_at = ''
WHERE batch_id = sqlc.arg(batch_id) AND status = 'failed';

-- ClaimImportBackfill marks the longest-waiting queued backfill running. The
-- outer WHERE checks the state again, as ClaimImportBatchItem does.
-- name: ClaimImportBackfill :one
UPDATE import_batch_items SET backfill = 'running'
WHERE import_batch_items.id = (
    SELECT i.id FROM import_batch_items AS i
    WHERE i.backfill = 'queued'
    ORDER BY i.finished_at, i.id LIMIT 1)
  AND import_batch_items.backfill = 'queued'
RETURNING *;

-- name: SetImportBackfill :exec
UPDATE import_batch_items SET backfill = $1 WHERE id = $2;

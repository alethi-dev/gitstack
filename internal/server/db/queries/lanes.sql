-- name: AddAccountDailyUsage :exec
-- Upsert-add, inside the database, so concurrent writers never lose a count.
INSERT INTO account_daily_usage (user_ulid, day, kind, n)
VALUES ($1, $2, $3, $4)
ON CONFLICT (user_ulid, day, kind) DO UPDATE SET n = account_daily_usage.n + excluded.n;

-- name: GetAccountDailyUsage :one
SELECT COALESCE(SUM(n), 0)::bigint AS n
FROM account_daily_usage WHERE user_ulid = $1 AND day = $2 AND kind = $3;

-- name: DeleteAccountDailyUsageForUser :exec
DELETE FROM account_daily_usage WHERE user_ulid = $1;

-- name: UpsertRepoBlock :exec
INSERT INTO repo_blocks (namespace, name, user_ulid, created_at, created_by)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (namespace, name, user_ulid) DO NOTHING;

-- name: DeleteRepoBlock :execrows
DELETE FROM repo_blocks WHERE namespace = $1 AND name = $2 AND user_ulid = $3;

-- name: IsRepoBlocked :one
SELECT COUNT(*) FROM repo_blocks WHERE namespace = $1 AND name = $2 AND user_ulid = $3;

-- name: ListRepoBlocks :many
SELECT user_ulid, created_at, created_by FROM repo_blocks
WHERE namespace = $1 AND name = $2 ORDER BY created_at, user_ulid;

-- name: DeleteRepoBlocksForUser :exec
DELETE FROM repo_blocks WHERE user_ulid = $1;

-- name: UpsertHiddenComment :exec
INSERT INTO hidden_comments (namespace, name, comment_id, created_at, created_by)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (namespace, name, comment_id) DO NOTHING;

-- name: DeleteHiddenComment :execrows
DELETE FROM hidden_comments WHERE namespace = $1 AND name = $2 AND comment_id = $3;

-- name: ListHiddenCommentsAndBlocks :many
-- A repo's hidden comments (kind comment) and blocked users (kind author)
-- in one read.
SELECT 'comment'::text AS kind, comment_id AS id FROM hidden_comments
WHERE hidden_comments.namespace = sqlc.arg(namespace) AND hidden_comments.name = sqlc.arg(name)
UNION ALL
SELECT 'author'::text AS kind, user_ulid AS id FROM repo_blocks
WHERE repo_blocks.namespace = sqlc.arg(namespace) AND repo_blocks.name = sqlc.arg(name);

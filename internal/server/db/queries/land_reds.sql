-- name: GetLandRed :one
SELECT namespace, name, top_sha, state, version, revert_branch, data, created_at, updated_at
FROM land_reds
WHERE namespace = $1 AND name = $2 AND top_sha = $3;

-- name: InsertLandRed :execrows
INSERT INTO land_reds (namespace, name, top_sha, state, version, revert_branch, data, created_at, updated_at)
VALUES ($1, $2, $3, $4, 1, $5, $6, $7, $8)
ON CONFLICT (namespace, name, top_sha) DO NOTHING;

-- name: UpdateLandRed :execrows
UPDATE land_reds
SET state = $1, version = version + 1, revert_branch = $2, data = $3, updated_at = $4
WHERE namespace = $5 AND name = $6 AND top_sha = $7 AND version = $8;

-- name: ListOpenLandReds :many
SELECT namespace, name, top_sha, state, version, revert_branch, data, created_at, updated_at
FROM land_reds
WHERE state IN ('retrying', 'searching', 'reverting')
ORDER BY namespace ASC, name ASC, created_at ASC;

-- name: ListOpenLandRedsForRepo :many
SELECT namespace, name, top_sha, state, version, revert_branch, data, created_at, updated_at
FROM land_reds
WHERE namespace = $1 AND name = $2 AND state IN ('retrying', 'searching', 'reverting')
ORDER BY created_at ASC;

-- name: GetLandRedByRevertBranch :one
SELECT namespace, name, top_sha, state, version, revert_branch, data, created_at, updated_at
FROM land_reds
WHERE namespace = $1 AND name = $2 AND revert_branch = $3 AND revert_branch != '' AND state = 'reverting'
LIMIT 1;

-- name: UpsertRevertedReview :exec
INSERT INTO reverted_reviews (namespace, name, review_id, revert_review_id, base_branch, red_sha, checks, reverted_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (namespace, name, review_id) DO UPDATE SET
    revert_review_id = excluded.revert_review_id,
    base_branch = excluded.base_branch,
    red_sha = excluded.red_sha,
    checks = excluded.checks,
    reverted_at = excluded.reverted_at;

-- name: GetRevertedReview :one
SELECT namespace, name, review_id, revert_review_id, base_branch, red_sha, checks, reverted_at
FROM reverted_reviews
WHERE namespace = $1 AND name = $2 AND review_id = $3;

-- name: ClaimLandRedCommit :exec
INSERT INTO land_red_commits (namespace, name, sha, top_sha)
VALUES ($1, $2, $3, $4)
ON CONFLICT (namespace, name, sha) DO NOTHING;

-- name: CountLandRedCommit :one
SELECT COUNT(*) FROM land_red_commits
WHERE namespace = $1 AND name = $2 AND sha = $3;

-- name: ListRevertedByRevertReviews :many
SELECT review_id FROM reverted_reviews
WHERE namespace = sqlc.arg(namespace) AND name = sqlc.arg(name) AND revert_review_id = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(revert_review_ids)::json)))
ORDER BY review_id ASC;

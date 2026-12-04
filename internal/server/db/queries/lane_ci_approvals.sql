-- name: ApproveLaneCI :one
-- Records an approval of the tip, or approves a cancelled one again. A tip
-- already approved and not cancelled is left alone and returns no row.
INSERT INTO lane_ci_approvals (repo_id, review_id, tip_sha, approved_by, approved_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(review_id), sqlc.arg(tip_sha), sqlc.arg(approved_by), sqlc.arg(approved_at))
ON CONFLICT (repo_id, review_id, tip_sha) DO UPDATE SET
    approved_by = excluded.approved_by, approved_at = excluded.approved_at, cancelled_by = '', cancelled_at = NULL
WHERE lane_ci_approvals.cancelled_at IS NOT NULL
RETURNING *;

-- name: GetLaneCIApproval :one
SELECT * FROM lane_ci_approvals
WHERE repo_id = sqlc.arg(repo_id) AND review_id = sqlc.arg(review_id) AND tip_sha = sqlc.arg(tip_sha);

-- name: LatestLaneCIApproval :one
-- The review's newest approval, on any tip.
SELECT * FROM lane_ci_approvals
WHERE repo_id = sqlc.arg(repo_id) AND review_id = sqlc.arg(review_id)
ORDER BY approved_at DESC LIMIT 1;

-- name: CancelLaneCIApproval :execrows
-- Withdraws the tip's approval; a tip with none, or already cancelled,
-- changes nothing.
UPDATE lane_ci_approvals SET cancelled_by = sqlc.arg(cancelled_by), cancelled_at = sqlc.arg(cancelled_at)
WHERE repo_id = sqlc.arg(repo_id) AND review_id = sqlc.arg(review_id) AND tip_sha = sqlc.arg(tip_sha)
  AND cancelled_at IS NULL;

-- name: UpsertFindingDismissal :exec
-- Dismisses a finding's key on a review for one builder's check; a second
-- dismissal replaces who, why and when.
INSERT INTO finding_dismissals (repo_id, review_id, integration_id, check_name, finding_key, dismissed_by, agent,
                                reason, patchset, created_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(review_id), sqlc.arg(integration_id), sqlc.arg(check_name), sqlc.arg(finding_key),
        sqlc.arg(dismissed_by), sqlc.arg(agent), sqlc.arg(reason), sqlc.arg(patchset), sqlc.arg(created_at))
ON CONFLICT (repo_id, review_id, integration_id, check_name, finding_key) DO UPDATE SET
    dismissed_by = excluded.dismissed_by, agent = excluded.agent, reason = excluded.reason,
    patchset = excluded.patchset, created_at = excluded.created_at;

-- name: DeleteFindingDismissal :execrows
DELETE FROM finding_dismissals
WHERE repo_id = sqlc.arg(repo_id) AND review_id = sqlc.arg(review_id) AND integration_id = sqlc.arg(integration_id)
  AND check_name = sqlc.arg(check_name) AND finding_key = sqlc.arg(finding_key);

-- name: ListReviewFindingDismissals :many
SELECT * FROM finding_dismissals WHERE repo_id = sqlc.arg(repo_id) AND review_id = sqlc.arg(review_id)
ORDER BY integration_id ASC, check_name ASC, finding_key ASC;

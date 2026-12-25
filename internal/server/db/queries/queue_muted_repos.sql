-- name: ListQueueMutedRepos :many
-- The ids of the repos a person keeps out of their queue.
SELECT repo_id FROM queue_muted_repos
WHERE user_ulid = $1
ORDER BY repo_id ASC;

-- name: AddQueueMutedRepo :exec
INSERT INTO queue_muted_repos (user_ulid, repo_id)
VALUES ($1, $2)
ON CONFLICT (user_ulid, repo_id) DO NOTHING;

-- name: DeleteQueueMutedRepo :exec
DELETE FROM queue_muted_repos WHERE user_ulid = $1 AND repo_id = $2;

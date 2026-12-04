-- The commits whose author the server wrote (migration 00005).

-- InsertServerCommit records that the server wrote sha in repo_id authored
-- as user_ulid. A commit recorded already keeps its first row.
-- name: InsertServerCommit :exec
INSERT INTO server_commits (repo_id, sha, user_ulid)
VALUES ($1, $2, $3)
ON CONFLICT (repo_id, sha) DO NOTHING;

-- ListServerCommits is every commit the server wrote in one repo, for the
-- contribution chart's commit index.
-- name: ListServerCommits :many
SELECT sha, user_ulid FROM server_commits WHERE repo_id = $1;

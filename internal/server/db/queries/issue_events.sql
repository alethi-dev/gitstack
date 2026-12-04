-- An issue's history (issue_events). Comments here stay ASCII: sqlc
-- miscounts query offsets after a multibyte character.

-- name: InsertIssueEvent :exec
INSERT INTO issue_events (id, repo_id, integration_id, issue_key, actor_id, kind, data_json, created_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id), sqlc.arg(integration_id), sqlc.arg(issue_key),
        sqlc.arg(actor_id), sqlc.arg(kind), sqlc.arg(data_json), sqlc.arg(created_at));

-- name: ListIssueEvents :many
-- One issue's events, oldest first.
SELECT * FROM issue_events
WHERE integration_id = sqlc.arg(integration_id) AND issue_key = sqlc.arg(issue_key)
ORDER BY created_at ASC, id ASC;

-- name: EnsureRepoGitHubTracker :exec
-- The GitHub issue tracker of a repo linked to GitHub: added on the first
-- link, and turned back on by a later one (an unlink leaves it, broken,
-- with its links as history). It answers to "#" and holds no secrets.
INSERT INTO integrations (id, repo_id, kind, job, settings_json, secrets_sealed, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id), 'github', 'issues', '{"prefixes":"#"}', ''::bytea, sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (repo_id) WHERE kind = 'github' AND job = 'issues'
DO UPDATE SET status = 'active', status_detail = '', updated_at = sqlc.arg(now)
WHERE integrations.status <> 'active';

-- name: InsertIssueLink :execrows
-- One stack naming one issue; a link already there is left as it is.
INSERT INTO issue_links (repo_id, branch, integration_id, issue_key, created_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(branch), sqlc.arg(integration_id), sqlc.arg(issue_key), sqlc.arg(created_at))
ON CONFLICT (repo_id, branch, integration_id, issue_key) DO NOTHING;

-- name: DeleteOpenIssueLink :execrows
-- Drops a stack's link to one issue that its close has not reached, with
-- the closes it still owes (they cascade). A closed link is history and
-- stays.
DELETE FROM issue_links
WHERE repo_id = sqlc.arg(repo_id) AND branch = sqlc.arg(branch)
  AND integration_id = sqlc.arg(integration_id) AND issue_key = sqlc.arg(issue_key)
  AND closed_at = '';

-- name: ListRepoIssueLinks :many
-- Every link of a repo with its tracker's kind, oldest first.
SELECT l.repo_id, l.branch, l.integration_id, l.issue_key, l.created_at, l.closed_at, i.kind
FROM issue_links l JOIN integrations i ON i.id = l.integration_id
WHERE l.repo_id = $1
ORDER BY l.created_at ASC, l.branch ASC, l.issue_key ASC;

-- name: ListStackIssueLinks :many
-- The links of one stack its close has not reached yet.
SELECT * FROM issue_links
WHERE repo_id = sqlc.arg(repo_id) AND branch = sqlc.arg(branch) AND closed_at = ''
ORDER BY integration_id ASC, issue_key ASC;

-- name: MarkIssueLinkClosed :exec
UPDATE issue_links SET closed_at = sqlc.arg(closed_at)
WHERE repo_id = sqlc.arg(repo_id) AND branch = sqlc.arg(branch)
  AND integration_id = sqlc.arg(integration_id) AND issue_key = sqlc.arg(issue_key);

-- name: InsertIssueClose :execrows
-- Queues one call to a tracker about a link: op 'close' (one per link and
-- completion) or 'link' (one per link, empty completion). Nothing when the
-- link already has that call.
INSERT INTO issue_closes (id, repo_id, branch, integration_id, issue_key, op, completion, done_json,
                          state, attempt, next_at, expires_at, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id), sqlc.arg(branch), sqlc.arg(integration_id), sqlc.arg(issue_key),
        sqlc.arg(op), sqlc.arg(completion), sqlc.arg(done_json), 'pending', 0, sqlc.arg(now), sqlc.arg(expires_at), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (repo_id, branch, integration_id, issue_key, completion) DO NOTHING;

-- name: ClaimIssueCloses :many
-- Claims up to max_rows due closes for this server, moving their next_at
-- to lease_until so no other server sends them meanwhile; a server that
-- dies mid-close leaves them due again when the lease ends.
UPDATE issue_closes SET next_at = sqlc.arg(lease_until), attempt = attempt + 1, updated_at = sqlc.arg(now)
WHERE id IN (
    SELECT id FROM issue_closes
    WHERE state = 'pending' AND next_at <= sqlc.arg(now)
    ORDER BY next_at
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: FinishIssueClose :exec
UPDATE issue_closes SET state = 'done', last_error = '', updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: RetryIssueClose :exec
-- A failed close: due again at next_at, or failed for good (state failed)
-- once next_at passes expires_at or the failure is final.
UPDATE issue_closes SET
    state = CASE WHEN sqlc.arg(final)::boolean OR sqlc.arg(next_at)::timestamptz > expires_at THEN 'failed' ELSE 'pending' END,
    next_at = sqlc.arg(next_at), last_error = sqlc.arg(last_error), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: ListIssueClosesForRepo :many
-- A repo's newest closes, for operators and tests.
SELECT * FROM issue_closes WHERE repo_id = $1 ORDER BY created_at DESC, id DESC LIMIT $2;

-- name: UpsertCheck :exec
-- One connector's report of one check on one commit. A report never
-- replaces a newer one of the same check from the same integration: the
-- newer updated_at wins. On a tie a finished outcome stays: a run's
-- "scheduled" and "passed" can carry the same timestamp and arrive in
-- either order, and running must not then replace the result.
INSERT INTO checks (repo_id, commit_sha, integration, check_name, kind, outcome,
                    url, external_id, started_at, completed_at, updated_at, summary)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT (repo_id, commit_sha, integration, check_name) DO UPDATE SET
    kind = excluded.kind,
    summary = excluded.summary,
    outcome = excluded.outcome,
    url = excluded.url,
    external_id = excluded.external_id,
    started_at = excluded.started_at,
    completed_at = excluded.completed_at,
    updated_at = excluded.updated_at
WHERE excluded.updated_at > checks.updated_at
   OR (excluded.updated_at = checks.updated_at AND (checks.outcome = 'running' OR excluded.outcome <> 'running'));

-- name: ListChecksForCommits :many
-- Only the checks of integrations that work: the GitHub mirror's
-- ('github', which has no row) and active integrations. A broken or
-- removed integration's checks read as never reported, so a required
-- check it reported fails closed.
SELECT r.namespace, r.name, c.commit_sha, c.integration, c.check_name, c.kind, c.outcome,
       c.url, c.external_id, c.started_at, c.completed_at, c.updated_at, c.summary, c.from_fork
FROM checks c
JOIN repos r ON r.id = c.repo_id
LEFT JOIN integrations i ON i.id = c.integration
WHERE r.namespace = sqlc.arg(namespace) AND r.name = sqlc.arg(name)
  AND (c.integration = 'github' OR i.status = 'active')
  AND c.commit_sha = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(commit_shas)::json)))
ORDER BY c.commit_sha ASC, c.check_name ASC, c.integration ASC;

-- name: ListChecksForRepoCommits :many
-- The checks on commits of many repos in one read: the rows of every
-- namespace, name and commit asked for, which the caller narrows to the
-- repo and commit pairs it wants, of working integrations only (as
-- ListChecksForCommits).
SELECT r.namespace, r.name, c.commit_sha, c.integration, c.check_name, c.kind, c.outcome,
       c.url, c.external_id, c.started_at, c.completed_at, c.updated_at, c.summary, c.from_fork
FROM checks c
JOIN repos r ON r.id = c.repo_id
LEFT JOIN integrations i ON i.id = c.integration
WHERE (c.integration = 'github' OR i.status = 'active')
  AND r.namespace = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(namespaces)::json)))
  AND r.name = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(names)::json)))
  AND c.commit_sha = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(commit_shas)::json)))
ORDER BY r.namespace ASC, r.name ASC, c.commit_sha ASC, c.check_name ASC, c.integration ASC;

-- name: ListRunningChecks :many
-- Runs of an integration still going whose last report is older than
-- before (RFC 3339), oldest first: the ones a lost delivery may have left
-- running, for the poll to read again.
SELECT r.namespace, r.name, c.commit_sha, c.integration, c.check_name, c.kind, c.outcome,
       c.url, c.external_id, c.started_at, c.completed_at, c.updated_at, c.summary, c.from_fork
FROM checks c
JOIN repos r ON r.id = c.repo_id
WHERE c.integration = sqlc.arg(integration) AND c.outcome = 'running' AND c.updated_at < sqlc.arg(before)
ORDER BY c.updated_at ASC
LIMIT sqlc.arg(max_rows);

-- name: DeleteIntegrationChecks :exec
-- Drops every check an integration reported, when it is removed: a
-- required check it reported reads as missing again.
DELETE FROM checks WHERE integration = $1;

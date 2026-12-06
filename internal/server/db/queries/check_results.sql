-- name: UpsertCheckResult :exec
-- One report of one check a request listed. A report never replaces a
-- newer one (a later updated_at); on a tie a finished outcome stays, as
-- for checks. A report with no start time, URL or run id keeps the ones
-- before it. updates counts the reports taken.
INSERT INTO check_results (request_id, check_name, repo_id, integration_id, commit_sha, outcome, labels_json,
                           findings_json, summary, url, external_id, updates, started_at, completed_at, updated_at)
VALUES (sqlc.arg(request_id), sqlc.arg(check_name), sqlc.arg(repo_id), sqlc.arg(integration_id), sqlc.arg(commit_sha),
        sqlc.arg(outcome), sqlc.arg(labels_json), sqlc.arg(findings_json), sqlc.arg(summary), sqlc.arg(url),
        sqlc.arg(external_id), 1, sqlc.arg(started_at), sqlc.arg(completed_at), sqlc.arg(updated_at))
ON CONFLICT (request_id, check_name) DO UPDATE SET
    outcome = excluded.outcome,
    labels_json = excluded.labels_json,
    findings_json = excluded.findings_json,
    summary = excluded.summary,
    url = CASE WHEN excluded.url <> '' THEN excluded.url ELSE check_results.url END,
    external_id = CASE WHEN excluded.external_id <> '' THEN excluded.external_id ELSE check_results.external_id END,
    started_at = CASE WHEN excluded.started_at <> '' THEN excluded.started_at ELSE check_results.started_at END,
    completed_at = excluded.completed_at,
    updated_at = excluded.updated_at,
    updates = check_results.updates + 1
WHERE excluded.updated_at > check_results.updated_at
   OR (excluded.updated_at = check_results.updated_at AND (check_results.outcome = 'running' OR excluded.outcome <> 'running'));

-- name: ExpireCheckResult :exec
-- A listed check that had not finished by its request's deadline: error.
INSERT INTO check_results (request_id, check_name, repo_id, integration_id, commit_sha, outcome, summary,
                           completed_at, updated_at)
VALUES (sqlc.arg(request_id), sqlc.arg(check_name), sqlc.arg(repo_id), sqlc.arg(integration_id), sqlc.arg(commit_sha),
        'error', sqlc.arg(summary), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (request_id, check_name) DO UPDATE SET
    outcome = 'error', summary = excluded.summary, completed_at = excluded.completed_at, updated_at = excluded.updated_at
WHERE check_results.outcome = 'running';

-- name: GetCheckResult :one
SELECT * FROM check_results WHERE request_id = sqlc.arg(request_id) AND check_name = sqlc.arg(check_name);

-- name: ListCheckResultsForRequests :many
-- The results that answer each of the requests, by request and name.
SELECT * FROM check_results
WHERE request_id = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(request_ids)::json)))
ORDER BY request_id ASC, check_name ASC;

-- name: RequestOfCheck :one
-- The request a reported check answers, if any: the newest result of the
-- same check on the same commit of the repo, from the same integration (or,
-- for the GitHub mirror's checks, a GitHub builder), and from the same run
-- when the check names one.
SELECT r.request_id FROM check_results r
JOIN integrations i ON i.id = r.integration_id
WHERE r.repo_id = sqlc.arg(repo_id) AND r.commit_sha = sqlc.arg(commit_sha) AND r.check_name = sqlc.arg(check_name)
  AND (r.integration_id = sqlc.arg(integration)::text OR (sqlc.arg(integration)::text = 'github' AND i.kind = 'github'))
  AND (sqlc.arg(external_id)::text = '' OR r.external_id = sqlc.arg(external_id)::text)
ORDER BY r.updated_at DESC
LIMIT 1;

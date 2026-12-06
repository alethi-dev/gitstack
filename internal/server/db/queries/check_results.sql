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

-- name: ListBuilderRequestsForCommits :many
-- A repo's builders, each with its check requests on any of the commits
-- and the results that answer them: one row per builder, request and
-- result, the request and result columns empty where there is none.
-- Only a result that answers a request gates a policy.star check, and
-- only from the builder the script names, so the gate reads builders,
-- requests and results together in one read. Newest request first.
SELECT i.id AS builder_id, i.name AS builder_name, i.kind AS builder_kind, i.status AS builder_status,
       COALESCE(q.id, '')::text AS request_id,
       COALESCE(q.sha, '')::text AS request_sha,
       COALESCE(q.target, '')::text AS request_target,
       COALESCE(q.review_id, '')::text AS request_review_id,
       COALESCE(q.checks_json, '[]')::text AS request_checks_json,
       (q.id IS NOT NULL AND (q.state = 'cancelled' OR q.cancel_state <> ''))::boolean AS request_cancelled,
       (q.id IS NOT NULL AND q.state = 'failed')::boolean AS request_failed,
       COALESCE(r.check_name, '')::text AS result_check,
       COALESCE(r.outcome, '')::text AS result_outcome,
       COALESCE(r.summary, '')::text AS result_summary,
       COALESCE(r.url, '')::text AS result_url,
       COALESCE(r.updated_at, '')::text AS result_updated_at
FROM integrations i
JOIN repos rp ON rp.id = i.repo_id
LEFT JOIN check_requests q ON q.integration_id = i.id
    AND q.sha = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(commit_shas)::json)))
LEFT JOIN check_results r ON r.request_id = q.id
WHERE rp.namespace = sqlc.arg(namespace) AND rp.name = sqlc.arg(name) AND i.job = 'ci'
ORDER BY i.id ASC, q.created_at DESC, q.id DESC, r.check_name ASC;

-- name: ReviewChecksVersion :one
-- A stamp of what policy.star reads as r.checks for some reviews: their
-- per-review check requests (a new one, a cancel), the results that
-- answer them, and their findings' dismissals. A cached verdict whose
-- script read r.checks holds while the stamp does.
SELECT (
    (SELECT count(*) FROM check_requests q
     WHERE q.repo_id = sqlc.arg(repo_id) AND q.target = 'review'
       AND q.review_id = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(review_ids)::json))))::text
    || ':' || COALESCE((SELECT max(q.updated_at)::text FROM check_requests q
     WHERE q.repo_id = sqlc.arg(repo_id) AND q.target = 'review'
       AND q.review_id = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(review_ids)::json)))), '')
    || ':' || (SELECT count(*) FROM check_results r JOIN check_requests q ON q.id = r.request_id
     WHERE q.repo_id = sqlc.arg(repo_id) AND q.target = 'review'
       AND q.review_id = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(review_ids)::json))))::text
    || ':' || COALESCE((SELECT max(r.updated_at) FROM check_results r JOIN check_requests q ON q.id = r.request_id
     WHERE q.repo_id = sqlc.arg(repo_id) AND q.target = 'review'
       AND q.review_id = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(review_ids)::json)))), '')
    || ':' || (SELECT count(*) FROM finding_dismissals d
     WHERE d.repo_id = sqlc.arg(repo_id)
       AND d.review_id = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(review_ids)::json))))::text
    || ':' || COALESCE((SELECT max(d.created_at) FROM finding_dismissals d
     WHERE d.repo_id = sqlc.arg(repo_id)
       AND d.review_id = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(review_ids)::json)))), '')
)::text AS version;

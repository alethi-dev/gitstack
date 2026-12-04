-- name: UpsertGitHubIssue :exec
INSERT INTO gh_issues (
    namespace, name, number, github_id, title, body, state, state_reason,
    author_login, author_avatar_url, labels, comments_count, html_url,
    created_at, updated_at, closed_at, deleted
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
ON CONFLICT (namespace, name, number) DO UPDATE SET
    github_id = excluded.github_id,
    title = excluded.title,
    body = excluded.body,
    state = excluded.state,
    state_reason = excluded.state_reason,
    author_login = excluded.author_login,
    author_avatar_url = excluded.author_avatar_url,
    labels = excluded.labels,
    comments_count = excluded.comments_count,
    html_url = excluded.html_url,
    created_at = excluded.created_at,
    updated_at = excluded.updated_at,
    closed_at = excluded.closed_at,
    deleted = excluded.deleted
WHERE excluded.updated_at >= gh_issues.updated_at;

-- name: ListGitHubIssues :many
-- A page of a repo's issues, newest update first. An empty state, title
-- label or author and a zero number match every issue. title matches a
-- part of the title, label a label's whole name and author the author's
-- login, each ignoring case; labels
-- holds {"name","color"} objects, or plain names in rows written before
-- colors were kept. With only_numbers set, numbers (a JSON array) lists
-- the issues to keep. A NULL row_limit is no limit.
SELECT * FROM gh_issues
WHERE namespace = sqlc.arg(namespace) AND name = sqlc.arg(name) AND deleted = 0
  AND (sqlc.arg(state)::text = '' OR state = sqlc.arg(state)::text)
  AND (sqlc.arg(title)::text = '' OR strpos(lower(title), lower(sqlc.arg(title)::text)) > 0)
  AND (sqlc.arg(number)::bigint = 0 OR number = sqlc.arg(number)::bigint)
  AND (sqlc.arg(label)::text = '' OR EXISTS (
        SELECT 1 FROM json_array_elements(gh_issues.labels::json) AS l(v)
        WHERE lower(CASE WHEN json_typeof(l.v) = 'string' THEN l.v #>> '{}' ELSE l.v ->> 'name' END)
              = lower(sqlc.arg(label)::text)))
  AND (sqlc.arg(author)::text = '' OR lower(author_login) = lower(sqlc.arg(author)::text))
  AND (NOT sqlc.arg(only_numbers)::boolean
       OR number = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(numbers)::json)::bigint)))
ORDER BY updated_at DESC, number DESC
LIMIT sqlc.narg(row_limit)::bigint OFFSET sqlc.arg(row_offset)::bigint;

-- name: CountGitHubIssuesByState :many
-- How many of a repo's issues match in each state: ListGitHubIssues's
-- filters, less state.
SELECT state, COUNT(*) AS n FROM gh_issues
WHERE namespace = sqlc.arg(namespace) AND name = sqlc.arg(name) AND deleted = 0
  AND (sqlc.arg(title)::text = '' OR strpos(lower(title), lower(sqlc.arg(title)::text)) > 0)
  AND (sqlc.arg(number)::bigint = 0 OR number = sqlc.arg(number)::bigint)
  AND (sqlc.arg(label)::text = '' OR EXISTS (
        SELECT 1 FROM json_array_elements(gh_issues.labels::json) AS l(v)
        WHERE lower(CASE WHEN json_typeof(l.v) = 'string' THEN l.v #>> '{}' ELSE l.v ->> 'name' END)
              = lower(sqlc.arg(label)::text)))
  AND (sqlc.arg(author)::text = '' OR lower(author_login) = lower(sqlc.arg(author)::text))
  AND (NOT sqlc.arg(only_numbers)::boolean
       OR number = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(numbers)::json)::bigint)))
GROUP BY state;

-- name: GetGitHubIssue :one
SELECT * FROM gh_issues
WHERE namespace = $1 AND name = $2 AND number = $3;

-- name: CountOpenGitHubIssues :one
SELECT COUNT(*) FROM gh_issues
WHERE namespace = $1 AND name = $2 AND deleted = 0 AND state = 'open';

-- name: MaxGitHubIssueUpdatedAt :one
SELECT COALESCE(MAX(updated_at), '') FROM gh_issues
WHERE namespace = $1 AND name = $2;

-- name: ListGitHubIssueLabels :many
-- The labels on a repo's GitHub issues, one per name (case aside), each
-- with the color of its newest issue that has one.
SELECT DISTINCT ON (lower(l.label->>'name'))
    (l.label->>'name')::text AS label_name,
    COALESCE(l.label->>'color', '')::text AS label_color
FROM gh_issues i
CROSS JOIN LATERAL json_array_elements(
    CASE WHEN i.labels LIKE '[%' THEN i.labels::json ELSE '[]'::json END
) AS l(label)
WHERE i.namespace = $1 AND i.name = $2 AND i.deleted = 0
  AND json_typeof(l.label) = 'object' AND COALESCE(l.label->>'name', '') <> ''
ORDER BY lower(l.label->>'name'), COALESCE(l.label->>'color', '') = '', i.updated_at DESC;

-- name: GitHubIssueLabelsMissingColor :one
-- Whether an issue of the repo still holds a label stored before label
-- colors were kept: a plain name, or an object with no color.
SELECT EXISTS (
    SELECT 1 FROM gh_issues i
    CROSS JOIN LATERAL json_array_elements(
        CASE WHEN i.labels LIKE '[%' THEN i.labels::json ELSE '[]'::json END
    ) AS l(label)
    WHERE i.namespace = $1 AND i.name = $2 AND i.deleted = 0
      AND (json_typeof(l.label) <> 'object' OR COALESCE(l.label->>'color', '') = '')
);

-- name: UpsertGitHubIssueComment :exec
INSERT INTO gh_issue_comments (
    namespace, name, github_id, issue_number, body,
    author_login, author_avatar_url, html_url, origin, author_ulid,
    created_at, updated_at, deleted
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (namespace, name, github_id) DO UPDATE SET
    issue_number = excluded.issue_number,
    body = excluded.body,
    author_login = excluded.author_login,
    author_avatar_url = excluded.author_avatar_url,
    html_url = excluded.html_url,
    origin = CASE WHEN gh_issue_comments.origin = 'gitstack' THEN 'gitstack' ELSE excluded.origin END,
    author_ulid = CASE WHEN gh_issue_comments.author_ulid != '' THEN gh_issue_comments.author_ulid ELSE excluded.author_ulid END,
    created_at = excluded.created_at,
    updated_at = excluded.updated_at,
    deleted = excluded.deleted
WHERE excluded.updated_at >= gh_issue_comments.updated_at;

-- name: ListGitHubIssueComments :many
SELECT * FROM gh_issue_comments
WHERE namespace = $1 AND name = $2 AND issue_number = $3 AND deleted = 0
ORDER BY created_at ASC, github_id ASC;

-- name: UpsertGitHubCheck :exec
-- One row per commit and check name holds the newest run. Two runs of one
-- check on one commit (a re-run, or a dispatched run that cancelled the push
-- run) have different GitHub ids, and the larger id is the newer run: an
-- event for an older run never replaces a newer run's row, even when it
-- arrives later (the older run's cancellation lands after the newer run
-- started). Rows without ids or of different kinds keep the newest by
-- updated_at.
--
-- Events for one run keep the newest read, fork mark included, so a later
-- read can mark a stored run as a fork's (a row from before 00034, or a
-- lookup that failed after an own read), and both directions fail closed.
-- Across different runs, a run from a fork (from_fork: its check suite is
-- on no branch of the repo) never replaces the repo's own run of the
-- check, and the repo's own run always replaces a fork's, so a fork's job
-- named after a required check can neither stand in for the repo's result
-- nor hide it. The case SQL can't fix is a failed lookup on a new run id
-- of the repo's own check (a re-run): it reads as a fork's and is refused,
-- and the older own result stands until a reconcile reads the new run.
--
-- The row that wins is written to the neutral checks table too, as the
-- repo's 'github' integration, with its outcome read the way
-- githubinbound.Classify reads it (migration 00017 copies older rows the
-- same way). A losing event returns no row and changes neither table.
WITH won AS (
    INSERT INTO gh_checks (
        namespace, name, commit_sha, check_name, github_id, kind,
        status, conclusion, details_url, started_at, completed_at, updated_at, from_fork
    ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
    ON CONFLICT (namespace, name, commit_sha, check_name) DO UPDATE SET
        github_id = excluded.github_id,
        kind = excluded.kind,
        status = excluded.status,
        conclusion = excluded.conclusion,
        details_url = excluded.details_url,
        started_at = excluded.started_at,
        completed_at = excluded.completed_at,
        updated_at = excluded.updated_at,
        from_fork = excluded.from_fork
    WHERE CASE
        WHEN excluded.kind = gh_checks.kind AND excluded.github_id > 0
             AND excluded.github_id = gh_checks.github_id
            THEN excluded.updated_at >= gh_checks.updated_at
        WHEN excluded.from_fork <> gh_checks.from_fork THEN NOT excluded.from_fork
        WHEN excluded.kind = gh_checks.kind AND excluded.github_id > 0 AND gh_checks.github_id > 0
             AND excluded.github_id != gh_checks.github_id
            THEN excluded.github_id > gh_checks.github_id
        ELSE excluded.updated_at >= gh_checks.updated_at
    END
    RETURNING namespace, name, commit_sha, check_name, github_id, kind, status, conclusion,
              details_url, started_at, completed_at, updated_at, from_fork
)
INSERT INTO checks (repo_id, commit_sha, integration, check_name, kind, outcome,
                    url, external_id, started_at, completed_at, updated_at, from_fork)
SELECT r.id, w.commit_sha, 'github', w.check_name, 'github',
       CASE
           WHEN w.kind = 'status' THEN CASE
               WHEN w.conclusion = 'success' THEN 'pass'
               WHEN w.conclusion IN ('failure', 'error') THEN 'fail'
               WHEN w.conclusion IN ('pending', '') THEN 'running'
               ELSE 'skipped' END
           WHEN w.status <> 'completed' THEN 'running'
           WHEN w.conclusion = 'success' THEN 'pass'
           WHEN w.conclusion IN ('failure', 'timed_out', 'action_required', 'startup_failure') THEN 'fail'
           WHEN w.conclusion = 'cancelled' THEN 'cancelled'
           WHEN w.conclusion = 'stale' THEN 'stale'
           ELSE 'skipped' END,
       w.details_url, CASE WHEN w.kind = 'status' THEN 'status:' || w.github_id::text
                           WHEN w.github_id > 0 THEN w.github_id::text ELSE '' END,
       w.started_at, w.completed_at, w.updated_at, w.from_fork
FROM won w
JOIN repos r ON r.namespace = w.namespace AND r.name = w.name
ON CONFLICT (repo_id, commit_sha, integration, check_name) DO UPDATE SET
    kind = excluded.kind,
    outcome = excluded.outcome,
    url = excluded.url,
    external_id = excluded.external_id,
    started_at = excluded.started_at,
    completed_at = excluded.completed_at,
    updated_at = excluded.updated_at,
    from_fork = excluded.from_fork;

-- name: GetGitHubCheck :one
-- Single check row by its full primary key. The reconcile backstop reads the
-- prior local state before upserting so it can tell a webhook-missed terminal
-- result (backfill) from one the webhook path already landed.
SELECT * FROM gh_checks
WHERE namespace = $1 AND name = $2 AND commit_sha = $3 AND check_name = $4;

-- name: ListGitHubChecksForCommits :many
SELECT * FROM gh_checks
WHERE namespace = sqlc.arg(namespace) AND name = sqlc.arg(name) AND commit_sha = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(commit_shas)::json)))
ORDER BY commit_sha ASC, check_name ASC;

-- name: DeleteGitHubChecksNotIn :exec
-- Drops rows for a commit whose check_name GitHub no longer reports (a renamed
-- or removed check), so a reconcile can clear an orphan the upsert-by-name path
-- can never overwrite. keep_names is the set GitHub currently reports; the
-- caller passes it only when non-empty (an empty set reconciles nothing,
-- and deletes nothing). The neutral checks rows of the repo's 'github'
-- integration go with them.
WITH gone AS (
    DELETE FROM gh_checks
    WHERE gh_checks.namespace = sqlc.arg(namespace) AND gh_checks.name = sqlc.arg(name) AND gh_checks.commit_sha = sqlc.arg(commit_sha)
      AND json_array_length(sqlc.arg(keep_names)::json) > 0
      AND gh_checks.check_name <> ALL(ARRAY(SELECT json_array_elements_text(sqlc.arg(keep_names)::json)))
    RETURNING gh_checks.namespace, gh_checks.name, gh_checks.commit_sha, gh_checks.check_name
)
DELETE FROM checks c
USING gone, repos r
WHERE r.namespace = gone.namespace AND r.name = gone.name
  AND c.repo_id = r.id AND c.commit_sha = gone.commit_sha
  AND c.integration = 'github' AND c.check_name = gone.check_name;

-- name: UpsertGitHubPullRequest :exec
INSERT INTO gh_pull_requests (
    namespace, name, number, github_id, title, body, state, merged, draft,
    author_login, author_avatar_url, labels, head_ref, head_sha, head_repo_full_name,
    base_ref, base_sha, comments_count, review_comments_count, html_url,
    created_at, updated_at, closed_at, merged_at, deleted, requested_reviewers, author_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27)
ON CONFLICT (namespace, name, number) DO UPDATE SET
    github_id = excluded.github_id,
    title = excluded.title,
    body = excluded.body,
    state = excluded.state,
    merged = excluded.merged,
    draft = excluded.draft,
    author_login = excluded.author_login,
    author_avatar_url = excluded.author_avatar_url,
    labels = excluded.labels,
    head_ref = excluded.head_ref,
    head_sha = excluded.head_sha,
    head_repo_full_name = excluded.head_repo_full_name,
    base_ref = excluded.base_ref,
    base_sha = excluded.base_sha,
    comments_count = excluded.comments_count,
    review_comments_count = excluded.review_comments_count,
    html_url = excluded.html_url,
    created_at = excluded.created_at,
    updated_at = excluded.updated_at,
    closed_at = excluded.closed_at,
    merged_at = excluded.merged_at,
    deleted = excluded.deleted,
    requested_reviewers = excluded.requested_reviewers,
    author_id = excluded.author_id
WHERE excluded.updated_at >= gh_pull_requests.updated_at;

-- name: SetGitHubPullRequestRequestedReviewers :execrows
-- Refreshes only the requested reviewers, from an event that carries the
-- list but not the whole PR (a submitted review). It applies only when the
-- event is no older than the row, and reports 0 rows when nothing changed.
UPDATE gh_pull_requests SET requested_reviewers = sqlc.arg(requested_reviewers)
WHERE namespace = sqlc.arg(namespace) AND name = sqlc.arg(name) AND number = sqlc.arg(number)
  AND sqlc.arg(updated_at)::text >= updated_at
  AND requested_reviewers <> sqlc.arg(requested_reviewers);

-- name: SetGitHubPullRequestReviewID :exec
UPDATE gh_pull_requests SET review_id = $1 WHERE namespace = $2 AND name = $3 AND number = $4;

-- name: ListGitHubPullRequests :many
SELECT * FROM gh_pull_requests
WHERE namespace = $1 AND name = $2 AND deleted = 0
ORDER BY updated_at DESC, number DESC;

-- name: ListGitHubPullRequestsByState :many
SELECT * FROM gh_pull_requests
WHERE namespace = $1 AND name = $2 AND deleted = 0 AND state = $3
ORDER BY updated_at DESC, number DESC;

-- name: GetGitHubPullRequest :one
SELECT * FROM gh_pull_requests
WHERE namespace = $1 AND name = $2 AND number = $3;

-- name: GetGitHubPullRequestByReviewID :one
SELECT * FROM gh_pull_requests
WHERE namespace = $1 AND name = $2 AND review_id = $3;

-- name: MaxGitHubPullRequestUpdatedAt :one
SELECT COALESCE(MAX(updated_at), '') FROM gh_pull_requests
WHERE namespace = $1 AND name = $2;

-- name: UpsertGitHubPRReview :exec
INSERT INTO gh_pr_reviews (
    namespace, name, github_id, pr_number, state, body,
    author_login, author_avatar_url, commit_sha, html_url, submitted_at, updated_at, deleted,
    author_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
ON CONFLICT (namespace, name, github_id) DO UPDATE SET
    pr_number = excluded.pr_number,
    state = excluded.state,
    body = excluded.body,
    author_login = excluded.author_login,
    author_id = CASE WHEN excluded.author_id != 0 THEN excluded.author_id ELSE gh_pr_reviews.author_id END,
    author_avatar_url = excluded.author_avatar_url,
    commit_sha = excluded.commit_sha,
    html_url = excluded.html_url,
    submitted_at = excluded.submitted_at,
    updated_at = excluded.updated_at,
    deleted = excluded.deleted
WHERE excluded.updated_at >= gh_pr_reviews.updated_at;

-- name: ListGitHubPRReviews :many
SELECT * FROM gh_pr_reviews
WHERE namespace = $1 AND name = $2 AND pr_number = $3 AND deleted = 0
ORDER BY submitted_at ASC, github_id ASC;

-- name: ListPRQueueActivity :many
-- One row per open pull request in the repo that has an imported review,
-- for the dashboard queue: the viewer's own reviews of it, as a JSON array
-- of [state, submitted_at, commit_sha], and when the PR's author last
-- commented on it or reviewed it ('' when never). The viewer is matched on
-- their GitHub user id, or on login for a review stored without an id.
SELECT
    p.number,
    p.review_id,
    COALESCE((
        SELECT json_agg(json_build_array(r.state, r.submitted_at, r.commit_sha) ORDER BY r.github_id)::text
        FROM gh_pr_reviews r
        WHERE r.namespace = p.namespace AND r.name = p.name AND r.pr_number = p.number
          AND r.deleted = 0
          AND ((sqlc.arg(viewer_id)::bigint != 0 AND r.author_id = sqlc.arg(viewer_id)::bigint)
            OR (r.author_id = 0 AND sqlc.arg(viewer_login)::text != ''
                AND lower(r.author_login) = lower(sqlc.arg(viewer_login)::text)))
    ), '[]')::text AS viewer_reviews,
    COALESCE((
        SELECT MAX(at) FROM (
            SELECT c.created_at AS at FROM gh_issue_comments c
            WHERE c.namespace = p.namespace AND c.name = p.name AND c.issue_number = p.number
              AND c.deleted = 0 AND p.author_login != '' AND lower(c.author_login) = lower(p.author_login)
            UNION ALL
            SELECT rc.created_at AS at FROM gh_pr_review_comments rc
            WHERE rc.namespace = p.namespace AND rc.name = p.name AND rc.pr_number = p.number
              AND rc.deleted = 0 AND p.author_login != '' AND lower(rc.author_login) = lower(p.author_login)
            UNION ALL
            SELECT ar.submitted_at AS at FROM gh_pr_reviews ar
            WHERE ar.namespace = p.namespace AND ar.name = p.name AND ar.pr_number = p.number
              AND ar.deleted = 0 AND p.author_login != '' AND lower(ar.author_login) = lower(p.author_login)
        ) AS author_activity
    ), '')::text AS author_active_at
FROM gh_pull_requests p
WHERE p.namespace = sqlc.arg(namespace) AND p.name = sqlc.arg(name)
  AND p.state = 'open' AND p.deleted = 0 AND p.review_id != '';

-- name: UpsertGitHubPRReviewComment :exec
INSERT INTO gh_pr_review_comments (
    namespace, name, github_id, pr_number, review_github_id, in_reply_to_id, body,
    author_login, author_avatar_url, path, line, side, commit_sha, diff_hunk, html_url,
    origin, author_ulid, created_at, updated_at, deleted
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
ON CONFLICT (namespace, name, github_id) DO UPDATE SET
    pr_number = excluded.pr_number,
    review_github_id = excluded.review_github_id,
    in_reply_to_id = excluded.in_reply_to_id,
    body = excluded.body,
    author_login = excluded.author_login,
    author_avatar_url = excluded.author_avatar_url,
    path = excluded.path,
    line = excluded.line,
    side = excluded.side,
    commit_sha = excluded.commit_sha,
    diff_hunk = excluded.diff_hunk,
    html_url = excluded.html_url,
    origin = CASE WHEN gh_pr_review_comments.origin = 'gitstack' THEN 'gitstack' ELSE excluded.origin END,
    author_ulid = CASE WHEN gh_pr_review_comments.author_ulid != '' THEN gh_pr_review_comments.author_ulid ELSE excluded.author_ulid END,
    created_at = excluded.created_at,
    updated_at = excluded.updated_at,
    deleted = excluded.deleted
WHERE excluded.updated_at >= gh_pr_review_comments.updated_at;

-- name: ListGitHubPRReviewComments :many
SELECT * FROM gh_pr_review_comments
WHERE namespace = $1 AND name = $2 AND pr_number = $3 AND deleted = 0
ORDER BY created_at ASC, github_id ASC;

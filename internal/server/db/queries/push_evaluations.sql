-- name: InsertPushEvaluation :exec
-- Queues one ref update for push(p), due at next_at.
INSERT INTO push_evaluations (id, repo_id, ref, kind, cause, before_sha, sha, actor, agent, state, next_at, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id), sqlc.arg(ref), sqlc.arg(kind), sqlc.arg(cause), sqlc.arg(before_sha), sqlc.arg(sha),
        sqlc.arg(actor), sqlc.arg(agent), 'pending', sqlc.arg(now), sqlc.arg(now), sqlc.arg(now));

-- name: ClaimPushEvaluations :many
-- Claims up to max_rows due evaluations, oldest first, moving next_at to
-- lease_until so no other server runs them meanwhile.
UPDATE push_evaluations SET next_at = sqlc.arg(lease_until), attempt = attempt + 1, updated_at = sqlc.arg(now)
WHERE id IN (
    SELECT id FROM push_evaluations
    WHERE state = 'pending' AND next_at <= sqlc.arg(now)
    ORDER BY created_at, id
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: FinishPushEvaluation :exec
-- Records an evaluation's outcome.
UPDATE push_evaluations SET
    state = sqlc.arg(state), commit_sha = sqlc.arg(commit_sha), checks_json = sqlc.arg(checks_json),
    error = sqlc.arg(error), error_pos = sqlc.arg(error_pos), error_line = sqlc.arg(error_line),
    policy_sha = sqlc.arg(policy_sha), review_id = sqlc.arg(review_id), last_error = '', updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: RetryPushEvaluation :exec
-- An evaluation that could not run (git or the evaluator unavailable):
-- due again at next_at, or skipped for good when final.
UPDATE push_evaluations SET
    state = CASE WHEN sqlc.arg(final)::boolean THEN 'skipped' ELSE state END,
    next_at = sqlc.arg(next_at), last_error = sqlc.arg(last_error), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: NewerPushEvaluated :one
-- Whether a newer update of the same ref was already evaluated.
SELECT EXISTS (
    SELECT 1 FROM push_evaluations
    WHERE repo_id = sqlc.arg(repo_id) AND ref = sqlc.arg(ref) AND state IN ('done', 'broken')
      AND (created_at, id) > (sqlc.arg(created_at)::timestamptz, sqlc.arg(id)::text)
)::boolean;

-- name: LatestPushEvaluation :many
-- A ref's newest evaluated update: its policy-broken state.
SELECT * FROM push_evaluations
WHERE repo_id = sqlc.arg(repo_id) AND ref = sqlc.arg(ref) AND state IN ('done', 'broken')
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: PushEvaluationsForCommit :many
-- The evaluated updates that moved a ref of a repo to one commit, newest
-- first.
SELECT * FROM push_evaluations
WHERE repo_id = sqlc.arg(repo_id) AND commit_sha = sqlc.arg(commit_sha) AND state IN ('done', 'broken')
ORDER BY created_at DESC, id DESC LIMIT 20;

-- name: LatestBasePushEvaluations :many
-- Each repo's newest evaluated update of its base branch, for repo_ids
-- (a JSON array of ids): the dashboard's policy-broken state.
SELECT DISTINCT ON (repo_id) * FROM push_evaluations
WHERE repo_id IN (SELECT json_array_elements_text(sqlc.arg(repo_ids)::json)) AND kind = 'base' AND state IN ('done', 'broken')
ORDER BY repo_id, created_at DESC, id DESC;

-- name: SupersededPushEvaluation :many
-- A ref's newest update to one object that was superseded: a newer update
-- of the ref was evaluated first, so it asked for nothing. The auto-revert
-- search evaluates it on demand when it reaches that commit.
SELECT * FROM push_evaluations
WHERE repo_id = sqlc.arg(repo_id) AND ref = sqlc.arg(ref) AND sha = sqlc.arg(sha) AND state = 'superseded'
ORDER BY created_at DESC, id DESC LIMIT 1;

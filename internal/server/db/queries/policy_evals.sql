-- name: EnqueuePolicyEval :exec
-- Asks for an evaluation of one stack, due at due_at: a row already
-- queued keeps the earlier time, and counts the event in gen.
INSERT INTO policy_evals (repo_id, stack, due_at, gen)
VALUES (sqlc.arg(repo_id), sqlc.arg(stack), sqlc.arg(due_at), 1)
ON CONFLICT (repo_id, stack) DO UPDATE SET
    due_at = LEAST(policy_evals.due_at, EXCLUDED.due_at),
    gen = policy_evals.gen + 1;

-- name: ClaimPolicyEvals :many
-- Claims up to max_rows due evaluations for this server until
-- lease_until.
UPDATE policy_evals SET lease_until = sqlc.arg(lease_until)
WHERE (repo_id, stack) IN (
    SELECT p.repo_id, p.stack FROM policy_evals p
    WHERE p.due_at <= sqlc.arg(now) AND (p.lease_until IS NULL OR p.lease_until < sqlc.arg(now))
    ORDER BY p.due_at
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
)
RETURNING repo_id, stack, gen;

-- name: DropPolicyEval :exec
-- An evaluation done with no event since it was claimed.
DELETE FROM policy_evals WHERE repo_id = sqlc.arg(repo_id) AND stack = sqlc.arg(stack) AND gen = sqlc.arg(gen);

-- name: ReleasePolicyEval :exec
-- Lets go of a claimed evaluation: due again at next_at when no event
-- came since it was claimed (gen), else at the time the event set.
UPDATE policy_evals SET
    lease_until = NULL,
    due_at = CASE WHEN gen = sqlc.arg(gen) THEN sqlc.arg(next_at) ELSE due_at END
WHERE repo_id = sqlc.arg(repo_id) AND stack = sqlc.arg(stack);

-- name: CIRequestSentForCommit :one
-- Whether the integration was sent (or was being sent) a build request or
-- a check request for the commit: a delivered request, or one tried at
-- least once.
SELECT EXISTS (
    SELECT 1 FROM ci_build_requests b
    WHERE b.integration_id = sqlc.arg(integration_id)::text AND b.sha = sqlc.arg(sha)::text
      AND (b.state = 'done' OR b.attempt > 0)
    UNION ALL
    SELECT 1 FROM check_requests c
    WHERE c.integration_id = sqlc.arg(integration_id)::text AND c.sha = sqlc.arg(sha)::text
      AND (c.state = 'sent' OR c.attempt > 0)
) AS sent;

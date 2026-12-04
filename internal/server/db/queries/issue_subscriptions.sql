-- Who follows an issue (issue_subscriptions). Comments here stay ASCII:
-- sqlc miscounts query offsets after a multibyte character.

-- name: AutoSubscribeIssue :exec
-- Subscribes a person who files, comments on or is assigned an issue,
-- unless they have a row already (an unsubscribe stays). They are owed
-- what happens from now.
INSERT INTO issue_subscriptions (repo_id, integration_id, issue_key, user_id, subscribed, notified_at, created_at, updated_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(integration_id), sqlc.arg(issue_key), sqlc.arg(user_id), true, sqlc.arg(now), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (integration_id, issue_key, user_id) DO NOTHING;

-- name: SetIssueSubscription :exec
-- Subscribes or unsubscribes a person by hand. A new subscriber is owed
-- what happens from now.
INSERT INTO issue_subscriptions (repo_id, integration_id, issue_key, user_id, subscribed, notified_at, created_at, updated_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(integration_id), sqlc.arg(issue_key), sqlc.arg(user_id), sqlc.arg(subscribed), sqlc.arg(now), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (integration_id, issue_key, user_id) DO UPDATE SET
    subscribed = EXCLUDED.subscribed,
    notified_at = CASE WHEN issue_subscriptions.subscribed THEN issue_subscriptions.notified_at ELSE EXCLUDED.notified_at END,
    updated_at = EXCLUDED.updated_at;

-- name: GetIssueSubscription :one
SELECT * FROM issue_subscriptions
WHERE integration_id = sqlc.arg(integration_id) AND issue_key = sqlc.arg(issue_key) AND user_id = sqlc.arg(user_id);

-- name: ListIssueSubscribers :many
-- An issue's subscribers, oldest first.
SELECT * FROM issue_subscriptions
WHERE integration_id = sqlc.arg(integration_id) AND issue_key = sqlc.arg(issue_key) AND subscribed
ORDER BY created_at ASC, user_id ASC;

-- name: ListDueIssueSubscriptions :many
-- The subscriptions owed an email: an event after notified_at that the
-- subscriber did not make, of a kind the emails tell, on an issue with no
-- event since quiet (the burst is over).
SELECT s.* FROM issue_subscriptions s
WHERE s.subscribed
  AND EXISTS (
      SELECT 1 FROM issue_events e
      WHERE e.integration_id = s.integration_id AND e.issue_key = s.issue_key
        AND e.created_at > s.notified_at AND e.actor_id <> s.user_id
        AND e.kind = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(kinds)::json))))
  AND NOT EXISTS (
      SELECT 1 FROM issue_events e
      WHERE e.integration_id = s.integration_id AND e.issue_key = s.issue_key AND e.created_at > sqlc.arg(quiet)::text)
ORDER BY s.integration_id, s.issue_key, s.user_id
LIMIT sqlc.arg(max_rows);

-- name: ListIssueEventsSince :many
-- One issue's events after a time, oldest first.
SELECT * FROM issue_events
WHERE integration_id = sqlc.arg(integration_id) AND issue_key = sqlc.arg(issue_key) AND created_at > sqlc.arg(since)::text
ORDER BY created_at ASC, id ASC;

-- name: MarkIssueSubscriptionNotified :exec
UPDATE issue_subscriptions SET notified_at = sqlc.arg(notified_at)
WHERE integration_id = sqlc.arg(integration_id) AND issue_key = sqlc.arg(issue_key) AND user_id = sqlc.arg(user_id)
  AND notified_at < sqlc.arg(notified_at);

-- name: GetIssueCommentBody :one
SELECT body, deleted FROM issue_comments WHERE id = $1;

-- name: GetUserIssueEmail :one
SELECT issue_email FROM users WHERE ulid = $1;

-- name: SetUserIssueEmail :exec
UPDATE users SET issue_email = $1 WHERE ulid = $2;

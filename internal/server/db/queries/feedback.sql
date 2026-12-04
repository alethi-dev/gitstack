-- name: GetFeedback :one
SELECT * FROM feedback WHERE id = $1;

-- name: ListFeedback :many
SELECT * FROM feedback WHERE archived_at = '' ORDER BY created_at DESC, id DESC;

-- name: ListArchivedFeedback :many
SELECT * FROM feedback WHERE archived_at != '' ORDER BY archived_at DESC, id DESC;

-- name: SetFeedbackStatus :execrows
UPDATE feedback SET status = $1 WHERE id = $2;

-- name: ArchiveFeedback :execrows
UPDATE feedback SET archived_at = $1 WHERE id = $2;

-- name: RestoreFeedback :execrows
UPDATE feedback SET archived_at = '' WHERE id = $1;

-- name: InsertFeedback :exec
INSERT INTO feedback (id, kind, title, details, created_at, author_ulid, screenshot, page, visibility, build, user_agent, gs_version)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: ListFeedbackVotes :many
SELECT user_ulid FROM feedback_votes WHERE feedback_id = $1 ORDER BY user_ulid;

-- name: ListAllFeedbackVotes :many
SELECT * FROM feedback_votes ORDER BY feedback_id, user_ulid;

-- name: InsertFeedbackVote :exec
INSERT INTO feedback_votes (feedback_id, user_ulid) VALUES ($1, $2)
ON CONFLICT DO NOTHING;

-- name: DeleteFeedbackVote :exec
DELETE FROM feedback_votes WHERE feedback_id = $1 AND user_ulid = $2;

-- name: UpdateFeedbackResponse :exec
UPDATE feedback
SET response = $1, responded_at = $2, responder_ulid = $3
WHERE id = $4;

-- name: DeleteFeedback :exec
DELETE FROM feedback WHERE id = $1;

-- name: InsertFeedbackScreenshot :exec
-- A feedback item's screenshot, written with its row; deleting the row
-- deletes it (ON DELETE CASCADE).
INSERT INTO feedback_screenshots (feedback_id, body) VALUES ($1, $2);

-- name: GetFeedbackScreenshot :one
SELECT body FROM feedback_screenshots WHERE feedback_id = $1;

-- The scope a person last picked in the reviewer picker: "stack" or
-- "review" (migration 00047).

-- name: GetUserReviewerScope :one
SELECT reviewer_scope FROM users WHERE ulid = $1;

-- name: SetUserReviewerScope :exec
UPDATE users SET reviewer_scope = $1 WHERE ulid = $2;

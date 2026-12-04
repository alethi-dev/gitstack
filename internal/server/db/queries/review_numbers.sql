-- name: ReviewIDsNamedByApp :many
-- The review ids the app's own tables name for one repo: a pull request's
-- review, a reverted review and the review that reverted it.
-- The review data cutover raises a repo's review counter past the highest
-- of them, so a review number these rows name is never handed out again
-- (docs/design/2026-10-20-review-data-in-postgres.md, Restore and rollback).
SELECT review_id FROM gh_pull_requests
 WHERE gh_pull_requests.namespace = sqlc.arg(namespace) AND gh_pull_requests.name = sqlc.arg(name) AND review_id <> ''
UNION
SELECT review_id FROM reverted_reviews
 WHERE reverted_reviews.namespace = sqlc.arg(namespace) AND reverted_reviews.name = sqlc.arg(name)
UNION
SELECT revert_review_id FROM reverted_reviews
 WHERE reverted_reviews.namespace = sqlc.arg(namespace) AND reverted_reviews.name = sqlc.arg(name);

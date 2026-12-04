-- name: AddUserActivity :exec
-- Upsert-add one event's counts into the (user, day, repo) row. The add
-- happens inside the database, so concurrent writers never lose an increment.
INSERT INTO user_activity_days (user_ulid, day, repo_id, pushes, lands, approvals, stacks, deep_stacks)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (user_ulid, day, repo_id) DO UPDATE SET
    pushes = user_activity_days.pushes + excluded.pushes,
    lands = user_activity_days.lands + excluded.lands,
    approvals = user_activity_days.approvals + excluded.approvals,
    stacks = user_activity_days.stacks + excluded.stacks,
    deep_stacks = user_activity_days.deep_stacks + excluded.deep_stacks;

-- name: ListUserActivitySince :many
-- The chart's one read: a primary-key range over one user's rows.
SELECT day, repo_id, pushes, lands, approvals, stacks, deep_stacks, commits
FROM user_activity_days
WHERE user_ulid = $1 AND day >= $2
ORDER BY day;

-- name: GetUserChartPrefs :one
-- The chart's per-owner settings: the time zone its days are in and the
-- mode it opens on.
SELECT time_zone, chart_mode FROM users WHERE ulid = $1;

-- name: SetUserTimeZone :execrows
-- Kept out of UpdateUser so no full-row write can roll it back.
UPDATE users SET time_zone = $1 WHERE ulid = $2;

-- name: SetUserChartMode :execrows
-- Kept out of UpdateUser, like the time zone.
UPDATE users SET chart_mode = $1 WHERE ulid = $2;

-- name: DeleteUserActivityBefore :exec
-- The activity backfill's first step for one user: drop the rows strictly
-- before a cutoff that hold no commits. ClearUserActivityBefore then zeroes
-- the activity counts of the rest, which keep their commit counts.
DELETE FROM user_activity_days WHERE user_ulid = $1 AND day < $2 AND commits = 0;

-- name: ClearUserActivityBefore :exec
UPDATE user_activity_days
SET pushes = 0, lands = 0, approvals = 0, stacks = 0, deep_stacks = 0
WHERE user_ulid = $1 AND day < $2;

-- name: AddUserCommits :exec
-- Upsert-add commits into the (user, day, repo) row.
INSERT INTO user_activity_days (user_ulid, day, repo_id, commits)
VALUES ($1, $2, $3, $4)
ON CONFLICT (user_ulid, day, repo_id) DO UPDATE SET
    commits = user_activity_days.commits + excluded.commits;

-- name: DeleteRepoCommitOnlyRows :exec
-- A commit rebuild's first step for one repo: drop its rows that hold
-- only commits. ClearRepoCommits then zeroes the commits of the rest.
-- Both find the rows through the partial index on (repo_id).
DELETE FROM user_activity_days
WHERE repo_id = $1 AND commits > 0
  AND pushes = 0 AND lands = 0 AND approvals = 0 AND stacks = 0 AND deep_stacks = 0;

-- name: ClearRepoCommits :exec
UPDATE user_activity_days SET commits = 0 WHERE repo_id = $1 AND commits > 0;

-- name: GetRepoCommitIndex :one
SELECT branch, tip FROM repo_commit_index WHERE repo_id = $1;

-- name: SetRepoCommitIndex :exec
INSERT INTO repo_commit_index (repo_id, branch, tip, indexed_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (repo_id) DO UPDATE SET
    branch = excluded.branch,
    tip = excluded.tip,
    indexed_at = excluded.indexed_at;

-- name: DeleteRepoCommitIndex :exec
DELETE FROM repo_commit_index WHERE repo_id = $1;

-- name: ListCommitIdentities :many
-- Every user's commit identity, for matching author emails to users.
SELECT ulid, handle, email, github_id, github_login, time_zone FROM users;

-- name: SumPushesSince :one
-- The pushes counted on every user's days from the given day on ('YYYY-MM-DD';
-- each row's day is in its user's time zone), for the usage ping.
SELECT COALESCE(SUM(pushes), 0)::bigint AS pushes FROM user_activity_days WHERE day >= $1;

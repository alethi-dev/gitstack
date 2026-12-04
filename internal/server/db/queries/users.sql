-- name: GetUserByULID :one
SELECT * FROM users WHERE ulid = $1;

-- name: GetUsersByULIDs :many
SELECT * FROM users WHERE ulid = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(ulids)::json)));

-- name: GetUserByHandle :one
SELECT * FROM users WHERE handle = $1;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email != '' AND lower(email) = lower(sqlc.arg(email)) LIMIT 1;

-- name: GetUserByGitHubID :one
SELECT * FROM users WHERE github_id = $1 AND github_id != 0;

-- name: ListUsers :many
SELECT * FROM users ORDER BY ulid;

-- InsertUser deliberately omits invite_quota so new rows always get the
-- schema default; the quota is only ever changed via UpdateUserInviteQuota
-- (the admin verb). invited_by is set once here, at provisioning time.
-- name: InsertUser :exec
INSERT INTO users (
    ulid, handle, display_name, email, created_at, is_admin, disabled,
    github_id, github_login, github_avatar_url, github_installations,
    github_app_access_token, github_app_access_token_expires_at,
    github_app_refresh_token, github_app_refresh_token_expires_at, post_as_self,
    invited_by
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17);

-- UpdateUser writes the user's profile alone: handle, display name, email
-- (and created_at). Every other column has a writer of its own, so a
-- full-row write from a stale copy of the user cannot undo it: the GitHub
-- account (SetUserGitHubAccount), the admin and disabled flags
-- (SetUserAccess, a site admin's change), post_as_self, the GitHub App
-- installations and the GitHub App user tokens.
-- name: UpdateUser :execrows
UPDATE users SET
    handle = $1, display_name = $2, email = $3, created_at = $4
WHERE ulid = $5;

-- SetUserPostAsSelf records whether the server posts to GitHub as the user.
-- name: SetUserPostAsSelf :execrows
UPDATE users SET post_as_self = $1 WHERE ulid = $2;

-- SetUserGitHubInstallations replaces the GitHub App installations the
-- user connected (a JSON array of ids).
-- name: SetUserGitHubInstallations :execrows
UPDATE users SET github_installations = $1 WHERE ulid = $2;

-- SetUserGitHubAppTokens records the user's GitHub App user tokens, sealed,
-- and when they expire.
-- name: SetUserGitHubAppTokens :execrows
UPDATE users SET
    github_app_access_token = $1, github_app_access_token_expires_at = $2,
    github_app_refresh_token = $3, github_app_refresh_token_expires_at = $4
WHERE ulid = $5;

-- SetUserGitHubAccount records the user's GitHub account: its id, login
-- and avatar. The only write of those columns after InsertUser.
-- name: SetUserGitHubAccount :execrows
UPDATE users SET github_id = $1, github_login = $2, github_avatar_url = $3 WHERE ulid = $4;

-- name: CountAdmins :one
SELECT COUNT(*) FROM users WHERE is_admin = TRUE;

-- CountActiveAdminsExcept counts the admins who can sign in (not disabled),
-- leaving one user out: the last-admin guard of SetUserAccess's caller.
-- name: CountActiveAdminsExcept :one
SELECT COUNT(*) FROM users WHERE is_admin = TRUE AND disabled = FALSE AND ulid <> $1;

-- SetUserAccess sets a user's site admin and disabled flags: a site
-- admin's change, made in the transaction that checks the guard.
-- name: SetUserAccess :execrows
UPDATE users SET is_admin = $1, disabled = $2 WHERE ulid = $3;

-- CountUsers is the cheap total-account probe backing the signup user
-- cap (#249): a bare COUNT so per-request gate checks never materialize
-- user rows the way ListUsers does. Callers cache the result.
-- name: CountUsers :one
SELECT COUNT(*) FROM users;

-- UpdateUser (above) intentionally does NOT touch invite_quota or invited_by:
-- keeping them out of the full-row update means no existing write path can
-- clobber an admin-granted quota or the provisioning-time inviter record.
-- name: UpdateUserInviteQuota :execrows
UPDATE users SET invite_quota = $1 WHERE ulid = $2;

-- name: DeleteUser :execrows
DELETE FROM users WHERE ulid = $1;

-- SetUserChangelogSeenAt records when the user last opened the changelog.
-- Kept out of UpdateUser so no full-row write can roll it back.
-- name: SetUserChangelogSeenAt :execrows
UPDATE users SET changelog_seen_at = $1 WHERE ulid = $2;

-- SetUserGitHubPRQueue records how long imported GitHub PRs stay in the
-- user's queue. Kept out of UpdateUser so no full-row write can roll it back.
-- name: SetUserGitHubPRQueue :execrows
UPDATE users SET github_pr_queue = $1 WHERE ulid = $2;

-- SetUserCommitIdentity records the git author the user chose for the
-- commits the server writes for them ("" is the default). Kept out of
-- UpdateUser so no full-row write can roll it back.
-- name: SetUserCommitIdentity :execrows
UPDATE users SET commit_name = $1, commit_email = $2 WHERE ulid = $3;

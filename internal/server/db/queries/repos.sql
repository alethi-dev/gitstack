-- name: GetRepo :one
SELECT * FROM repos WHERE namespace = $1 AND name = $2;

-- name: ListRepos :many
SELECT * FROM repos ORDER BY namespace, name;

-- name: ListReposByNamespace :many
SELECT * FROM repos WHERE namespace = $1 ORDER BY name;

-- name: InsertRepo :exec
INSERT INTO repos (
    namespace, name, id, owner_ulid, created_at, visibility, default_branch,
    gh_owner, gh_repo, gh_repo_id, gh_installation_id, gh_mirror_enabled,
    gh_last_mirror_ref, gh_last_mirror_sha, gh_last_mirror_at, gh_last_mirror_error,
    allow_merge_commit, allow_squash_merge, allow_rebase_merge
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19);

-- name: DeleteRepo :execrows
DELETE FROM repos WHERE namespace = $1 AND name = $2;

-- name: SetRepoVisibility :execrows
UPDATE repos SET visibility = $1 WHERE namespace = $2 AND name = $3;

-- name: SetRepoGitHubLink :execrows
UPDATE repos SET
    gh_owner = $1, gh_repo = $2, gh_repo_id = $3, gh_installation_id = $4,
    gh_mirror_enabled = $5, gh_last_mirror_ref = $6, gh_last_mirror_sha = $7,
    gh_last_mirror_at = $8, gh_last_mirror_error = $9,
    allow_merge_commit = $10, allow_squash_merge = $11, allow_rebase_merge = $12
WHERE namespace = $13 AND name = $14;

-- name: SetRepoMirrorStatus :execrows
UPDATE repos SET
    gh_last_mirror_ref = $1, gh_last_mirror_sha = $2, gh_last_mirror_at = $3, gh_last_mirror_error = $4
WHERE namespace = $5 AND name = $6;

-- name: SetRepoGitHubStats :execrows
UPDATE repos SET gh_stars = $1, gh_public = $2, gh_stats_at = $3
WHERE namespace = $4 AND name = $5;

-- name: UpsertRepoMirrorRefStatus :exec
INSERT INTO repo_mirror_refs (namespace, name, ref, sha, at, error)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (namespace, name, ref) DO UPDATE SET
    sha = excluded.sha, at = excluded.at, error = excluded.error;

-- name: DeleteRepoMirrorRefStatus :exec
DELETE FROM repo_mirror_refs WHERE namespace = $1 AND name = $2 AND ref = $3;

-- name: ListRepoMirrorRefStatus :many
SELECT * FROM repo_mirror_refs WHERE namespace = $1 AND name = $2 ORDER BY ref;

-- name: ListAllRepoMirrorRefStatus :many
SELECT * FROM repo_mirror_refs ORDER BY namespace, name, ref;

-- name: GetRepoByGitHubRepoID :one
SELECT * FROM repos WHERE gh_repo_id = $1;

-- GitHubRepoLinkedElsewhere reports whether a repo other than ns/name is
-- linked to the GitHub repository gh_repo_id. A GitHub repository links to
-- one GitStack repo: webhooks find the repo by this id.
-- name: GitHubRepoLinkedElsewhere :one
SELECT EXISTS (
    SELECT 1 FROM repos
    WHERE gh_repo_id = sqlc.arg(gh_repo_id)::bigint
      AND NOT (namespace = sqlc.arg(namespace)::text AND name = sqlc.arg(name)::text)
);


-- CountRepos is the number of repos, for the usage ping's payload.
-- name: CountRepos :one
SELECT COUNT(*) FROM repos;

-- name: SetRepoTagline :execrows
UPDATE repos SET tagline = $1 WHERE namespace = $2 AND name = $3;

-- name: SetRepoIconVersion :execrows
UPDATE repos SET icon_version = $1 WHERE namespace = $2 AND name = $3;

-- name: UpsertRepoIcon :exec
INSERT INTO repo_icons (namespace, name, body) VALUES ($1, $2, $3)
ON CONFLICT (namespace, name) DO UPDATE SET body = excluded.body;

-- name: DeleteRepoIcon :exec
DELETE FROM repo_icons WHERE namespace = $1 AND name = $2;

-- name: GetRepoIcon :one
SELECT body FROM repo_icons WHERE namespace = $1 AND name = $2;

-- A repo with its grants by its id, as GetRepoWithGrants reads it by name.
-- name: GetRepoByIDWithGrants :many
SELECT sqlc.embed(r), g.user_ulid AS grant_user_ulid, g.role AS grant_role,
    EXISTS (SELECT 1 FROM repo_redirects AS d WHERE d.taken_by = r.id) AS took_over_name
FROM repos AS r
LEFT JOIN repo_grants AS g ON g.namespace = r.namespace AND g.name = r.name
    AND g.user_ulid IN (SELECT u.ulid FROM users AS u)
WHERE r.id = $1
ORDER BY g.user_ulid;

-- name: ListReposWithGrantsByIDs :many
-- The repos whose ids the list names, each with its grants: one row a
-- grant, and one row with null grant columns for a repo with none.
SELECT sqlc.embed(r), g.user_ulid AS grant_user_ulid, g.role AS grant_role
FROM repos AS r
LEFT JOIN repo_grants AS g ON g.namespace = r.namespace AND g.name = r.name
    AND g.user_ulid IN (SELECT u.ulid FROM users AS u)
WHERE r.id = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(ids)::json)))
ORDER BY r.id, g.user_ulid;

-- RenameRepo renames the repo with id within its namespace. The tables
-- keyed by name follow it through their ON UPDATE CASCADE.
-- name: RenameRepo :execrows
UPDATE repos SET name = sqlc.arg(new_name)::text WHERE id = sqlc.arg(id)::text;

-- name: SetRepoArchived :execrows
UPDATE repos SET archived_at = $1, archived_by = $2 WHERE namespace = $3 AND name = $4;

-- name: GetRepoRedirect :one
SELECT * FROM repo_redirects WHERE namespace = $1 AND name = $2;

-- UpsertRepoRedirect points the old name ns/name at the repo with id: it
-- redirects again, whatever the row held before.
-- name: UpsertRepoRedirect :exec
INSERT INTO repo_redirects (namespace, name, repo_id, created_at, taken_by)
VALUES ($1, $2, $3, $4, '')
ON CONFLICT (namespace, name) DO UPDATE SET
    repo_id = excluded.repo_id, created_at = excluded.created_at, taken_by = '';

-- TakeOverRepoRedirect ends the redirect of ns/name: the repo taker now
-- holds the name. A row that points at taker itself (a repo renamed back
-- to a name it had) goes instead, by DeleteOwnRepoRedirect.
-- name: TakeOverRepoRedirect :exec
UPDATE repo_redirects SET taken_by = sqlc.arg(taker)::text
WHERE namespace = sqlc.arg(namespace)::text AND name = sqlc.arg(name)::text
  AND repo_id <> sqlc.arg(taker)::text;

-- name: DeleteOwnRepoRedirect :exec
DELETE FROM repo_redirects WHERE namespace = $1 AND name = $2 AND repo_id = $3;

-- ListRepoRedirectsTakenBy lists the old names the repo with id took over,
-- with the current name of the repo each one pointed at.
-- name: ListRepoRedirectsTakenBy :many
SELECT d.namespace, d.name, d.repo_id, d.created_at, r.namespace AS repo_namespace, r.name AS repo_name
FROM repo_redirects AS d
JOIN repos AS r ON r.id = d.repo_id
WHERE d.taken_by = $1
ORDER BY d.namespace, d.name;

-- name: DeleteRepoRedirectsTakenBy :execrows
DELETE FROM repo_redirects WHERE taken_by = $1;

-- ReleaseRepoRedirectsOf hands back the old names the repo ns/name took
-- over, as it is deleted: no repo holds them then, so they redirect again.
-- name: ReleaseRepoRedirectsOf :exec
UPDATE repo_redirects SET taken_by = ''
WHERE taken_by IN (SELECT r.id FROM repos AS r WHERE r.namespace = sqlc.arg(namespace)::text AND r.name = sqlc.arg(name)::text);

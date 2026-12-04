-- Grants to users that no longer exist are left out: they grant nothing.
-- name: ListRepoGrants :many
SELECT g.user_ulid, g.role FROM repo_grants AS g
JOIN users AS u ON u.ulid = g.user_ulid
WHERE g.namespace = $1 AND g.name = $2
ORDER BY g.user_ulid;

-- name: ListAllRepoGrants :many
SELECT g.namespace, g.name, g.user_ulid, g.role FROM repo_grants AS g
JOIN users AS u ON u.ulid = g.user_ulid
ORDER BY g.namespace, g.name, g.user_ulid;

-- name: ListRepoGrantsByNamespace :many
SELECT g.name, g.user_ulid, g.role FROM repo_grants AS g
JOIN users AS u ON u.ulid = g.user_ulid
WHERE g.namespace = $1
ORDER BY g.name, g.user_ulid;

-- A repo with its grants, one row a grant (one row with no grant for a
-- repo that has none), as GetRepo and ListRepoGrants read them.
-- took_over_name: the repo holds a name a renamed repo had (repo_redirects).
-- name: GetRepoWithGrants :many
SELECT sqlc.embed(r), g.user_ulid AS grant_user_ulid, g.role AS grant_role,
    EXISTS (SELECT 1 FROM repo_redirects AS d WHERE d.taken_by = r.id) AS took_over_name
FROM repos AS r
LEFT JOIN repo_grants AS g ON g.namespace = r.namespace AND g.name = r.name
    AND g.user_ulid IN (SELECT u.ulid FROM users AS u)
WHERE r.namespace = $1 AND r.name = $2
ORDER BY g.user_ulid;

-- name: GetRepoByGitHubRepoIDWithGrants :many
SELECT sqlc.embed(r), g.user_ulid AS grant_user_ulid, g.role AS grant_role,
    EXISTS (SELECT 1 FROM repo_redirects AS d WHERE d.taken_by = r.id) AS took_over_name
FROM repos AS r
LEFT JOIN repo_grants AS g ON g.namespace = r.namespace AND g.name = r.name
    AND g.user_ulid IN (SELECT u.ulid FROM users AS u)
WHERE r.gh_repo_id = $1
ORDER BY g.user_ulid;

-- name: UpsertRepoGrant :exec
INSERT INTO repo_grants (namespace, name, user_ulid, role, created_at, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (namespace, name, user_ulid) DO UPDATE SET
    role = excluded.role, created_at = excluded.created_at, created_by = excluded.created_by;

-- name: DeleteRepoGrant :execrows
DELETE FROM repo_grants WHERE namespace = $1 AND name = $2 AND user_ulid = $3;

-- ListReposReachableByUser is every repo a user reaches by a name of their
-- own: repos they own, repos granted to them, and the repos of orgs they
-- belong to. One row a repo, with the facts the access policy reads: the
-- recorded owner, the user's grant role and their org role ('' for none).
-- The admin user page derives the effective role from them with authz.
-- name: ListReposReachableByUser :many
SELECT r.namespace, r.name, r.visibility, r.owner_ulid,
       COALESCE(g.role, '')::text AS grant_role,
       COALESCE(m.role, '')::text AS org_role
FROM repos AS r
LEFT JOIN repo_grants AS g
  ON g.namespace = r.namespace AND g.name = r.name AND g.user_ulid = sqlc.arg(user_ulid)
LEFT JOIN org_members AS m
  ON m.org_handle = r.namespace AND m.user_ulid = sqlc.arg(user_ulid)
WHERE r.owner_ulid = sqlc.arg(user_ulid)
   OR g.user_ulid IS NOT NULL
   OR m.user_ulid IS NOT NULL
ORDER BY r.namespace, r.name;

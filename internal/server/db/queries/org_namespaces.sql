-- name: GetOrgNamespaceByHandle :one
SELECT * FROM org_namespaces WHERE handle = $1;

-- name: ListOrgNamespaces :many
SELECT * FROM org_namespaces ORDER BY handle;

-- name: InsertOrgNamespace :exec
INSERT INTO org_namespaces (
    handle, github_owner, github_id, installation_id,
    display_name, avatar_url, created_by_ulid, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- DeleteOrgNamespace and the two deletes before it remove an org whose
-- last member's account is deleted; run all three in one transaction,
-- children first (org_members and org_member_removals reference the org).
-- name: DeleteOrgMemberRemovalsForOrg :exec
DELETE FROM org_member_removals WHERE org_handle = $1;

-- name: DeleteOrgMembersForOrg :exec
DELETE FROM org_members WHERE org_handle = $1;

-- name: DeleteOrgNamespace :exec
DELETE FROM org_namespaces WHERE handle = $1;

-- FillOrgNamespaceGitHubProfile records an org's GitHub avatar and id where
-- they are still unset, and only there: an org created before GitStack
-- passed them gets them once, and a set value is never overwritten.
-- name: FillOrgNamespaceGitHubProfile :execrows
UPDATE org_namespaces
SET avatar_url = CASE WHEN avatar_url = '' THEN sqlc.arg(avatar_url)::text ELSE avatar_url END,
    github_id = CASE WHEN github_id = 0 THEN sqlc.arg(github_id)::bigint ELSE github_id END
WHERE handle = sqlc.arg(handle)
  AND ((avatar_url = '' AND sqlc.arg(avatar_url)::text != '') OR (github_id = 0 AND sqlc.arg(github_id)::bigint != 0));

-- SetOrgNamespaceGitHubOwner records an org's current GitHub login after
-- GitHub renamed it. It writes only while the org's GitHub id is set and is
-- the id given, so a login is never moved onto another GitHub org.
-- name: SetOrgNamespaceGitHubOwner :execrows
UPDATE org_namespaces SET github_owner = sqlc.arg(github_owner)::text
WHERE handle = sqlc.arg(handle) AND github_id = sqlc.arg(github_id)::bigint AND github_id <> 0;

-- name: GetOrgMember :one
SELECT * FROM org_members WHERE org_handle = $1 AND user_ulid = $2;

-- name: ListOrgMembers :many
SELECT * FROM org_members WHERE org_handle = $1 ORDER BY user_ulid;

-- name: ListOrgHandlesForUser :many
SELECT org_handle FROM org_members WHERE user_ulid = $1 ORDER BY org_handle;

-- ListOrgMembershipsForUser feeds the per-request auth load that puts a
-- user's org roles onto users.User; it must stay a single indexed query
-- (idx_org_members_user).
-- name: ListOrgMembershipsForUser :many
SELECT org_handle, role FROM org_members WHERE user_ulid = $1 ORDER BY org_handle;

-- name: CountOrgMembers :one
SELECT COUNT(*) FROM org_members WHERE org_handle = $1;

-- CountOrgOwners exists so the owner-heal path can distinguish "org truly has
-- zero owners" from "the read failed": callers that decide a privilege write
-- from this count need the error, unlike the list queries whose store wrappers
-- swallow errors into empty results.
-- name: CountOrgOwners :one
SELECT COUNT(*) FROM org_members WHERE org_handle = $1 AND role = 'owner';

-- UpsertOrgMember is the automatic sync's insert. It is insert-or-ignore, so
-- sync never changes an existing member's role (role changes go through
-- SetOrgMemberRoleGuarded only), and it inserts nothing for a user an owner
-- or admin removed (a row in org_member_removals). The removal check is part
-- of the statement, so a sync racing a removal cannot slip the row back in.
-- The row it inserts is GitHub's (source 'github'), which GitHub may remove
-- again (DeleteGitHubOrgMember).
-- name: UpsertOrgMember :exec
INSERT INTO org_members (org_handle, user_ulid, role, created_at, source)
SELECT v.org_handle, v.user_ulid, v.role, v.created_at, 'github'
FROM (SELECT sqlc.arg(org_handle)::text AS org_handle,
             sqlc.arg(user_ulid)::text AS user_ulid,
             sqlc.arg(role)::text AS role,
             sqlc.arg(created_at)::text AS created_at) AS v
WHERE NOT EXISTS (
    SELECT 1 FROM org_member_removals AS r
    WHERE r.org_handle = v.org_handle AND r.user_ulid = v.user_ulid)
ON CONFLICT (org_handle, user_ulid) DO NOTHING;

-- SeedOrgOwner inserts the org creator as owner, promoting an existing row if
-- a concurrent member sync won the insert. Only the seeding/heal path may use
-- it: it is the one write that changes a role outside SetOrgMemberRoleGuarded.
-- (Keep this comment ASCII-only; sqlc miscomputes query offsets past
-- multibyte characters.)
-- The owner row is GitStack's own (source 'manual'), even when it promotes
-- a row the GitHub sync inserted.
-- name: SeedOrgOwner :exec
INSERT INTO org_members (org_handle, user_ulid, role, created_at, source)
VALUES ($1, $2, 'owner', $3, 'manual')
ON CONFLICT (org_handle, user_ulid) DO UPDATE SET role = excluded.role, source = 'manual';

-- name: DeleteOrgMember :exec
DELETE FROM org_members WHERE org_handle = $1 AND user_ulid = $2;

-- InsertOrgMember is the explicit-add variant of UpsertOrgMember: zero rows
-- affected means the membership already existed, so callers can refuse the
-- add instead of silently keeping the old role.
-- name: InsertOrgMember :execrows
INSERT INTO org_members (org_handle, user_ulid, role, created_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (org_handle, user_ulid) DO NOTHING;

-- The guarded writes fold the authorization checks into the statement itself
-- so guard and write are atomic: touching a row whose CURRENT role is owner
-- requires both an owner actor (actor_is_owner = 1, an integer compared against
-- 1) and another owner remaining, no matter
-- what any advisory pre-read observed. Zero rows affected means no such
-- member, or the guard blocked the write; callers disambiguate by re-reading.
-- A role an owner or admin set is their choice, so the row becomes GitStack's
-- own (source 'manual') and GitHub no longer removes it.
-- name: SetOrgMemberRoleGuarded :execrows
UPDATE org_members SET role = sqlc.arg(role), source = 'manual'
WHERE org_members.org_handle = sqlc.arg(org_handle) AND org_members.user_ulid = sqlc.arg(user_ulid)
  AND (org_members.role != 'owner'
       OR (sqlc.arg(actor_is_owner)::bigint = 1
           AND (SELECT COUNT(*) FROM org_members AS m2
                WHERE m2.org_handle = org_members.org_handle
                  AND m2.role = 'owner') > 1));

-- name: DeleteOrgMemberGuarded :execrows
DELETE FROM org_members
WHERE org_members.org_handle = sqlc.arg(org_handle) AND org_members.user_ulid = sqlc.arg(user_ulid)
  AND (org_members.role != 'owner'
       OR (sqlc.arg(actor_is_owner)::bigint = 1
           AND (SELECT COUNT(*) FROM org_members AS m2
                WHERE m2.org_handle = org_members.org_handle
                  AND m2.role = 'owner') > 1));

-- RecordOrgMemberRemoval marks a removal by an owner or admin so automatic
-- sync never re-adds the user. Re-removing refreshes the timestamp.
-- name: RecordOrgMemberRemoval :exec
INSERT INTO org_member_removals (org_handle, user_ulid, removed_at)
VALUES ($1, $2, $3)
ON CONFLICT (org_handle, user_ulid) DO UPDATE SET removed_at = excluded.removed_at;

-- HandOffOrgRepos passes the org repos user_ulid is the recorded owner of
-- (repos.owner_ulid: whoever created or imported them) to the org's
-- longest-standing owner. It runs in the same transaction as a membership
-- delete, so an org repo's recorded owner is always a current member: the
-- recorded owner has admin on the repo and counts as a repo owner in review
-- policy, which must end when they leave the org. An org with no owner left
-- keeps the old value (there is no one to hand it to).
-- name: HandOffOrgRepos :exec
UPDATE repos SET owner_ulid = (
    SELECT m.user_ulid FROM org_members AS m
    WHERE m.org_handle = sqlc.arg(org_handle) AND m.role = 'owner'
    ORDER BY m.created_at, m.user_ulid LIMIT 1)
WHERE repos.namespace = sqlc.arg(org_handle)
  AND repos.owner_ulid = sqlc.arg(user_ulid)
  AND EXISTS (
    SELECT 1 FROM org_members AS m
    WHERE m.org_handle = sqlc.arg(org_handle) AND m.role = 'owner');

-- ClearOrgMemberRemoval forgets a removal; only an explicit add calls it.
-- name: ClearOrgMemberRemoval :exec
DELETE FROM org_member_removals WHERE org_handle = $1 AND user_ulid = $2;

-- OrgMemberRemovalExists reports whether an owner or admin removed the user
-- from the org, which keeps automatic sync from adding them back.
-- name: OrgMemberRemovalExists :one
SELECT EXISTS (
    SELECT 1 FROM org_member_removals WHERE org_handle = $1 AND user_ulid = $2
);

-- DeleteGitHubOrgMember is GitHub's removal: it deletes the row only while it
-- is still the one the GitHub sync inserted (source 'github') and not an
-- owner's, so a member an owner or admin added, kept or promoted stays. It
-- records no removal: if GitHub later confirms the person an admin of the
-- org again, sync adds them back. Zero rows affected means there was nothing
-- of GitHub's to remove.
-- name: DeleteGitHubOrgMember :execrows
DELETE FROM org_members
WHERE org_handle = $1 AND user_ulid = $2
  AND source = 'github' AND role <> 'owner';

-- ListGitHubOrgMembers lists the rows GitHub may remove, for the sweep that
-- re-checks them; an empty user_ulid lists every user's.
-- name: ListGitHubOrgMembers :many
SELECT * FROM org_members
WHERE source = 'github' AND role <> 'owner'
  AND (sqlc.arg(user_ulid)::text = '' OR user_ulid = sqlc.arg(user_ulid)::text)
ORDER BY user_ulid, org_handle;

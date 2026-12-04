-- name: InsertAdminAudit :exec
INSERT INTO admin_audit (id, actor_ulid, action, target_type, target_id, args, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ListAdminAudit :many
SELECT * FROM admin_audit
WHERE actor_ulid = COALESCE(sqlc.narg(actor)::text, actor_ulid)
  AND target_id = COALESCE(sqlc.narg(target)::text, target_id)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(lim)::bigint OFFSET sqlc.arg(off)::bigint;

-- name: ListServerSettings :many
SELECT * FROM server_settings ORDER BY name;

-- name: UpsertServerSetting :exec
INSERT INTO server_settings (name, value, sealed, updated_at, updated_by)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (name) DO UPDATE SET
    value = excluded.value, sealed = excluded.sealed,
    updated_at = excluded.updated_at, updated_by = excluded.updated_by;

-- InsertServerSettingIfAbsent writes a setting only when it has no row,
-- for a value the server makes once (the instance id).
-- name: InsertServerSettingIfAbsent :exec
INSERT INTO server_settings (name, value, sealed, updated_at, updated_by)
VALUES ($1, $2, $3, $4, '')
ON CONFLICT (name) DO NOTHING;

-- name: DeleteServerSetting :exec
DELETE FROM server_settings WHERE name = $1;

-- name: GetServerSetting :one
SELECT * FROM server_settings WHERE name = $1;

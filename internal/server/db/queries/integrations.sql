-- name: InsertIntegration :exec
INSERT INTO integrations (id, repo_id, connection_id, kind, job, remote_id, settings_json,
                          secrets_sealed, status, status_detail, created_by, secret_by, created_at, updated_at,
                          name, timeout_seconds)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'active', '', $9, $9, $10, $10, sqlc.arg(name), sqlc.arg(timeout_seconds));

-- name: GetIntegration :one
SELECT * FROM integrations WHERE id = $1;

-- name: ListRepoIntegrations :many
SELECT * FROM integrations WHERE repo_id = $1 ORDER BY created_at ASC, id ASC;

-- name: ListIntegrationsByKind :many
-- Every integration of one connector kind, for the poll of open runs.
SELECT * FROM integrations WHERE kind = $1 ORDER BY id ASC;

-- name: DeleteIntegration :execrows
DELETE FROM integrations WHERE id = $1;

-- name: SetIntegrationStatus :exec
UPDATE integrations SET status = $2, status_detail = $3, updated_at = $4 WHERE id = $1;

-- name: SetIntegrationSettings :execrows
UPDATE integrations SET settings_json = $2, updated_at = $3 WHERE id = $1;

-- name: SetIntegrationBuilder :execrows
-- A builder's name and timeout, which its repo's owners edit.
UPDATE integrations SET name = sqlc.arg(name), timeout_seconds = sqlc.arg(timeout_seconds), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id);

-- name: SetIntegrationConfig :execrows
-- A builder's settings and the remote id they point at, as its connector
-- validated them again.
UPDATE integrations SET settings_json = sqlc.arg(settings_json), remote_id = sqlc.arg(remote_id), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id);

-- name: SetIntegrationSecrets :exec
-- secret_by is who made the new secrets.
UPDATE integrations SET secrets_sealed = $2, secret_by = $3, updated_at = $4 WHERE id = $1;

-- name: NoteIntegrationEvent :exec
-- A verified delivery from the service, which also says the integration
-- works.
UPDATE integrations SET last_event_at = $2 WHERE id = $1 AND last_event_at < $2;

-- name: RecountRepoCIIntegrations :exec
UPDATE repos SET ci_integrations = (
    SELECT count(*) FROM integrations i WHERE i.repo_id = repos.id AND i.job = 'ci'
) WHERE repos.id = sqlc.arg(repo_id);

-- name: InsertIntegrationToken :exec
INSERT INTO integration_tokens (id, integration_id, kind, hash, created_by, created_at, scopes, branches)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: DeleteIntegrationTokens :exec
-- Retires an integration's tokens of one kind, when a new one replaces
-- them.
DELETE FROM integration_tokens WHERE integration_id = $1 AND kind = $2;

-- name: GetIntegrationTokenByHash :one
SELECT * FROM integration_tokens WHERE hash = $1;

-- name: ListIntegrationTokens :many
SELECT * FROM integration_tokens WHERE integration_id = $1 ORDER BY created_at ASC, id ASC;

-- name: GetIntegrationTokenOfKind :one
-- An integration's token of one kind (it has at most one).
SELECT * FROM integration_tokens WHERE integration_id = $1 AND kind = $2;

-- name: TouchIntegrationToken :exec
UPDATE integration_tokens SET last_used_at = $2 WHERE id = $1 AND last_used_at < $2;

-- name: GetRepoNameByID :one
-- The current name of the repo an integration points at by id.
SELECT namespace, name FROM repos WHERE id = $1;

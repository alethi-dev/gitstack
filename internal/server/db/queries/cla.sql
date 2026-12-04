-- name: InsertCLAAgreement :exec
-- Agreeing twice keeps the first record.
INSERT INTO cla_agreements (namespace, name, user_ulid, blob_sha, agreed_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (namespace, name, user_ulid, blob_sha) DO NOTHING;

-- name: GetCLAAgreement :one
SELECT agreed_at FROM cla_agreements
WHERE namespace = $1 AND name = $2 AND user_ulid = $3 AND blob_sha = $4;

-- name: DeleteCLAAgreementsForUser :exec
DELETE FROM cla_agreements WHERE user_ulid = $1;

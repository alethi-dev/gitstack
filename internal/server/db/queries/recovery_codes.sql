-- Account recovery codes (migration 00006).

-- name: InsertRecoveryCode :exec
INSERT INTO recovery_codes (user_ulid, code_hash, created_at)
VALUES ($1, $2, $3);

-- DeleteRecoveryCodesByUser drops a user's set, used codes included, so a
-- new set replaces the one before it.
-- name: DeleteRecoveryCodesByUser :execrows
DELETE FROM recovery_codes WHERE user_ulid = $1;

-- ConsumeRecoveryCode spends a code in one statement: it matches only an
-- unused code of the user's, and marks it used. No row means the code is
-- wrong or already spent, which the caller answers alike.
-- name: ConsumeRecoveryCode :execrows
UPDATE recovery_codes SET used_at = sqlc.arg(used_at)
WHERE user_ulid = sqlc.arg(user_ulid) AND code_hash = sqlc.arg(code_hash) AND used_at = '';

-- CountUnusedRecoveryCode is 1 when the code is an unused code of the
-- user's, 0 otherwise. It spends nothing.
-- name: CountUnusedRecoveryCode :one
SELECT count(*) FROM recovery_codes
WHERE user_ulid = $1 AND code_hash = $2 AND used_at = '';

-- RecoveryCodeStatus is a user's set: how many codes it has, how many are
-- unused, and when it was made ('' for no set).
-- name: RecoveryCodeStatus :one
SELECT count(*) AS total,
       count(*) FILTER (WHERE used_at = '') AS unused,
       coalesce(min(created_at), '')::text AS created_at
FROM recovery_codes WHERE user_ulid = $1;

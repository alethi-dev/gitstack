-- Contact emails and the links that confirm a new address (migration
-- 00013_contact_email.sql). now is the caller's clock.

-- name: GetContactEmail :one
SELECT email FROM user_contact_emails WHERE user_ulid = $1;

-- name: SetContactEmail :exec
INSERT INTO user_contact_emails (user_ulid, email, chosen_at)
VALUES (sqlc.arg(user_ulid), sqlc.arg(email), sqlc.arg(now)::timestamptz)
ON CONFLICT (user_ulid) DO UPDATE SET
    email = excluded.email,
    chosen_at = excluded.chosen_at;

-- name: ClearContactEmail :exec
DELETE FROM user_contact_emails WHERE user_ulid = $1;

-- name: CountEmailConfirmationsByUser :one
-- Links sent for the user since since: the per-user rate limit.
SELECT count(*) FROM email_confirmations
WHERE user_ulid = sqlc.arg(user_ulid) AND created_at > sqlc.arg(since)::timestamptz;

-- name: CountEmailConfirmationsByEmail :one
-- Links sent to the address since since, for any user: the per-address
-- rate limit.
SELECT count(*) FROM email_confirmations
WHERE email = sqlc.arg(email) AND created_at > sqlc.arg(since)::timestamptz;

-- name: SpendEmailConfirmations :exec
-- Spends the user's unused links for the address, so only the newest one
-- works.
UPDATE email_confirmations SET used_at = sqlc.arg(now)::timestamptz
WHERE user_ulid = sqlc.arg(user_ulid) AND email = sqlc.arg(email) AND used_at IS NULL;

-- name: InsertEmailConfirmation :exec
INSERT INTO email_confirmations (token_hash, user_ulid, email, created_at, expires_at)
VALUES (sqlc.arg(token_hash), sqlc.arg(user_ulid), sqlc.arg(email),
        sqlc.arg(now)::timestamptz, sqlc.arg(expires_at)::timestamptz);

-- name: UseEmailConfirmation :one
-- Spends the token in one statement: only an unused, unexpired token of
-- the user's matches, so a token confirms once. No row means wrong,
-- expired, spent or another user's, which the caller answers alike.
UPDATE email_confirmations SET used_at = sqlc.arg(now)::timestamptz
WHERE token_hash = sqlc.arg(token_hash) AND user_ulid = sqlc.arg(user_ulid)
  AND used_at IS NULL AND expires_at > sqlc.arg(now)::timestamptz
RETURNING email;

-- name: PeekEmailConfirmation :one
-- The address a live token of the user's would confirm, spending nothing:
-- the confirm page shows it before the person confirms.
SELECT email FROM email_confirmations
WHERE token_hash = sqlc.arg(token_hash) AND user_ulid = sqlc.arg(user_ulid)
  AND used_at IS NULL AND expires_at > sqlc.arg(now)::timestamptz;

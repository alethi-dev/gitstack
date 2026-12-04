-- name: ListUserEmails :many
-- One user's verified emails, for their settings page and for matching
-- their commits.
SELECT email, source, verified_at FROM user_emails
WHERE user_ulid = $1
ORDER BY email;

-- name: ListAllUserEmails :many
-- Every user's verified emails, for matching commit authors to users. An
-- email an OIDC provider verified (source 'oidc:<issuer>') is left out when
-- another user holds the same address from GitHub, as a verified email or
-- as their account email: the GitHub-verified holder keeps it, rather than
-- both losing it to the collision.
SELECT e.user_ulid, e.email FROM user_emails e
WHERE e.source NOT LIKE 'oidc:%' OR NOT EXISTS (
    SELECT 1 FROM user_emails g
    WHERE g.email = e.email AND g.user_ulid != e.user_ulid AND g.source NOT LIKE 'oidc:%'
    UNION ALL
    SELECT 1 FROM users u
    WHERE u.email != '' AND lower(u.email) = e.email AND u.ulid != e.user_ulid
);

-- name: DeleteUserEmailsBySource :exec
-- Drops one source's emails for a user before that source's list is
-- written again.
DELETE FROM user_emails WHERE user_ulid = $1 AND source = $2;

-- name: UpsertUserEmail :exec
-- An address the user confirmed by link (source 'confirmed') keeps that
-- source when GitHub lists it too, so dropping it on GitHub later does not
-- drop it here.
INSERT INTO user_emails (user_ulid, email, source, verified_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (user_ulid, email) DO UPDATE SET
    source = CASE WHEN user_emails.source = 'confirmed' THEN user_emails.source ELSE excluded.source END,
    verified_at = excluded.verified_at;

-- name: InsertUserEmailIfAbsent :exec
-- Stores an email an OIDC provider verified unless the user has the
-- address already from another source, which keeps its own row.
INSERT INTO user_emails (user_ulid, email, source, verified_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (user_ulid, email) DO NOTHING;

-- name: DeleteOIDCEmailsExcept :execrows
-- Drops the emails of every OIDC provider but the one source kept ('' keeps
-- none): a provider no longer trusted for emails, or no longer configured.
DELETE FROM user_emails
WHERE source LIKE 'oidc:%' AND source != sqlc.arg(keep);

-- name: RenameUserEmailSource :execrows
-- Moves one source's emails to another (an OIDC issuer rewrite).
UPDATE user_emails SET source = sqlc.arg(to_source)
WHERE source = sqlc.arg(from_source);

-- name: EmailHeldByOthers :one
-- Whether a user other than user_ulid holds email (lowercased), as a
-- verified email or as their account email. Another user's email from an
-- OIDC provider (source 'oidc:<issuer>') counts only when user_ulid holds
-- the address from that kind of source alone: a GitHub-verified holder
-- keeps the address against a provider's claim to it.
SELECT EXISTS (
    SELECT 1 FROM user_emails
    WHERE user_emails.email = sqlc.arg(email) AND user_emails.user_ulid != sqlc.arg(user_ulid)
      AND user_emails.source NOT LIKE 'oidc:%'
    UNION ALL
    SELECT 1 FROM users
    WHERE users.email != '' AND lower(users.email) = sqlc.arg(email) AND users.ulid != sqlc.arg(user_ulid)
    UNION ALL
    SELECT 1 FROM user_emails o
    WHERE o.email = sqlc.arg(email) AND o.user_ulid != sqlc.arg(user_ulid) AND o.source LIKE 'oidc:%'
      AND NOT EXISTS (
          SELECT 1 FROM user_emails m
          WHERE m.email = sqlc.arg(email) AND m.user_ulid = sqlc.arg(user_ulid) AND m.source NOT LIKE 'oidc:%'
      )
      AND NOT EXISTS (
          SELECT 1 FROM users me
          WHERE me.ulid = sqlc.arg(user_ulid) AND me.email != '' AND lower(me.email) = sqlc.arg(email)
      )
);

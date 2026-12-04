-- GetUserByIdentity is the user who signs in with the identity: a row of
-- identities (migration 00002), keyed by (method, provider, subject).
-- name: GetUserByIdentity :one
SELECT * FROM users WHERE ulid = (
    SELECT user_ulid FROM identities
    WHERE method = sqlc.arg(method) AND provider = sqlc.arg(provider) AND subject = sqlc.arg(subject)
);

-- name: GetIdentity :one
SELECT * FROM identities
WHERE method = $1 AND provider = $2 AND subject = $3;

-- ListIdentitiesByUser is one user's identities, oldest first.
-- name: ListIdentitiesByUser :many
SELECT * FROM identities
WHERE user_ulid = $1
ORDER BY created_at, method, provider, subject;

-- name: InsertIdentity :exec
INSERT INTO identities (user_ulid, method, provider, subject, name, credential, created_at, last_used_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- DeleteIdentity removes one of the user's identities; another user's
-- identity with the same key is left alone.
-- name: DeleteIdentity :execrows
DELETE FROM identities
WHERE user_ulid = $1 AND method = $2 AND provider = $3 AND subject = $4;

-- TouchIdentity records a sign-in with the identity.
-- name: TouchIdentity :execrows
UPDATE identities SET last_used_at = $1
WHERE method = $2 AND provider = $3 AND subject = $4;

-- SetIdentityCredential replaces one of the user's passkey credentials:
-- its signature counter after a sign-in, or the lock a clone warning sets.
-- name: SetIdentityCredential :execrows
UPDATE identities SET credential = $1
WHERE user_ulid = $2 AND method = $3 AND provider = $4 AND subject = $5;

-- RenameIdentity sets the label of one of the user's identities.
-- name: RenameIdentity :execrows
UPDATE identities SET name = $1
WHERE user_ulid = $2 AND method = $3 AND provider = $4 AND subject = $5;

-- CountOIDCIdentitiesAt counts the OIDC identities at one issuer and the
-- users who hold them.
-- name: CountOIDCIdentitiesAt :one
SELECT count(*) AS identities, count(DISTINCT user_ulid) AS holders
FROM identities
WHERE method = 'oidc' AND provider = $1;

-- CountOIDCSubjectCollisions counts the subjects at from_provider that an
-- identity at to_provider already has: moving them would collide.
-- name: CountOIDCSubjectCollisions :one
SELECT count(*) FROM identities f
JOIN identities t ON t.method = 'oidc' AND t.provider = sqlc.arg(to_provider) AND t.subject = f.subject
WHERE f.method = 'oidc' AND f.provider = sqlc.arg(from_provider);

-- MoveOIDCIdentities moves every OIDC identity at one issuer to another
-- (gsadmin oidc rewrite-issuer, after the operator confirms the provider
-- and its subjects are the same).
-- name: MoveOIDCIdentities :execrows
UPDATE identities SET provider = sqlc.arg(to_provider)
WHERE method = 'oidc' AND provider = sqlc.arg(from_provider);

-- ListIdentityUses is each user's sign-in methods with when each was last
-- used, for the admin users table: no credentials, no subjects.
-- name: ListIdentityUses :many
SELECT user_ulid, method, CAST(max(last_used_at) AS text) AS last_used_at
FROM identities
GROUP BY user_ulid, method
ORDER BY user_ulid, method;

-- Session ids at rest (docs/design/2026-10-30-app-tables-to-postgres.md,
-- "Session ids at rest"): sessions.id held the gs_session cookie value, so
-- a read of the table could sign in as anyone with a live session. The
-- sessions store now keys the table by sessions.Key(cookie), which is
-- auth.HashToken: 'sha256:' and the lowercase hex sha256 of the value's
-- UTF-8 bytes. This rewrites every row to that key in place, so every
-- browser stays signed in across the deploy. The guard skips a row already
-- in that form (a cookie value is base64url and never holds a colon).
--
-- A build from before this migration looks sessions up by the cookie
-- value, so a rollback past it signs every browser out. Down cannot undo
-- a hash: it deletes the hashed rows, which an older build could never
-- match.

-- +goose Up
UPDATE sessions SET id = 'sha256:' || encode(sha256(convert_to(id, 'UTF8')), 'hex')
WHERE id NOT LIKE 'sha256:%';

-- +goose Down
DELETE FROM sessions WHERE id LIKE 'sha256:%';

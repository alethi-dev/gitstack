-- When a session's user last proved who they are, and what the session may
-- reach (docs/design/2026-11-01-sign-in.md, "Data model" and "Sessions,
-- re-authentication, and what revokes what").
--
-- authed_at is unix seconds: set at sign-in and at re-authentication, read
-- by the actions that need a recent one (approving a gs login). Sessions
-- from before this migration get 0, so they keep working and re-authenticate
-- once before such an action.
--
-- restricted is '' or 'recovery': a recovery link's session reaches only
-- the recovery page until a method is added (stack 13). Nothing writes
-- 'recovery' yet.

-- +goose Up
ALTER TABLE sessions ADD COLUMN authed_at bigint NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN restricted text COLLATE "C" NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE sessions DROP COLUMN restricted;
ALTER TABLE sessions DROP COLUMN authed_at;

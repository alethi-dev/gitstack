-- Integration token scopes (docs/design/2026-10-03-connectors.md, CI
-- without GitHub Actions, item 3). scopes is the comma-separated rights
-- the owner chose when making the token, all limited to its one repo:
-- fetch (every token), checks, tags, branches and comment. branches is
-- the comma-separated globs a token with the branches scope may push.
--
-- It only adds columns with defaults that keep today's tokens fetch-only.
-- A build from before it never reads them, so it runs safely beside this
-- schema.

-- +goose Up
ALTER TABLE integration_tokens ADD COLUMN scopes text COLLATE "C" NOT NULL DEFAULT 'fetch';
ALTER TABLE integration_tokens ADD COLUMN branches text COLLATE "C" NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE integration_tokens DROP COLUMN branches;
ALTER TABLE integration_tokens DROP COLUMN scopes;

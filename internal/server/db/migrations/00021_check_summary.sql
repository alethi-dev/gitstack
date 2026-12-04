-- checks.summary: one short line a builder reports with a check through
-- the checks API (docs/design/2026-10-03-connectors.md, CI without GitHub
-- Actions, item 2), such as "12 failed of 340".
--
-- It only adds a column with a default. A build from before it never
-- reads it, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE checks ADD COLUMN summary text COLLATE "C" NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE checks DROP COLUMN summary;

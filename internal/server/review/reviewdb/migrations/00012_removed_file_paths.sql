-- The path of each file a history rewrite removed
-- (docs/design/2026-12-26-rewrite-landed-history.md, Keeping it out), so the
-- page that lets one back in, and the record of it, can name the file.
--
-- It is null for a rewrite from before this. A build from before it never
-- reads or writes the column, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE repo_removed_blobs ADD COLUMN path text;

-- +goose Down
ALTER TABLE repo_removed_blobs DROP COLUMN path;

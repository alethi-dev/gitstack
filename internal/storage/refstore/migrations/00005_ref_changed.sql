-- When each ref row last changed. The tombstone cleanup drops the rows of
-- deleted refs once they are a week old and raises tombstone_horizon past
-- them (docs/design/2026-10-17-cloud-storage.md, "Compaction", tombstones).
-- Commit stamps it with clock_timestamp() under the repo's row lock, so
-- stamps rise with versions.

-- +goose Up
ALTER TABLE repo_refs ADD COLUMN changed timestamptz NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE repo_refs DROP COLUMN changed;

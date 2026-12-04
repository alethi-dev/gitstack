-- When each pack row was added, and when compaction replaced it: compaction
-- merges only packs older than an hour, and the tombstone cleanup deletes a
-- replaced pack's files a week after the swap
-- (docs/design/2026-10-17-cloud-storage.md, "Compaction").

-- +goose Up
ALTER TABLE repo_packs ADD COLUMN added timestamptz NOT NULL DEFAULT now();
ALTER TABLE repo_packs ADD COLUMN replaced_at timestamptz;

-- +goose Down
ALTER TABLE repo_packs DROP COLUMN replaced_at;
ALTER TABLE repo_packs DROP COLUMN added;

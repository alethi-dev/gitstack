-- When the purge finished deleting a purged repo's bucket files
-- (docs/design/2026-10-17-cloud-storage.md, "Deletion safety"). The purge
-- deletes the repo's rows first, in the transaction that inserts its
-- repo_purged row, and only then its files under repos/<repo_id>/, so a
-- purge that dies in between leaves files_deleted_at NULL and the next
-- purge pass finishes it. Repo ids are never reused, so everything under a
-- purged id's prefix is that repo's. Rows from before this column are
-- NULL too: the next pass looks at their prefixes once.

-- +goose Up
ALTER TABLE repo_purged ADD COLUMN files_deleted_at timestamptz;

-- +goose Down
ALTER TABLE repo_purged DROP COLUMN files_deleted_at;

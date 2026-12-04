-- Every repo the purge removed (docs/design/2026-10-17-cloud-storage.md,
-- "Repo create, import and delete"). The purge writes the row in the
-- transaction that deletes the repo's other rows. The orphan sweep deletes
-- the files of a repo with no repo_state row only when this table has it,
-- so a database that never knew a repo (empty, restored, another
-- environment's) can never wipe its files. CreateRepo refuses an id
-- listed here. No foreign key: the repo_state row is gone.

-- +goose Up
CREATE TABLE repo_purged (
    repo_id   text PRIMARY KEY,
    purged_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE repo_purged;

-- What keeps the deleting jobs (the orphan sweep, tombstone cleanup, the
-- purge) from deleting what they must not
-- (docs/design/2026-10-17-cloud-storage.md, "Orphaned uploads").

-- +goose Up

-- Every pack upload that has started and not committed: the evidence the
-- orphan sweep needs before it may delete a file. An uploader writes the
-- row, under the repo's row lock, before it puts the file; the commit that
-- records the pack deletes it in the same transaction. A bucket file with
-- no row here and no repo_packs row is not an orphan the sweep knows of,
-- and is never deleted: a database that never saw the upload (empty,
-- restored, another environment's) has no evidence to delete with.
CREATE TABLE repo_pack_uploads (
    repo_id text NOT NULL REFERENCES repo_state (repo_id),
    file    text NOT NULL,
    started timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repo_id, file)
);

-- Bucket files the orphan sweep deleted, or is about to. The sweep records
-- a file here under the repo's row lock, and only while no repo_packs row
-- names it, before it deletes the file; Commit and compaction's swap refuse
-- a pack named here. An upload whose transaction comes after the sweep
-- looked (a server stalled between its upload and its commit) is then
-- refused instead of committing a row for a file that is gone.
CREATE TABLE repo_pack_sweeps (
    repo_id text NOT NULL REFERENCES repo_state (repo_id),
    file    text NOT NULL,
    swept   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repo_id, file)
);

-- The bucket this database owns. The bucket holds the same id in a marker
-- file, and every deleting job checks the two match before it deletes
-- anything, so a database pointed at another environment's bucket (or a
-- bucket at another database: a wrong URL, a fresh or restored database)
-- deletes nothing. One row at most.
CREATE TABLE storage_binding (
    one     boolean PRIMARY KEY DEFAULT true CHECK (one),
    bucket  text NOT NULL,
    created timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE storage_binding;
DROP TABLE repo_pack_sweeps;
DROP TABLE repo_pack_uploads;

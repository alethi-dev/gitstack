-- When each daily storage job last ran (docs/design/2026-10-17-cloud-
-- storage.md): the bucket audit (Deletion safety, rule 7), the full
-- integrity check (Integrity checks), and the deleting jobs: the orphan
-- sweep, the tombstone cleanup and the purge. Each job looks at start and
-- hourly and runs once more than a day has passed since its row's last
-- run, so a server that restarts more often than daily still runs it
-- daily, and two servers never both run it the same day. One row per
-- job, made here.
--
-- The audit's row starts from storage_audit (00014), which nothing reads
-- any more. It stays so that the release before this one, which reads
-- it, still audits after a rollback; a later migration drops it.

-- +goose Up
CREATE TABLE storage_schedule (
    name     text PRIMARY KEY,
    last_run timestamptz         -- null: never; the job runs at its next look
);
INSERT INTO storage_schedule (name, last_run) VALUES
    ('audit', (SELECT last_run FROM storage_audit LIMIT 1)),
    ('full_check', NULL),
    ('orphan_sweep', NULL),
    ('tombstones', NULL),
    ('purge', NULL);

-- +goose Down
DROP TABLE storage_schedule;

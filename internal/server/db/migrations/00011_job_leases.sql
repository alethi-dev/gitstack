-- Cluster jobs on more than one server (docs/design/2026-11-15-no-volume.md,
-- "The one hard part: two servers at once"): a jobs.Cluster job (a billing
-- reconcile, the automerge sweep, the GitHub poll) must run on one server
-- of the deployment, and a deploy runs two for a few minutes. A server
-- runs such a job only while it holds the job's row here: holder is the
-- process (jobs.Leased), and a row whose expires_at has passed is free to
-- take, so a holder that dies loses its jobs within the lease's TTL.
--
-- It only adds a table. A build from before it runs every job itself and
-- never reads it, so it runs safely beside this schema (the job may then
-- run on both servers for the minutes of that one deploy, as it always
-- has).

-- +goose Up
CREATE TABLE job_leases (
    name       text COLLATE "C" PRIMARY KEY,
    holder     text COLLATE "C" NOT NULL,
    expires_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE job_leases;

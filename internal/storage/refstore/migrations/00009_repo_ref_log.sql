-- The hook change log, the shadow's record mode
-- (docs/design/2026-10-17-cloud-storage.md, "Shadow mode", "Recording").
-- With GITSTACK_STORAGE_HOOKLOG=on every live server git command runs a
-- reference-transaction hook that only records: each ref line it sees
-- lands here, off the request path. The shadow compares what its copies
-- observe on the volume with these rows; a ref change no committed row
-- explains is a writer that bypasses git's ref transactions, which the
-- hook would never see after the flip. Nothing decides a write from these
-- tables.

-- +goose Up

-- Every ref line the hook saw, kept for a bounded window (the shadow
-- prunes rows older than 14 days).
CREATE TABLE repo_ref_log (
    seq        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo_id    text NOT NULL,         -- '' when the git dir is no repo's (a temporary clone)
    ref        text NOT NULL,
    old        text,                  -- null: the ref was absent
    new        text,                  -- null: the ref is deleted
    phase      text NOT NULL,         -- prepared, committed or aborted
    git_dir    text NOT NULL,         -- the hook's git common dir
    command_id text NOT NULL,         -- <git subcommand>-<id>, one per git process
    at         timestamptz NOT NULL   -- when the server received the line
);
CREATE INDEX repo_ref_log_repo_ref ON repo_ref_log (repo_id, ref, at);
CREATE INDEX repo_ref_log_at ON repo_ref_log (at);

-- Hook calls whose lines were lost: the hook could not reach the server
-- (source hook, from its spool file), or the server could not keep them
-- (source server: its buffer was full while Postgres was away).
CREATE TABLE repo_ref_log_gaps (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo_id text NOT NULL,            -- '' when unknown
    git_dir text NOT NULL,
    phase   text NOT NULL,
    lines   integer NOT NULL,
    source  text NOT NULL,
    at      timestamptz NOT NULL
);
CREATE INDEX repo_ref_log_gaps_at ON repo_ref_log_gaps (at);

-- Ref changes a shadow copy saw on the volume with no committed hook-log
-- row to explain them: the evidence the flip waits on (zero over weeks of
-- real use). kind is missed, or unverified when the log had a gap for
-- the repo in the same window, so the hook may have seen the change and
-- lost the line. Kept, not pruned.
CREATE TABLE repo_ref_log_missed (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind    text NOT NULL,            -- missed or unverified
    repo_id text NOT NULL,
    name    text NOT NULL,            -- ns/name at the time, '' when unknown
    ref     text NOT NULL,
    old     text,
    new     text,
    writer  text NOT NULL,            -- the likely writer, '' when unknown
    detail  text NOT NULL,
    seen    timestamptz NOT NULL
);
CREATE INDEX repo_ref_log_missed_repo ON repo_ref_log_missed (repo_id, seen);

-- +goose Down
DROP TABLE repo_ref_log_missed;
DROP TABLE repo_ref_log_gaps;
DROP TABLE repo_ref_log;

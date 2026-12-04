-- The hook change log (00009), the shadow's record mode: nothing reads or
-- writes repo_ref_log, repo_ref_log_gaps or repo_ref_log_missed since
-- batch B of docs/design/2026-11-15-no-volume.md deleted the shadow and
-- its hook log. A build from before batch B (934f7ff and older) reads
-- them for its storage health reading, which then fails every minute and
-- raises the down alarm, and for its doctor and explain views; git, the
-- app and review data are unaffected. The down makes them again as 00009
-- did, empty.

-- +goose Up
DROP TABLE repo_ref_log_missed;
DROP TABLE repo_ref_log_gaps;
DROP TABLE repo_ref_log;

-- +goose Down
CREATE TABLE repo_ref_log (
    seq        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo_id    text NOT NULL,
    ref        text NOT NULL,
    old        text,
    new        text,
    phase      text NOT NULL,
    git_dir    text NOT NULL,
    command_id text NOT NULL,
    at         timestamptz NOT NULL
);
CREATE INDEX repo_ref_log_repo_ref ON repo_ref_log (repo_id, ref, at);
CREATE INDEX repo_ref_log_at ON repo_ref_log (at);

CREATE TABLE repo_ref_log_gaps (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo_id text NOT NULL,
    git_dir text NOT NULL,
    phase   text NOT NULL,
    lines   integer NOT NULL,
    source  text NOT NULL,
    at      timestamptz NOT NULL
);
CREATE INDEX repo_ref_log_gaps_at ON repo_ref_log_gaps (at);

CREATE TABLE repo_ref_log_missed (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind    text NOT NULL,
    repo_id text NOT NULL,
    name    text NOT NULL,
    ref     text NOT NULL,
    old     text,
    new     text,
    writer  text NOT NULL,
    detail  text NOT NULL,
    seen    timestamptz NOT NULL
);
CREATE INDEX repo_ref_log_missed_repo ON repo_ref_log_missed (repo_id, seen);

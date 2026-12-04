-- Ref changes the commit step saw go wrong in a way that may have lost
-- data: today, a delete that committed in Postgres while git kept the ref
-- in the cache (housekeeping run with hooks on). The truth is never
-- patched from a cache; a row here is for an operator, and the integrity
-- check fails while any row is unresolved.

-- +goose Up
CREATE TABLE repo_ref_anomalies (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo_id     text NOT NULL REFERENCES repo_state (repo_id),
    name        text NOT NULL,
    old_target  text,                  -- the value the cache still holds
    kind        text NOT NULL,
    detail      text NOT NULL,
    seen        timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz
);
CREATE INDEX repo_ref_anomalies_open ON repo_ref_anomalies (repo_id) WHERE resolved_at IS NULL;

-- +goose Down
DROP TABLE repo_ref_anomalies;

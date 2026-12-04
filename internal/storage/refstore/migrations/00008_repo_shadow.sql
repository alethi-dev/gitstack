-- The shadow copy's record of each repo (docs/design/2026-10-17-cloud-storage.md,
-- "Shadow mode"): when the volume repo was last copied in, and the last
-- failure of each kind, for the operator's status view. Nothing decides a
-- write from it. A repo copied for the first time has no repo_state row
-- yet when a copy can fail, so there is no foreign key; the purge deletes
-- the row with the repo's others.

-- +goose Up
CREATE TABLE repo_shadow (
    repo_id         text PRIMARY KEY,
    name            text,          -- ns/name at the last copy, for status lines
    copied_at       timestamptz,   -- the last copy that succeeded
    copied_version  bigint,        -- repo_state.version it left
    copy_error      text,          -- the last copy failure; a success clears it
    copy_failed_at  timestamptz,
    copy_diff       text,          -- the after-copy check's difference, null when none
    check_kind      text,          -- the last failed integrity check: connectivity or full
    check_error     text,
    check_failed_at timestamptz
);

-- +goose Down
DROP TABLE repo_shadow;

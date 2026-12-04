-- The last passing integrity checks of each repo
-- (docs/design/2026-10-17-cloud-storage.md, "Integrity checks"), kept in
-- Postgres so they outlive a server, and the counters they are judged by.
-- No clock decides anything here: a clock that steps back cannot make a
-- check look newer than it is.
--
-- repo_state.swaps counts the repo's compaction swaps, and each replaced
-- pack row records the count of the swap that replaced it. A check
-- records the count its snapshot saw: the 15-minute check is due once
-- swaps passes it, and the tombstone cleanup deletes a replaced pack's
-- files only once a full check saw its swap (replaced_swap <= full_swaps).
--
-- repo_checks.generation rises on every failed check. A check reads it at
-- its snapshot and records a pass only if it has not moved since, so an
-- older pass that finishes late can never undo a newer failure.

-- +goose Up
ALTER TABLE repo_state ADD COLUMN swaps bigint NOT NULL DEFAULT 0;
ALTER TABLE repo_packs ADD COLUMN replaced_swap bigint;

CREATE TABLE repo_checks (
    repo_id        text PRIMARY KEY REFERENCES repo_state (repo_id),
    generation     bigint NOT NULL DEFAULT 0,
    passed_version bigint,       -- null: due
    passed_swaps   bigint,
    passed_at      timestamptz,
    full_swaps     bigint,       -- null: no swap covered
    full_at        timestamptz
);

-- +goose Down
DROP TABLE repo_checks;
ALTER TABLE repo_packs DROP COLUMN replaced_swap;
ALTER TABLE repo_state DROP COLUMN swaps;

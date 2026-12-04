-- The cutover's import bookkeeping on review_repos
-- (docs/design/2026-10-20-review-data-in-postgres.md, Cutover, "When it
-- runs"): why a repo's flip keeps waiting (a push running, a land
-- pending) and since when, so a repo that never gets its flip raises the
-- review_import_failed alarm after an hour; and the fingerprint of the
-- git refs its last failed import read, so the import job does not retry
-- the same refs every 15 minutes.

-- +goose Up
ALTER TABLE review_repos
    ADD COLUMN import_waiting     text,        -- why the last attempt's flip waited; null when it did not
    ADD COLUMN waiting_since      timestamptz, -- when the attempts began waiting, kept across attempts
    ADD COLUMN failed_fingerprint text;        -- the refs the last failed import read; null when it did not fail

-- +goose Down
ALTER TABLE review_repos
    DROP COLUMN failed_fingerprint,
    DROP COLUMN waiting_since,
    DROP COLUMN import_waiting;

-- When the daily bucket audit last ran (docs/design/2026-10-17-cloud-
-- storage.md, "Deletion safety", rule 7). The audit job checks it at
-- start and hourly and runs once more than a day has passed, so a server
-- that restarts often still audits daily, and two servers never both run
-- it the same day. The audit only reports; nothing deletes by it. One
-- row, made here.

-- +goose Up
CREATE TABLE storage_audit (
    one      boolean PRIMARY KEY DEFAULT true CHECK (one),
    last_run timestamptz
);
INSERT INTO storage_audit (one) VALUES (true);

-- +goose Down
DROP TABLE storage_audit;

-- storage_audit (00014), the audit's old one-row schedule, is no longer
-- read: 00015 moved its last run into storage_schedule. The down makes it
-- again as 00014 did, so an older build that still names it can start.

-- +goose Up
DROP TABLE storage_audit;

-- +goose Down
CREATE TABLE storage_audit (
    one      boolean PRIMARY KEY DEFAULT true CHECK (one),
    last_run timestamptz
);
INSERT INTO storage_audit (one) VALUES (true);

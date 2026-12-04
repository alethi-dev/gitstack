-- The restore counter is removed (docs/design/2026-10-17-cloud-storage.md,
-- "Deletion safety"). A Postgres restore is rare, and the 45-day minimum
-- age before any delete plus the bucket's soft delete cover it, so the
-- storage sequence, its outbox and the publisher that wrote it into the
-- bucket (gitstack-seq/ objects) are gone. The delete pause stays in
-- storage_guard; only an operator sets it now.

-- +goose Up
DROP TABLE storage_seq_outbox;
ALTER TABLE storage_guard DROP COLUMN seq;

-- +goose Down
ALTER TABLE storage_guard ADD COLUMN seq bigint NOT NULL DEFAULT 0;
CREATE TABLE storage_seq_outbox (
    seq     bigint PRIMARY KEY,
    body    text NOT NULL,
    created timestamptz NOT NULL DEFAULT now()
);

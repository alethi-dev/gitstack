-- The delete pause switch and the restore detector
-- (docs/design/2026-10-17-cloud-storage.md, "Deletion safety", layer 5).
--
-- seq, the storage sequence, rises by one in every transaction a
-- deleting job's decision depends on: a Commit that records packs, a
-- compaction swap, a repo's create, delete mark, restore and purge. The
-- same transaction queues the number in storage_seq_outbox; a background
-- publisher writes it into the bucket as a write-once object
-- (repocache.PublishSeq) and then drops the row, so the bucket's highest
-- number never goes back. A database whose seq is below the bucket's was
-- restored to an earlier time: it has forgotten changes the bucket's
-- files and the deleting jobs depend on, so the jobs must not trust it.
-- The detector then sets the pause.
--
-- While deletes_paused_at is set, the orphan sweep, the tombstone cleanup
-- and the purge delete nothing; they log what they would have deleted.
-- An operator clears it (gsadmin storage resume-deletes).

-- +goose Up
CREATE TABLE storage_guard (
    one                  boolean PRIMARY KEY DEFAULT true CHECK (one),
    seq                  bigint NOT NULL DEFAULT 0,
    deletes_paused_at    timestamptz,
    deletes_paused_by    text,
    deletes_pause_reason text
);
INSERT INTO storage_guard (one) VALUES (true);

-- Storage sequence numbers committed and not yet written into the bucket.
-- body names the change, with a random part, so a number a restored
-- database hands out again never matches the bucket's object for it.
CREATE TABLE storage_seq_outbox (
    seq     bigint PRIMARY KEY,
    body    text NOT NULL,
    created timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE storage_seq_outbox;
DROP TABLE storage_guard;

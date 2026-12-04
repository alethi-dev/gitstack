-- The email outbox (docs/design/2026-11-21-transactional-email.md,
-- "Sending exactly once"): every security and billing notice is a row here,
-- written by the code that saw the event and sent by one cluster job.
--
-- key is unique: an enqueue of a key already here does nothing, which is
-- what sends a grace notice once however many sweeps see it. It is also
-- the Idempotency-Key Resend gets, so a row sent again after a crash is
-- one email.
--
-- state moves pending -> sending (a claim, FOR UPDATE SKIP LOCKED, so two
-- drainers never take one row) -> sent or failed; a failed attempt worth
-- retrying goes back to pending with a later next_at. Rows are never
-- deleted: after a while the address and bodies are cleared and the key is
-- kept.
--
-- It only adds a table. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE TABLE email_outbox (
    id         bigserial PRIMARY KEY,
    key        text COLLATE "C" NOT NULL UNIQUE,
    -- what the notice is, for logs and the admin ("security", "grace")
    kind       text COLLATE "C" NOT NULL,
    to_addr    text COLLATE "C" NOT NULL,
    subject    text COLLATE "C" NOT NULL,
    html       text COLLATE "C" NOT NULL,
    body_text  text COLLATE "C" NOT NULL,
    state      text COLLATE "C" NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'sending', 'sent', 'failed')),
    attempts   integer NOT NULL DEFAULT 0,
    next_at    timestamptz NOT NULL,
    claimed_at timestamptz,
    sent_at    timestamptz,
    last_error text COLLATE "C" NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    scrubbed   boolean NOT NULL DEFAULT false
);
-- The drainer's next due row.
CREATE INDEX email_outbox_due ON email_outbox (next_at, id) WHERE state = 'pending';
-- Rows left mid-send.
CREATE INDEX email_outbox_sending ON email_outbox (claimed_at) WHERE state = 'sending';

-- +goose Down
DROP TABLE email_outbox;

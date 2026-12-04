-- Every invite email the server sends, a row per send: a new invite with an
-- address and each re-send. invites.Service counts an inviter's sends in
-- the last day against a cap (invites.EmailsPerDay), so creating and
-- revoking invites, which refunds their quota, cannot send email without
-- end. A send keeps its row after the invite is revoked. Rows older than a
-- day count for nothing, and each send drops the inviter's old ones.
--
-- It only adds a table. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE TABLE invite_email_sends (
    id           bigserial PRIMARY KEY,
    inviter_ulid text COLLATE "C" NOT NULL,
    invite_ulid  text COLLATE "C" NOT NULL,
    sent_at      timestamptz NOT NULL
);
CREATE INDEX invite_email_sends_by_inviter ON invite_email_sends (inviter_ulid, sent_at);

-- +goose Down
DROP TABLE invite_email_sends;

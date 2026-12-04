-- Contact email (docs/design/2026-11-21-transactional-email.md): the one
-- verified address a user's security and billing notices go to, and the
-- links that confirm an address a user adds in Settings.
--
-- user_contact_emails holds a user's choice. A user with no row, or whose
-- chosen address is no longer one of their user_emails, gets the default
-- (their GitHub account email, else their first verified address).
--
-- email_confirmations holds the confirm links that were sent. Only the
-- token's hash is stored. used_at is set by the statement that spends a
-- token, so a token works at most once; a new link for the same address
-- spends the ones before it. Rows stay after use: the rate limits count
-- them by created_at.
--
-- It only adds tables. A build from before it never reads them, so it runs
-- safely beside this schema.

-- +goose Up
CREATE TABLE user_contact_emails (
    user_ulid text COLLATE "C" PRIMARY KEY REFERENCES users (ulid) ON DELETE CASCADE,
    email     text COLLATE "C" NOT NULL,
    chosen_at timestamptz NOT NULL
);

CREATE TABLE email_confirmations (
    -- "sha256:<hex>" of the token (auth.HashToken)
    token_hash text COLLATE "C" PRIMARY KEY,
    user_ulid  text COLLATE "C" NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    -- lowercased
    email      text COLLATE "C" NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    used_at    timestamptz
);
-- The per-user and per-address rate limits.
CREATE INDEX email_confirmations_user ON email_confirmations (user_ulid, created_at);
CREATE INDEX email_confirmations_email ON email_confirmations (email, created_at);

-- +goose Down
DROP TABLE email_confirmations;
DROP TABLE user_contact_emails;

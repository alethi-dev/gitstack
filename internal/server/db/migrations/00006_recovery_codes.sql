-- Account recovery codes (docs/design/2026-11-01-sign-in.md, "Stack 17 as
-- built"): ten one-time codes a person saves when they make a set, for the
-- day they lose every sign-in method. A code signs in to the same
-- restricted recovery session a recovery link opens, which reaches only
-- the recovery page until the person adds a sign-in method. A code is not
-- a sign-in method: it is never an identity, and the last-method guard
-- does not count it.
--
-- Only each code's hash is stored. A user holds one set at a time: making
-- a new set deletes the old one in the same transaction. used_at is set by
-- the statement that spends a code, so a code is spent at most once.

-- +goose Up
CREATE TABLE recovery_codes (
    user_ulid  text COLLATE "C" NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    -- "sha256:<hex>" of the code in its canonical form (auth.HashToken)
    code_hash  text COLLATE "C" NOT NULL,
    -- when the set was made; every code of a set carries the same time
    created_at text COLLATE "C" NOT NULL,
    used_at    text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (user_ulid, code_hash)
);

-- +goose Down
DROP TABLE recovery_codes;

-- Short-lived state shared by every server (ttlstore.Postgres): OAuth and
-- OIDC states, passkey ceremonies, pending signups, gs login handshakes,
-- held recovery codes, GitHub App install bounces and the recovery code
-- rate limits. One request writes an entry and a later one, on any server,
-- reads it, so a sign-in that starts on one server can finish on another
-- (docs/design/2026-11-15-no-volume.md, decision 3).
--
-- Each named store's entries share the table: store and key name an
-- entry, value is the caller's value sealed under the server's secret key,
-- and expires_at is when it stops being returned. key and grp (the entry's
-- group for a per-group cap, "" for none) are keyed hashes of the caller's,
-- which may be secrets. seq orders entries by their last write (eviction) and changes
-- on every write (Update's check that no one wrote in between). A cluster
-- job deletes expired rows.
--
-- It only adds a table and a sequence. A build from before it keeps this
-- state in memory and never reads them, so it runs safely beside this
-- schema.

-- +goose Up
CREATE SEQUENCE ttl_entries_seq;

CREATE TABLE ttl_entries (
    store      text COLLATE "C" NOT NULL,
    key        text COLLATE "C" NOT NULL,
    grp        text COLLATE "C" NOT NULL DEFAULT '',
    value      bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    seq        bigint NOT NULL DEFAULT nextval('ttl_entries_seq'),
    PRIMARY KEY (store, key)
);

-- The sweep and the cap's count of live entries.
CREATE INDEX ttl_entries_expires ON ttl_entries (store, expires_at);
-- The per-group cap's oldest entries of a group.
CREATE INDEX ttl_entries_grp ON ttl_entries (store, grp, seq) WHERE grp <> '';
-- A full store's least recently written entry (EvictOldest).
CREATE INDEX ttl_entries_seq_order ON ttl_entries (store, seq);

-- +goose Down
DROP TABLE ttl_entries;
DROP SEQUENCE ttl_entries_seq;

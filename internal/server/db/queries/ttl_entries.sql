-- The shared short-lived state (ttlstore.Postgres, migration
-- 00012_ttl_entries.sql). Every query names its store; now is the
-- caller's clock, so an entry is live while expires_at > now.

-- name: GetTTLEntry :one
SELECT value FROM ttl_entries
WHERE store = sqlc.arg(store) AND key = sqlc.arg(key) AND expires_at > sqlc.arg(now)::timestamptz;

-- name: TakeTTLEntry :one
-- Removes and returns the live entry in one statement, so only one caller
-- gets it.
DELETE FROM ttl_entries
WHERE store = sqlc.arg(store) AND key = sqlc.arg(key) AND expires_at > sqlc.arg(now)::timestamptz
RETURNING value;

-- name: ReadTTLEntry :one
-- The entry live or expired, with the seq an Update's write is checked
-- against.
SELECT value, expires_at, seq FROM ttl_entries
WHERE store = sqlc.arg(store) AND key = sqlc.arg(key);

-- name: LockTTLEntry :one
-- ReadTTLEntry inside a transaction, holding the row until it ends: an
-- Update that lost a race to another write waits its turn instead.
SELECT value, expires_at, seq FROM ttl_entries
WHERE store = sqlc.arg(store) AND key = sqlc.arg(key)
FOR UPDATE;

-- name: ReplaceTTLEntry :execrows
-- Overwrites the entry only when no write came since it was read at seq.
UPDATE ttl_entries
SET grp = sqlc.arg(grp), value = sqlc.arg(value), expires_at = sqlc.arg(expires_at)::timestamptz,
    seq = nextval('ttl_entries_seq')
WHERE store = sqlc.arg(store) AND key = sqlc.arg(key) AND seq = sqlc.arg(seq);

-- name: DeleteTTLEntryAt :execrows
-- Deletes the entry only when no write came since it was read at seq.
DELETE FROM ttl_entries
WHERE store = sqlc.arg(store) AND key = sqlc.arg(key) AND seq = sqlc.arg(seq);

-- name: PutTTLEntry :one
-- Writes the entry and applies the store's caps in one statement. A new key
-- first drops its group's oldest entries past max_per_group - 1 (when
-- max_per_group > 0 and grp is set). With max_keys > 0 a new key needs a
-- free place among the live entries: without one it is refused (room
-- false), or with evict_oldest the least recently written entry goes. An
-- existing key (live or expired) is overwritten, never capped, unless
-- create_only, which leaves it and writes nothing. The caps count what the
-- statement's snapshot sees, so two writes at once can each take the last
-- place: they bound a flood, not an exact count.
WITH present AS (
    SELECT count(*) AS n FROM ttl_entries
    WHERE store = sqlc.arg(store)::text AND key = sqlc.arg(key)::text
),
live AS (
    SELECT count(*) AS n FROM (
        SELECT 1 FROM ttl_entries
        WHERE store = sqlc.arg(store)::text AND expires_at > sqlc.arg(now)::timestamptz
        LIMIT sqlc.arg(max_keys)::bigint
    ) capped
),
room AS (
    SELECT (sqlc.arg(max_keys)::bigint = 0 OR (SELECT n FROM present) > 0
        OR (SELECT n FROM live) < sqlc.arg(max_keys)::bigint) AS ok
),
oldest AS (
    DELETE FROM ttl_entries o
    WHERE sqlc.arg(evict_oldest)::boolean AND NOT (SELECT ok FROM room)
      AND o.store = sqlc.arg(store)::text
      AND o.key = (
          SELECT f.key FROM ttl_entries f
          WHERE f.store = sqlc.arg(store)::text AND f.key <> sqlc.arg(key)::text
          ORDER BY f.seq LIMIT 1)
    RETURNING o.key
),
group_evicted AS (
    DELETE FROM ttl_entries g
    WHERE sqlc.arg(max_per_group)::bigint > 0 AND sqlc.arg(grp)::text <> ''
      AND (SELECT n FROM present) = 0
      AND g.store = sqlc.arg(store)::text
      AND g.key IN (
          SELECT m.key FROM ttl_entries m
          WHERE m.store = sqlc.arg(store)::text AND m.grp = sqlc.arg(grp)::text
          ORDER BY m.seq DESC
          OFFSET greatest(sqlc.arg(max_per_group)::bigint - 1, 0))
    RETURNING g.key
),
written AS (
    INSERT INTO ttl_entries (store, key, grp, value, expires_at)
    SELECT sqlc.arg(store)::text, sqlc.arg(key)::text, sqlc.arg(grp)::text, sqlc.arg(value)::bytea,
        sqlc.arg(expires_at)::timestamptz
    WHERE (SELECT ok FROM room) OR sqlc.arg(evict_oldest)::boolean
    ON CONFLICT (store, key) DO UPDATE
    SET grp = excluded.grp, value = excluded.value, expires_at = excluded.expires_at,
        seq = nextval('ttl_entries_seq')
    WHERE NOT sqlc.arg(create_only)::boolean
    RETURNING 1
)
SELECT (SELECT count(*) FROM written)::bigint AS written,
    (SELECT count(*) FROM group_evicted)::bigint AS evicted,
    (SELECT ok FROM room)::boolean AS room;

-- name: CountTTLEntries :one
SELECT count(*) FROM ttl_entries WHERE store = sqlc.arg(store);

-- name: SweepTTLEntries :execrows
-- Deletes the store's expired entries.
DELETE FROM ttl_entries
WHERE store = sqlc.arg(store) AND expires_at <= sqlc.arg(now)::timestamptz;

-- name: ListExpiredTTLEntries :many
-- A batch of the store's expired entries, for a store that reports each
-- one it removes (OnExpire) before deleting it.
SELECT key, value FROM ttl_entries
WHERE store = sqlc.arg(store) AND expires_at <= sqlc.arg(now)::timestamptz
ORDER BY key
LIMIT sqlc.arg(max_rows)::bigint;

-- name: DeleteExpiredTTLEntries :execrows
-- Deletes the listed entries that are still expired: one written again
-- since the list was read is live and stays.
DELETE FROM ttl_entries
WHERE store = sqlc.arg(store) AND expires_at <= sqlc.arg(now)::timestamptz
  AND key IN (SELECT json_array_elements_text(sqlc.arg(keys)::json));

-- name: SweepAllTTLEntries :execrows
-- Deletes every expired entry outside the stores named in keep, the ones
-- that report what they remove and sweep themselves. It covers stores this
-- build does not open, such as one a newer build added.
DELETE FROM ttl_entries
WHERE expires_at <= sqlc.arg(now)::timestamptz
  AND store NOT IN (SELECT json_array_elements_text(sqlc.arg(keep)::json));

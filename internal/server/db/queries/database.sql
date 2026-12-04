-- name: DatabaseSize :one
-- The whole database's size on disk, the app tables' and every other set's
-- that shares it (review data, the storage tables), for server_health.
SELECT pg_database_size(current_database())::bigint AS bytes;

-- name: PostgresMajorVersion :one
-- The Postgres server's major version (17 for 17.4), for the usage ping.
SELECT (current_setting('server_version_num')::integer / 10000)::bigint AS major;


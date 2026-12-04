-- Sessions on more than one server (docs/design/2026-11-15-no-volume.md,
-- "The one hard part: two servers at once"): during a deploy the old and
-- the new server run together, and each keeps sessions it has read in
-- memory. A statement that writes the sessions table now sends the
-- entity_cache notice with the table's name, as the cached tables do
-- (00001_app_baseline.sql, entity_cache_bump), so a sign-out or a
-- revocation on one server drops the copy every other server holds.
--
-- It only adds a trigger. A build from before it ignores a notice for a
-- table it does not cache, so it runs safely beside this schema.

-- +goose Up
CREATE TRIGGER sessions_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON sessions
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();

-- +goose Down
DROP TRIGGER sessions_cache ON sessions;

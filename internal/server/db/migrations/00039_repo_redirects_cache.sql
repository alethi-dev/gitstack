-- A repo read carries whether the repo took over a renamed repo's name
-- (took_over_name, from repo_redirects), which the push check for unrelated
-- history reads. So a statement that writes repo_redirects sends the
-- entity_cache notice with the table's name, as the other cached tables do
-- (00001_app_baseline.sql, entity_cache_bump): an owner turning the check
-- off reaches every server's cached copy of the repo.
--
-- It only adds a trigger. A build from before it ignores a notice for a
-- table it does not cache, so it runs safely beside this schema.

-- +goose Up
CREATE TRIGGER repo_redirects_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON repo_redirects
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();

-- +goose Down
DROP TRIGGER repo_redirects_cache ON repo_redirects;

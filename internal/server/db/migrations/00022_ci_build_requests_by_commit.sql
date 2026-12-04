-- ci_build_requests_sent: the checks API accepts a webhook builder's check
-- only for a commit GitStack sent that integration a build request for
-- (docs/design/2026-10-03-connectors.md, CI without GitHub Actions), and
-- looks it up by integration and commit.
--
-- It only adds an index. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE INDEX ci_build_requests_sent ON ci_build_requests (integration_id, sha);

-- +goose Down
DROP INDEX ci_build_requests_sent;

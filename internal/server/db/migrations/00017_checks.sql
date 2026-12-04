-- checks: the neutral CI results the land gate, the review page, the
-- dashboard, the stacks list and checkpolicy read
-- (docs/design/2026-10-03-connectors.md, CI checks). One row per repo,
-- commit, integration and check name. integration is the reporting
-- integration's id, or 'github' for the repo's GitHub mirror, which stands
-- in for its GitHub Actions integration until mirror integrations are
-- rows of their own. kind is the connector kind ('github', 'buildkite'),
-- the prefix a pinned policy name uses. outcome is the connector's
-- reading of the run: pass, fail, running, cancelled, stale or skipped.
--
-- gh_checks stays the GitHub connector's raw table: every write to it
-- writes the newest run's row here too (UpsertGitHubCheck), and the rows
-- already in it are copied below with the same reading of GitHub's
-- statuses and conclusions as githubinbound.Classify.
--
-- It only adds a table. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE TABLE checks (
    repo_id      text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    commit_sha   text COLLATE "C" NOT NULL,
    integration  text COLLATE "C" NOT NULL,
    check_name   text COLLATE "C" NOT NULL,
    kind         text COLLATE "C" NOT NULL,
    outcome      text COLLATE "C" NOT NULL,
    url          text COLLATE "C" NOT NULL DEFAULT '',
    external_id  text COLLATE "C" NOT NULL DEFAULT '',
    started_at   text COLLATE "C" NOT NULL DEFAULT '',
    completed_at text COLLATE "C" NOT NULL DEFAULT '',
    updated_at   text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (repo_id, commit_sha, integration, check_name)
);
-- The runs still going, for the poll that recovers lost deliveries.
CREATE INDEX checks_running ON checks (integration, updated_at) WHERE outcome = 'running';

-- backfill begin
INSERT INTO checks (repo_id, commit_sha, integration, check_name, kind, outcome,
                    url, external_id, started_at, completed_at, updated_at)
SELECT r.id, g.commit_sha, 'github', g.check_name, 'github',
       CASE
           WHEN g.kind = 'status' THEN CASE
               WHEN g.conclusion = 'success' THEN 'pass'
               WHEN g.conclusion IN ('failure', 'error') THEN 'fail'
               WHEN g.conclusion IN ('pending', '') THEN 'running'
               ELSE 'skipped' END
           WHEN g.status <> 'completed' THEN 'running'
           WHEN g.conclusion = 'success' THEN 'pass'
           WHEN g.conclusion IN ('failure', 'timed_out', 'action_required', 'startup_failure') THEN 'fail'
           WHEN g.conclusion = 'cancelled' THEN 'cancelled'
           WHEN g.conclusion = 'stale' THEN 'stale'
           ELSE 'skipped' END,
       g.details_url, CASE WHEN g.github_id > 0 THEN g.github_id::text ELSE '' END,
       g.started_at, g.completed_at, g.updated_at
FROM gh_checks g
JOIN repos r ON r.namespace = g.namespace AND r.name = g.name
ON CONFLICT DO NOTHING;
-- backfill end

-- +goose Down
DROP TABLE checks;

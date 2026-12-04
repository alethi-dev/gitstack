-- integrations and integration_tokens (docs/design/2026-10-03-connectors.md,
-- Data model).
--
-- An integration is a repo's use of one outside service for one job (job
-- 'ci' today), with its settings and its own sealed secrets. connection_id
-- is where Phase 1's namespace-level connection goes; until connections
-- exist it is '' and the integration holds its own credentials in
-- secrets_sealed (AES-256-GCM under GITSTACK_SECRET_KEY, package sealed).
-- remote_id is the service's id for what the integration points at (for
-- Buildkite, "<org>/<pipeline>"). status is active or broken; a broken
-- integration's checks read as missing.
--
-- An integration token belongs to an integration, not a person: kind
-- 'fetch' is the read-only git credential a CI service's agents clone the
-- repo with. Only its SHA-256 is stored.
--
-- repos.ci_integrations counts the repo's CI integrations, kept by the
-- integration store in the same transaction as each add and remove, so a
-- repo record says whether required checks default on.
--
-- It adds two tables and a column with a default. A build from before it
-- never reads them, so it runs safely beside this schema.

-- +goose Up
CREATE TABLE integrations (
    id             text COLLATE "C" PRIMARY KEY,
    repo_id        text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    connection_id  text COLLATE "C" NOT NULL DEFAULT '',
    kind           text COLLATE "C" NOT NULL,
    job            text COLLATE "C" NOT NULL,
    remote_id      text COLLATE "C" NOT NULL DEFAULT '',
    settings_json  text COLLATE "C" NOT NULL DEFAULT '{}',
    secrets_sealed bytea NOT NULL,
    status         text COLLATE "C" NOT NULL DEFAULT 'active',
    status_detail  text COLLATE "C" NOT NULL DEFAULT '',
    last_event_at  text COLLATE "C" NOT NULL DEFAULT '',
    created_by     text COLLATE "C" NOT NULL DEFAULT '',
    created_at     text COLLATE "C" NOT NULL,
    updated_at     text COLLATE "C" NOT NULL
);
CREATE INDEX integrations_by_repo ON integrations (repo_id);
CREATE UNIQUE INDEX integrations_remote ON integrations (repo_id, kind, remote_id) WHERE remote_id <> '';

CREATE TABLE integration_tokens (
    id             text COLLATE "C" PRIMARY KEY,
    integration_id text COLLATE "C" NOT NULL REFERENCES integrations (id) ON DELETE CASCADE,
    kind           text COLLATE "C" NOT NULL,
    hash           text COLLATE "C" NOT NULL UNIQUE,
    created_by     text COLLATE "C" NOT NULL DEFAULT '',
    created_at     text COLLATE "C" NOT NULL,
    last_used_at   text COLLATE "C" NOT NULL DEFAULT ''
);
CREATE INDEX integration_tokens_by_integration ON integration_tokens (integration_id);

ALTER TABLE repos ADD COLUMN ci_integrations bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE repos DROP COLUMN ci_integrations;
DROP TABLE integration_tokens;
DROP TABLE integrations;

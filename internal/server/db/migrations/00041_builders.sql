-- Builders, check requests, check results and finding dismissals
-- (docs/design/2026-12-05-policy-star-checks.md, decisions 6 to 9, 11
-- and 13).
--
-- A builder is a repo's CI integration with a name: integrations gains
-- name and timeout_seconds. The name is how policy.star's check(by = ...)
-- refers to it, unique per repo among CI integrations; a CI integration
-- from before builders is named after its kind ("buildkite", then
-- "buildkite-2", ...). timeout_seconds is how long a builder has to
-- report the checks a request lists (by default an hour, 90 minutes for
-- Buildkite, 20 minutes for a webhook).
--
-- check_requests holds one request per builder per target: a batch tip,
-- a review's range, or a pushed ref. It lists the checks wanted (with the
-- labels each may report), carries a deadline, and is delivered and
-- cancelled by the ci-deliver job like ci_build_requests rows: state is
-- pending, sent or failed for the send, cancel_state '', pending, sent or
-- failed for its cancel. It is its own table because ci_build_requests
-- keeps one row per integration, event, ref and commit, and a builder can
-- be asked about one commit for two targets.
--
-- check_results holds what a builder reported for one check of one
-- request, with its labels and findings: only results that answer a
-- request GitStack sent are here. Every report still goes to checks too.
--
-- finding_dismissals holds who dismissed a finding's key on a review,
-- for which builder and check, and why.
--
-- It adds two columns with defaults, three tables and an index. A build
-- from before it never reads them, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE integrations ADD COLUMN name text COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE integrations ADD COLUMN timeout_seconds bigint NOT NULL DEFAULT 3600;

-- backfill begin
UPDATE integrations i
SET name = CASE WHEN n.rn = 1 THEN n.kind ELSE n.kind || '-' || n.rn::text END
FROM (
    SELECT id, kind, row_number() OVER (PARTITION BY repo_id, kind ORDER BY created_at, id) AS rn
    FROM integrations WHERE job = 'ci'
) n
WHERE i.id = n.id;
UPDATE integrations SET timeout_seconds = CASE kind WHEN 'buildkite' THEN 5400 WHEN 'webhook' THEN 1200 ELSE 3600 END
WHERE job = 'ci';
-- backfill end

CREATE UNIQUE INDEX integrations_builder_name ON integrations (repo_id, name) WHERE job = 'ci' AND name <> '';

CREATE TABLE check_requests (
    id              text COLLATE "C" PRIMARY KEY,
    repo_id         text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    integration_id  text COLLATE "C" NOT NULL REFERENCES integrations (id) ON DELETE CASCADE,
    target          text COLLATE "C" NOT NULL,
    ref             text COLLATE "C" NOT NULL DEFAULT '',
    before_sha      text COLLATE "C" NOT NULL DEFAULT '',
    sha             text COLLATE "C" NOT NULL,
    base_sha        text COLLATE "C" NOT NULL DEFAULT '',
    review_id       text COLLATE "C" NOT NULL DEFAULT '',
    stack           text COLLATE "C" NOT NULL DEFAULT '',
    checks_json     text COLLATE "C" NOT NULL DEFAULT '[]',
    deadline        timestamptz NOT NULL,
    delivery        text COLLATE "C" NOT NULL,
    state           text COLLATE "C" NOT NULL DEFAULT 'pending',
    attempt         bigint NOT NULL DEFAULT 0,
    next_at         timestamptz NOT NULL,
    expires_at      timestamptz NOT NULL,
    last_error      text COLLATE "C" NOT NULL DEFAULT '',
    external_id     text COLLATE "C" NOT NULL DEFAULT '',
    url             text COLLATE "C" NOT NULL DEFAULT '',
    cancel_state    text COLLATE "C" NOT NULL DEFAULT '',
    cancel_delivery text COLLATE "C" NOT NULL DEFAULT '',
    cancel_attempt  bigint NOT NULL DEFAULT 0,
    cancel_next_at  timestamptz,
    cancel_error    text COLLATE "C" NOT NULL DEFAULT '',
    expired_at      timestamptz,
    created_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL
);
CREATE INDEX check_requests_due ON check_requests (next_at) WHERE state = 'pending';
CREATE INDEX check_requests_cancel_due ON check_requests (cancel_next_at) WHERE cancel_state = 'pending';
CREATE INDEX check_requests_deadline ON check_requests (deadline) WHERE expired_at IS NULL;
CREATE INDEX check_requests_by_commit ON check_requests (integration_id, sha);
CREATE INDEX check_requests_by_review ON check_requests (repo_id, review_id) WHERE review_id <> '';

CREATE TABLE check_results (
    request_id     text COLLATE "C" NOT NULL REFERENCES check_requests (id) ON DELETE CASCADE,
    check_name     text COLLATE "C" NOT NULL,
    repo_id        text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    integration_id text COLLATE "C" NOT NULL,
    commit_sha     text COLLATE "C" NOT NULL,
    outcome        text COLLATE "C" NOT NULL,
    labels_json    text COLLATE "C" NOT NULL DEFAULT '[]',
    findings_json  text COLLATE "C" NOT NULL DEFAULT '[]',
    summary        text COLLATE "C" NOT NULL DEFAULT '',
    url            text COLLATE "C" NOT NULL DEFAULT '',
    external_id    text COLLATE "C" NOT NULL DEFAULT '',
    updates        bigint NOT NULL DEFAULT 0,
    started_at     text COLLATE "C" NOT NULL DEFAULT '',
    completed_at   text COLLATE "C" NOT NULL DEFAULT '',
    updated_at     text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (request_id, check_name)
);
CREATE INDEX check_results_by_commit ON check_results (repo_id, commit_sha, check_name);

CREATE TABLE finding_dismissals (
    repo_id        text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    review_id      text COLLATE "C" NOT NULL,
    integration_id text COLLATE "C" NOT NULL REFERENCES integrations (id) ON DELETE CASCADE,
    check_name     text COLLATE "C" NOT NULL,
    finding_key    text COLLATE "C" NOT NULL,
    dismissed_by   text COLLATE "C" NOT NULL,
    agent          boolean NOT NULL DEFAULT false,
    reason         text COLLATE "C" NOT NULL,
    patchset       bigint NOT NULL DEFAULT 0,
    created_at     text COLLATE "C" NOT NULL,
    PRIMARY KEY (repo_id, review_id, integration_id, check_name, finding_key)
);

-- +goose Down
DROP TABLE finding_dismissals;
DROP TABLE check_results;
DROP TABLE check_requests;
DROP INDEX integrations_builder_name;
ALTER TABLE integrations DROP COLUMN timeout_seconds;
ALTER TABLE integrations DROP COLUMN name;

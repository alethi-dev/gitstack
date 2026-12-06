-- Drops repos.checks_gate_kept and the ci_build_requests table, left from
-- CI before policy.star (docs/design/2026-12-05-policy-star-checks.md).
-- Nothing has set or read checks_gate_kept since policy.star decides
-- required checks, and nothing has written ci_build_requests since
-- builders run only what policy.star asks for.
--
-- ONE-WAY, and it must deploy only after the build that stopped reading
-- both ("ci requests: stop reading ci_build_requests, ci_requests and
-- repos.checks_gate_kept") has been live. A build from before that one
-- (9fe48b6 and older) names checks_gate_kept on every repo read and
-- ci_build_requests when a builder reports, so once this has run, rolling
-- prod back to such a build breaks it. Down recreates the column (false
-- on every repo) and the table empty; the rows it held are gone.

-- +goose Up
ALTER TABLE repos DROP COLUMN checks_gate_kept;
DROP TABLE ci_build_requests;

-- +goose Down
CREATE TABLE ci_build_requests (
    id             text COLLATE "C" PRIMARY KEY,
    repo_id        text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    integration_id text COLLATE "C" NOT NULL REFERENCES integrations (id) ON DELETE CASCADE,
    event          text COLLATE "C" NOT NULL,
    ref            text COLLATE "C" NOT NULL,
    sha            text COLLATE "C" NOT NULL,
    review_id      text COLLATE "C" NOT NULL DEFAULT '',
    stack          text COLLATE "C" NOT NULL DEFAULT '',
    state          text COLLATE "C" NOT NULL DEFAULT 'pending',
    attempt        bigint NOT NULL DEFAULT 0,
    next_at        timestamptz NOT NULL,
    expires_at     timestamptz NOT NULL,
    last_error     text COLLATE "C" NOT NULL DEFAULT '',
    external_id    text COLLATE "C" NOT NULL DEFAULT '',
    url            text COLLATE "C" NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL
);
CREATE UNIQUE INDEX ci_build_requests_once ON ci_build_requests (integration_id, event, ref, sha);
CREATE INDEX ci_build_requests_due ON ci_build_requests (next_at) WHERE state = 'pending';
CREATE INDEX ci_build_requests_sent ON ci_build_requests (integration_id, sha);
ALTER TABLE repos ADD COLUMN checks_gate_kept boolean NOT NULL DEFAULT false;

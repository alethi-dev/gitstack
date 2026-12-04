-- ci_build_requests: the durable queue of builds GitStack asks its CI
-- integrations for (docs/design/2026-10-03-connectors.md, CI without
-- GitHub Actions, item 1). One row per integration, event and commit:
-- event is review (a review tip), main (the base branch after a land),
-- push (another branch the policy's [ci] branches match) or tag (a new
-- tag [ci] tags match). The row is written when the ref moves and a
-- cluster job delivers it: it claims due rows with FOR UPDATE SKIP LOCKED,
-- moving next_at on as a lease, so one server sends each and a restart
-- loses none. A failed delivery waits and tries again until expires_at.
-- id is the delivery id the builder sees, the same on every attempt.
--
-- It only adds a table. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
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

-- +goose Down
DROP TABLE ci_build_requests;

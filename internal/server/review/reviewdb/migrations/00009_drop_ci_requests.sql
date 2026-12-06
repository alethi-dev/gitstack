-- Drops ci_requests, the record of each review's gs review ci request.
-- Nothing has written it since check requests replaced those requests
-- (docs/design/2026-12-05-policy-star-checks.md), and nothing reads it.
--
-- ONE-WAY, and it must deploy only after the build that stopped reading
-- it ("ci requests: stop reading ci_build_requests, ci_requests and
-- repos.checks_gate_kept") has been live. A build from before that one
-- (9fe48b6 and older) deletes a repo's ci_requests rows when it deletes
-- the repo, so once this has run, rolling prod back to such a build
-- breaks repo deletion. Down recreates the table empty.

-- +goose Up
DROP TABLE ci_requests;

-- +goose Down
CREATE TABLE ci_requests (
    repo_id   text NOT NULL,
    num       integer NOT NULL,
    tip_sha   text NOT NULL CHECK (tip_sha ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
    requested timestamptz NOT NULL,
    PRIMARY KEY (repo_id, num)
);

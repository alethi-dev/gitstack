-- push(p) evaluations (docs/design/2026-12-05-policy-star-checks.md,
-- decisions 2, 14 and 16, and the push(p) section).
--
-- Every ref update that is not a stack's review branch (the base branch
-- after a land or a direct push, a tag, another branch) queues one row
-- while the operation publishes its moves. The push-policy job claims
-- due rows, runs the base branch's push(p) on each, requests the checks
-- it returns and records the outcome: state is pending until then, done
-- with the checks it asked for (checks_json, with each check's builder,
-- on_fail and request id), broken when push(p) failed (error, error_pos
-- and error_line, the commit whose script ran in policy_sha, and the
-- review that landed that script in review_id when one did), superseded
-- when a newer update of the same ref was evaluated first, or skipped
-- when there was nothing to run (the repo is gone or archived).
--
-- A ref's "policy broken" state is its newest done or broken row: a good
-- evaluation clears it. The auto-revert watcher reads a land's checks
-- with on_fail = "revert" from the base branch's row for the land's
-- commit.
--
-- check_requests gains two indexes: a commit's requests in a repo (gs
-- checks) and a ref's push requests (a newer push cancels an older
-- push's unfinished requests).
--
-- It adds one table and three indexes. A build from before it never
-- reads them, so it runs safely beside this schema.

-- +goose Up
CREATE TABLE push_evaluations (
    id          text COLLATE "C" PRIMARY KEY,
    repo_id     text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    ref         text COLLATE "C" NOT NULL,
    kind        text COLLATE "C" NOT NULL,
    cause       text COLLATE "C" NOT NULL DEFAULT 'push',
    before_sha  text COLLATE "C" NOT NULL DEFAULT '',
    sha         text COLLATE "C" NOT NULL,
    commit_sha  text COLLATE "C" NOT NULL DEFAULT '',
    actor       text COLLATE "C" NOT NULL DEFAULT '',
    agent       boolean NOT NULL DEFAULT false,
    state       text COLLATE "C" NOT NULL DEFAULT 'pending',
    checks_json text COLLATE "C" NOT NULL DEFAULT '[]',
    error       text COLLATE "C" NOT NULL DEFAULT '',
    error_pos   text COLLATE "C" NOT NULL DEFAULT '',
    error_line  text COLLATE "C" NOT NULL DEFAULT '',
    policy_sha  text COLLATE "C" NOT NULL DEFAULT '',
    review_id   text COLLATE "C" NOT NULL DEFAULT '',
    attempt     bigint NOT NULL DEFAULT 0,
    last_error  text COLLATE "C" NOT NULL DEFAULT '',
    next_at     timestamptz NOT NULL,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL
);
CREATE INDEX push_evaluations_due ON push_evaluations (next_at) WHERE state = 'pending';
CREATE INDEX push_evaluations_by_ref ON push_evaluations (repo_id, ref, created_at DESC);
CREATE INDEX push_evaluations_by_commit ON push_evaluations (repo_id, commit_sha);

CREATE INDEX check_requests_by_repo_commit ON check_requests (repo_id, sha);
CREATE INDEX check_requests_push_ref ON check_requests (repo_id, ref) WHERE target = 'push';

-- +goose Down
DROP INDEX check_requests_push_ref;
DROP INDEX check_requests_by_repo_commit;
DROP TABLE push_evaluations;

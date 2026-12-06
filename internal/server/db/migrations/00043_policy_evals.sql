-- Evaluation on push (docs/design/2026-12-05-policy-star-checks.md,
-- decision 3, and Which commit, and when): after a stack push, a move of
-- its ready line, a new result of a per-review check, or a finding's
-- dismissal, a job runs policy.star on the stack's open reviews and the
-- check planner compares what they want with what is requested.
--
-- policy_evals is that job's queue: one row a stack, so a burst of events
-- on one stack is one evaluation. gen counts the events since the row was
-- written; a pass that finishes with an older gen leaves the row due, so
-- an event that came during the pass is evaluated again. due_at is moved
-- to a later time when the planner holds its cancels until a ready line's
-- undo window ends.
--
-- check_requests_by_stack serves the planner's read of a stack's live
-- requests.
--
-- It adds a table and an index. A build from before it never reads them,
-- so it runs safely beside this schema.

-- +goose Up
CREATE TABLE policy_evals (
    repo_id     text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    stack       text COLLATE "C" NOT NULL,
    due_at      timestamptz NOT NULL,
    gen         bigint NOT NULL DEFAULT 1,
    lease_until timestamptz,
    PRIMARY KEY (repo_id, stack)
);
CREATE INDEX policy_evals_due ON policy_evals (due_at);
CREATE INDEX check_requests_by_stack ON check_requests (repo_id, stack) WHERE stack <> '';

-- +goose Down
DROP INDEX check_requests_by_stack;
DROP TABLE policy_evals;

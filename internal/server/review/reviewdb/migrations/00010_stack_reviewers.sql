-- The reviewers requested for a whole stack
-- (docs/design/2026-12-09-review-reviewers.md, Stacks): the people and
-- policy groups every open review of the stack asks to review it. A
-- review's own list is this list, minus the keys its record overrides as
-- removed, plus the ones it overrides as added; the record keeps that
-- result, so the queue, the policy judge and the pages read the review's
-- list as before. A review carved later starts from this list.
--
-- reviewer_key is a user's ULID or a group key ("owners", or
-- "policy:<name>" for a named group() of the repo's policy.star). The
-- rows are keyed by the stack, as stack_descriptions is, and go with it.
--
-- It adds a table. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE TABLE stack_reviewers (
    repo_id      text NOT NULL,
    branch       text NOT NULL,                      -- the stack key, as stack_descriptions has it
    reviewer_key text NOT NULL,
    added_by     text,                               -- null for an entry the server added
    added_at     timestamptz NOT NULL,
    PRIMARY KEY (repo_id, branch, reviewer_key)
);

-- +goose Down
DROP TABLE stack_reviewers;

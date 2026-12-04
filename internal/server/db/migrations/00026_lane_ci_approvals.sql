-- lane_ci_approvals: a maintainer's approval to run CI on one version of a
-- contributor's lane review (docs/design/2026-11-24-lane-ci-approval.md).
-- A lane's code reaches the GitHub mirror, whose workflows run with the
-- repo's secrets, only when a writer lets it: this row records who let
-- which tip run and when. One row per repo, review and tip, so a new
-- patchset needs a new approval. A cancel withdraws it (cancelled_by,
-- cancelled_at); approving the same tip again clears those and records the
-- new approver. The CI request record on the review store stays what
-- starts and retires the run; this row is the record of the decision.
--
-- It only adds a table. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE TABLE lane_ci_approvals (
    repo_id      text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    review_id    text COLLATE "C" NOT NULL,
    tip_sha      text COLLATE "C" NOT NULL,
    approved_by  text COLLATE "C" NOT NULL,
    approved_at  timestamptz NOT NULL,
    cancelled_by text COLLATE "C" NOT NULL DEFAULT '',
    cancelled_at timestamptz,
    PRIMARY KEY (repo_id, review_id, tip_sha)
);
CREATE INDEX lane_ci_approvals_latest ON lane_ci_approvals (repo_id, review_id, approved_at DESC);

-- +goose Down
DROP TABLE lane_ci_approvals;

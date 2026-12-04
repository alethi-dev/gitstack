-- The GitHub account that pushed a patchset synced from a pull request
-- (store.Patchset.PushedByGitHubID): 0 when no webhook named the push, and
-- on every native patchset. The approval policy reads a pull request push
-- it can't name as one any approver may have made.

-- +goose Up
ALTER TABLE review_patchsets ADD COLUMN pushed_by_github_id bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE review_patchsets DROP COLUMN pushed_by_github_id;

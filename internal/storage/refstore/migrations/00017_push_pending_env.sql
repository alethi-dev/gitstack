-- The environment of the push a pending-push row stands for: who pushed,
-- the push's id and the repo's name, as receive-pack handed them to its
-- hooks. A later lease holder that finishes the push's post-receive work
-- (docs/design/2026-10-17-cloud-storage.md, "A push") runs it as the
-- push's own post-receive would have.

-- +goose Up
ALTER TABLE repo_push_pending ADD COLUMN env jsonb NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE repo_push_pending DROP COLUMN env;

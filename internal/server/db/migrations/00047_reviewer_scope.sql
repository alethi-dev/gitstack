-- users.reviewer_scope is the scope the person last picked in the
-- reviewer picker (docs/design/2026-12-09-review-reviewers.md, Stacks):
-- "stack" changes the reviewers of the whole stack, "review" those of one
-- review. It follows them between browsers.
--
-- It adds a column with a default. A build from before it never reads it.

-- +goose Up
ALTER TABLE users ADD COLUMN reviewer_scope text COLLATE "C" NOT NULL DEFAULT 'stack'
    CHECK (reviewer_scope IN ('stack', 'review'));

-- +goose Down
ALTER TABLE users DROP COLUMN reviewer_scope;

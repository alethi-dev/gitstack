-- Clears the diff excerpts GitHub sends with a pull request's inline
-- comments. The server no longer stores them and nothing reads them, and a
-- copy of the code beside the repo would outlive a rewrite of its history.
--
-- ONE-WAY: Down does not bring them back; GitHub has them.

-- +goose Up
UPDATE gh_pr_review_comments SET diff_hunk = '' WHERE diff_hunk <> '';

-- +goose Down
SELECT 1;

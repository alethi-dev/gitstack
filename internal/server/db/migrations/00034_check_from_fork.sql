-- from_fork marks a GitHub check run that ran a fork's code: a GitHub
-- Actions workflow run whose head repository is not the repo (a fork's
-- pull request workflow, from the fork's own workflow files), or another
-- app's check suite on no branch of the repo. Such a run is kept for
-- display and never satisfies a
-- required check (checkpolicy.Matches), since whoever opened the pull
-- request wrote the job that reported it. checks carries the mark of the
-- gh_checks row it copies; a connector's rows are never from a fork.
--
-- It adds columns with a default, and rows from before it read as the
-- repo's own until the reconcile re-reads their run (it re-reads every
-- commit that can land) and marks a fork's. A build from before it never
-- reads the columns, and the rows it writes keep the default.

-- +goose Up
ALTER TABLE gh_checks ADD COLUMN from_fork boolean NOT NULL DEFAULT false;
ALTER TABLE checks ADD COLUMN from_fork boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE checks DROP COLUMN from_fork;
ALTER TABLE gh_checks DROP COLUMN from_fork;

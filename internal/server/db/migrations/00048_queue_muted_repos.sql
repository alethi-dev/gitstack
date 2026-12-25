-- queue_muted_repos: the repos a person keeps out of their queue. Their
-- stacks and assigned issues stop counting as waiting on that person, and
-- on no one else. A row names the repo by id, so a rename keeps it.
--
-- It adds a table. A build from before it never reads it.

-- +goose Up
CREATE TABLE queue_muted_repos (
    user_ulid text COLLATE "C" NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    repo_id   text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    PRIMARY KEY (user_ulid, repo_id)
);
CREATE INDEX queue_muted_repos_repo ON queue_muted_repos (repo_id);

-- +goose Down
DROP TABLE queue_muted_repos;

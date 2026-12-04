-- Commit identity choices and the commits the server authored
-- (docs/design/2026-11-01-sign-in.md, "Commit identity").
--
-- users.commit_name and users.commit_email are the git author the user
-- chose for the commits the server writes for them: squash lands of their
-- reviews, reverts they start, commits they make through the API. '' means
-- the default (users.CommitIdentity): the display name, else the handle;
-- the GitHub noreply when GitHub is connected, else GitStack's noreply.
--
-- server_commits records every commit whose author the server wrote, and
-- for whom. The contribution chart counts a commit authored with a GitStack
-- noreply address only when a row here says the server wrote it for that
-- user, since anyone can type such an address into git. It starts empty:
-- commits written before it are not recorded.

-- +goose Up
ALTER TABLE users ADD COLUMN commit_name text COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN commit_email text COLLATE "C" NOT NULL DEFAULT '';

CREATE TABLE server_commits (
    -- repos.id
    repo_id   text COLLATE "C" NOT NULL,
    sha       text COLLATE "C" NOT NULL,
    -- the user the commit is authored as; not a reference, so a deleted
    -- user's rows stay and match no one
    user_ulid text COLLATE "C" NOT NULL,
    PRIMARY KEY (repo_id, sha)
);

-- +goose Down
DROP TABLE server_commits;
ALTER TABLE users DROP COLUMN commit_email;
ALTER TABLE users DROP COLUMN commit_name;

-- A repo can be renamed within its namespace and archived (read-only)
-- (docs/design/2026-12-01-repo-rename.md).
--
-- repos.archived_at is '' while the repo takes writes, else when it was
-- archived (RFC3339 UTC); archived_by is the ULID of who archived it. The
-- row carries them, so every gate that reads the repo sees the flag.
--
-- repo_redirects keeps the names a repo had before a rename. A request for
-- an old name that no repo holds is redirected to the repo by its id. When
-- a repo is created at (or renamed to) an old name, the row stays and
-- taken_by records that repo's id: the redirect stops, and the new repo's
-- pushes are checked for history unrelated to it until an owner turns the
-- check off. taken_by is '' while the row redirects. A row goes with the
-- repo it points at.
--
-- It adds two columns with defaults and a table. A build from before it
-- never reads them, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE repos ADD COLUMN archived_at text COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN archived_by text COLLATE "C" NOT NULL DEFAULT '';

CREATE TABLE repo_redirects (
    namespace  text COLLATE "C" NOT NULL,
    name       text COLLATE "C" NOT NULL,
    repo_id    text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    created_at text COLLATE "C" NOT NULL DEFAULT '',
    taken_by   text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, name)
);
CREATE INDEX repo_redirects_repo_id ON repo_redirects (repo_id);
CREATE INDEX repo_redirects_taken_by ON repo_redirects (taken_by) WHERE taken_by <> '';

-- +goose Down
DROP TABLE repo_redirects;
ALTER TABLE repos DROP COLUMN archived_by;
ALTER TABLE repos DROP COLUMN archived_at;

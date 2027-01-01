-- History rewrites (docs/design/2026-12-26-rewrite-landed-history.md): a
-- repo owner replaces landed history with a copy that leaves some content
-- out. repo_rewrites has a row per rewrite, repo_rewritten_commits the
-- commit each old commit became, and repo_removed_blobs the files that
-- are gone, which a push may not bring back.
--
-- The rows of the two lists are written when the rewrite is verified,
-- before it is applied, so applying it stays short. They count only while
-- their rewrite is switched or done.
--
-- It adds tables and a nullable column. A build from before it never
-- reads them, so it runs safely beside this schema.

-- +goose Up
CREATE TABLE repo_rewrites (
    id         text PRIMARY KEY,                     -- a ulid
    repo_id    text NOT NULL,
    state      text NOT NULL CHECK (state IN ('verified', 'switched', 'done', 'cancelled', 'undoing', 'undone')),
    old_store  text NOT NULL,                        -- the store the rewrite was made from
    new_store  text NOT NULL,                        -- the store it moves the repo to
    refs       jsonb NOT NULL,                       -- each ref's value when it was made: the lease
    report     jsonb NOT NULL,                       -- what the owner is shown before confirming
    steps      jsonb NOT NULL DEFAULT '{}',          -- the steps after the switch, by name
    delete_now boolean NOT NULL DEFAULT false,       -- the old files go as soon as the other steps are done
    patchsets  jsonb NOT NULL DEFAULT '[]',          -- the patchsets whose own diff changes: [[num, patchset], ...]
    stacks     jsonb NOT NULL DEFAULT '[]',          -- the finished stacks whose manifests are left behind, by stack key
    undo       jsonb,                                -- the values the switch replaced in the review data
    created_at timestamptz NOT NULL,
    created_by text NOT NULL,                        -- user ulid
    applied_at timestamptz,
    applied_by text,                                 -- user ulid
    reason     text NOT NULL DEFAULT '',
    undone_at  timestamptz,
    undone_by  text,                                 -- user ulid
    dropped    jsonb NOT NULL DEFAULT '[]'           -- patchset rows a repair of the repo deleted since
);
CREATE INDEX repo_rewrites_by_repo ON repo_rewrites (repo_id, created_at);
CREATE INDEX repo_rewrites_open ON repo_rewrites (state) WHERE state IN ('verified', 'switched', 'undoing');
CREATE UNIQUE INDEX repo_rewrites_one_waiting ON repo_rewrites (repo_id) WHERE state = 'verified';

CREATE TABLE repo_rewritten_commits (
    rewrite_id text NOT NULL,
    old_sha    text COLLATE "C" NOT NULL,            -- "C", so a shortened id is a range of the key
    new_sha    text COLLATE "C" NOT NULL,
    new_tree   text NOT NULL,                        -- the new commit's folder
    PRIMARY KEY (rewrite_id, old_sha)
);

CREATE TABLE repo_removed_blobs (
    rewrite_id text NOT NULL,
    blob_sha   text COLLATE "C" NOT NULL,
    allowed_at timestamptz,                          -- set when an owner lets the file back in
    allowed_by text,
    PRIMARY KEY (rewrite_id, blob_sha)
);

-- The rewrite that changed this patchset's own diff; null for one whose
-- diff is as it was reviewed.
ALTER TABLE review_patchsets ADD COLUMN rewrite_id text;

-- +goose Down
ALTER TABLE review_patchsets DROP COLUMN rewrite_id;
DROP TABLE repo_removed_blobs;
DROP TABLE repo_rewritten_commits;
DROP TABLE repo_rewrites;

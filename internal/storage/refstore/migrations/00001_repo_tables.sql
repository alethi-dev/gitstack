-- The four tables of docs/design/2026-10-17-cloud-storage.md, "Postgres
-- tables". Only package refstore reads or writes them, and only
-- refstore.Commit changes a ref row (tombstone cleanup aside, which drops
-- rows that are already deletes).

-- +goose Up

-- One row per repo: its version, default branch and write lease.
CREATE TABLE repo_state (
    repo_id           text PRIMARY KEY,           -- repos.id; foreign key after step 5
    version           bigint NOT NULL DEFAULT 0,  -- bumped by every Commit
    default_branch    text NOT NULL,              -- what HEAD points at, as a branch name
    tombstone_horizon bigint NOT NULL DEFAULT 0,  -- caches older than this cold-fill
    deleted_at        timestamptz,                -- set on delete, purged 30 days on
    lease_holder      text,                       -- server instance id, null when free
    lease_epoch       bigint NOT NULL DEFAULT 0,  -- bumped on every acquire
    lease_expires     timestamptz
);

-- Every ref. A delete leaves a tombstone so caches can sync by version.
CREATE TABLE repo_refs (
    repo_id text NOT NULL REFERENCES repo_state (repo_id),
    name    text NOT NULL CHECK (name LIKE 'refs/%'),
    target  text CHECK (target ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),  -- null = deleted
    version bigint NOT NULL,                      -- repo version that last changed it
    PRIMARY KEY (repo_id, name)
);
CREATE INDEX repo_refs_by_version ON repo_refs (repo_id, version);

-- Every pack file in the bucket that belongs to the repo.
CREATE TABLE repo_packs (
    repo_id     text NOT NULL REFERENCES repo_state (repo_id),
    file        text NOT NULL,                    -- <pack checksum>-<ulid>, unique per upload
    seq         bigint NOT NULL,                  -- repo version that added it
    bytes       bigint NOT NULL,
    objects     int NOT NULL,
    replaced_by text,                             -- set by compaction
    PRIMARY KEY (repo_id, file)
);
CREATE INDEX repo_packs_by_seq ON repo_packs (repo_id, seq);

-- A push whose refs are committed but whose post-receive work is not done.
CREATE TABLE repo_push_pending (
    repo_id text NOT NULL REFERENCES repo_state (repo_id),
    push    text NOT NULL,                        -- ulid
    refs    jsonb NOT NULL,                       -- the ref lines git committed
    created timestamptz NOT NULL,
    PRIMARY KEY (repo_id, push)
);

-- +goose Down
DROP TABLE repo_push_pending;
DROP TABLE repo_packs;
DROP TABLE repo_refs;
DROP TABLE repo_state;

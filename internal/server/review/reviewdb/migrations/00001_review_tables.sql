-- The review data tables of docs/design/2026-10-20-review-data-in-postgres.md,
-- "Schema". Only package reviewdb reads or writes them. Rows are keyed by
-- the repo's ULID with no foreign key, like repo_state. Columns that
-- queries filter on are generated from the stored JSON, so they cannot
-- drift from it.
--
-- Locks are taken in one order: a repo's review_repos row, then its
-- review_branches rows, then its reviews rows in ascending num. Every write
-- locks the review_repos row first.

-- +goose Up

-- One row per repo: the cutover record, the counters, and a version that
-- record and description writes bump.
CREATE TABLE review_repos (
    repo_id          text PRIMARY KEY,
    cut_over         boolean NOT NULL DEFAULT false,  -- true: this repo's review data is here
    cut_over_at      timestamptz,
    records_version  bigint NOT NULL DEFAULT 0,       -- bumped by record and description writes, not by ops
    next_review      bigint NOT NULL DEFAULT 0,       -- last review number handed out (was _next_id)
    next_push        bigint NOT NULL DEFAULT 0,       -- last push number handed out (was _next_push_id)
    imported         text,                            -- fingerprint of the git refs the import read
    import_error     text,                            -- the last failed import
    import_failed_at timestamptz
);

-- One row per stacked branch: the manifest the review records reflect.
CREATE TABLE review_branches (
    repo_id           text NOT NULL,
    branch            text NOT NULL,
    recorded_manifest text,                           -- blob id; null before the first push and once the manifest is deleted
    recorded_body     jsonb,                          -- that manifest, so a catch-up never needs the old blob
    catchup_failures  integer NOT NULL DEFAULT 0,     -- non-transient failures in a row; drives the alarm only
    catchup_error     text,
    failing_since     timestamptz,
    PRIMARY KEY (repo_id, branch)
);

-- One row per manifest push: who pushed it (written in pre-receive) and,
-- once recorded, the lines its client parses.
CREATE TABLE review_pushes (
    repo_id       text NOT NULL,
    push          text NOT NULL,                      -- GITSTACK_PUSH_TOKEN, or a ulid a server push mints
    branch        text NOT NULL,
    manifest_blob text NOT NULL,
    pusher_ulid   text,                               -- null for a server write
    output        text,                               -- gs-patchset / gs-resolved lines; null until recorded
    pushed        timestamptz NOT NULL,
    recorded      timestamptz,
    PRIMARY KEY (repo_id, push)
);
CREATE INDEX review_pushes_by_blob ON review_pushes (repo_id, branch, manifest_blob, pushed);

-- One row per review: the record that was the meta blob, as store.Review
-- marshals it, patchsets included.
CREATE TABLE reviews (
    repo_id           text NOT NULL,
    num               integer NOT NULL CHECK (num > 0),  -- R<num>
    version           bigint NOT NULL,                   -- the CAS token: the repo's records_version when it was saved
    record            jsonb NOT NULL,
    status            text GENERATED ALWAYS AS (record->>'status') STORED,
    branch            text GENERATED ALWAYS AS (record->>'branch_name') STORED,
    base_branch       text GENERATED ALWAYS AS (record->>'base_branch') STORED,
    landed_commit_sha text GENERATED ALWAYS AS (record->>'landed_commit_sha') STORED,
    updated           timestamptz NOT NULL,
    PRIMARY KEY (repo_id, num)
);
CREATE INDEX reviews_by_status ON reviews (repo_id, status);
CREATE INDEX reviews_by_branch ON reviews (repo_id, branch);
CREATE INDEX reviews_by_landed_commit ON reviews (repo_id, landed_commit_sha);

-- Every op, append-only. One AppendOps call is one bundle (was one commit).
CREATE TABLE review_ops (
    repo_id     text NOT NULL,
    num         integer NOT NULL,                     -- the review
    seq         bigint GENERATED ALWAYS AS IDENTITY,  -- total order
    author_ulid text NOT NULL,                        -- the op ref it used to live on
    bundle      bigint NOT NULL,                      -- seq of the bundle's first op
    op_id       text NOT NULL,
    kind        text NOT NULL,                        -- comment_created, lgtm_given, ...
    at          timestamptz NOT NULL,                 -- bundle time (was the commit time)
    body        jsonb NOT NULL,                       -- the op as written (jsonb keeps neither key order nor spacing)
    comment_id  text GENERATED ALWAYS AS (coalesce(body->>'comment_id', body->>'thread_id')) STORED,
    PRIMARY KEY (repo_id, num, seq)
);
-- Not unique: a retried /submit bundle is appended again, and op logs
-- imported from git already hold such repeats.
CREATE INDEX review_ops_by_op_id ON review_ops (repo_id, num, author_ulid, op_id);
CREATE INDEX review_ops_by_comment ON review_ops (repo_id, comment_id);

CREATE TABLE stack_descriptions (
    repo_id     text NOT NULL,
    branch      text NOT NULL,
    version     bigint NOT NULL,                      -- the CAS token: the repo's records_version when it was saved
    description text NOT NULL,
    updated_at  timestamptz NOT NULL,
    updated_by  text,
    PRIMARY KEY (repo_id, branch)
);

CREATE TABLE land_journals (
    repo_id text NOT NULL,
    ulid    text NOT NULL,
    body    jsonb NOT NULL,                           -- landing.Journal, as the journal blob held it
    created timestamptz NOT NULL,
    PRIMARY KEY (repo_id, ulid)
);

CREATE TABLE ci_requests (
    repo_id   text NOT NULL,
    num       integer NOT NULL,
    tip_sha   text NOT NULL CHECK (tip_sha ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
    requested timestamptz NOT NULL,
    PRIMARY KEY (repo_id, num)
);

-- +goose Down
DROP TABLE ci_requests;
DROP TABLE land_journals;
DROP TABLE stack_descriptions;
DROP TABLE review_ops;
DROP TABLE reviews;
DROP TABLE review_pushes;
DROP TABLE review_branches;
DROP TABLE review_repos;

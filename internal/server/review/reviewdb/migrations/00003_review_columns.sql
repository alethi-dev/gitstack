-- The review data schema of docs/design/2026-10-24-storage-performance.md,
-- "The review data schema": real columns for what pages show and filter
-- on, patchsets in a table of their own, the requested reviewers as rows,
-- and the tables that hold each review's summary of its op log.
--
-- It is one way. The record stops holding its patchsets and the columns'
-- fields, and the columns stop being generated from it, so a build from
-- before this migration cannot read these rows, and its record writes are
-- refused (reviews_record_split). The way back is the point-in-time
-- restore from before the deploy together with that build; Down refuses.
--
-- The summary itself (review_summaries, review_lgtms) is the fold of each
-- review's op log, which SQL cannot compute: migration 00004, in Go, fills
-- it (summary.go).

-- +goose Up

-- The record's fields that pages show and filter on become columns the
-- writer sets. The four that were generated from the JSON keep their
-- values and stop being generated.
ALTER TABLE reviews
    ALTER COLUMN status DROP EXPRESSION,
    ALTER COLUMN branch DROP EXPRESSION,
    ALTER COLUMN base_branch DROP EXPRESSION,
    ALTER COLUMN landed_commit_sha DROP EXPRESSION,
    ADD COLUMN author_ulid text NOT NULL DEFAULT '',
    ADD COLUMN title       text NOT NULL DEFAULT '',
    ADD COLUMN created     text NOT NULL DEFAULT '',  -- created_at, as the record spelled it
    ADD COLUMN tip_sha     text,                      -- the current patchset's tip; null with no patchset
    ADD COLUMN patchset    integer,                   -- the current patchset's number
    ADD COLUMN pushed      text;                      -- the current patchset's created_at

-- One row per patchset, as store.Patchset has it. Text fields a patchset
-- leaves out are ''.
CREATE TABLE review_patchsets (
    repo_id        text NOT NULL,
    num            integer NOT NULL,                 -- the review
    patchset       integer NOT NULL,                 -- Patchset.Num
    kind           text NOT NULL,
    tip_sha        text NOT NULL,
    tip_tree_sha   text NOT NULL DEFAULT '',
    base_sha       text NOT NULL DEFAULT '',
    base_tree_sha  text NOT NULL DEFAULT '',
    commit_shas    text[],                           -- null when the record had none
    old_tip_sha    text NOT NULL DEFAULT '',
    predecessor    text NOT NULL DEFAULT '',
    branch_push_id text NOT NULL DEFAULT '',
    created        text NOT NULL DEFAULT '',         -- created_at, as the record spelled it
    pushed_by_ulid text NOT NULL DEFAULT '',
    PRIMARY KEY (repo_id, num, patchset)
);

-- The record's reviewer entries that are user ULIDs, for "waiting on me"
-- across repos. The record keeps the list as written.
CREATE TABLE review_reviewers (
    repo_id       text NOT NULL,
    num           integer NOT NULL,
    reviewer_ulid text NOT NULL,
    PRIMARY KEY (repo_id, num, reviewer_ulid)
);
CREATE INDEX review_reviewers_by_reviewer ON review_reviewers (reviewer_ulid);

-- A review's op log folded (projection.Summarize), written by every op
-- append in its transaction. Keyed like the op log, not the record: ops
-- can be written before a review's record and outlive its delete.
CREATE TABLE review_summaries (
    repo_id      text NOT NULL,
    num          integer NOT NULL,
    ops_seq      bigint NOT NULL,                    -- the last op's seq: the review's op version
    open_threads integer NOT NULL,
    PRIMARY KEY (repo_id, num)
);

-- Each reviewer's current LGTM on a review as the LGTM fold leaves it,
-- withdrawn ones included. Whether it counts (policy, role) and whether it
-- is outdated (the patchsets after it) is the reader's call.
CREATE TABLE review_lgtms (
    repo_id       text NOT NULL,
    num           integer NOT NULL,
    reviewer_ulid text NOT NULL,                     -- the LGTM's reviewer: the op author, or a system op's target
    withdrawn     boolean NOT NULL,
    patchset      integer NOT NULL,                  -- the patchset the latest lgtm_given named; kept through a withdrawal
    at            text NOT NULL,                     -- the latest LGTM op's created_at, as written
    op_id         text NOT NULL,                     -- the latest LGTM op's id
    client_kind   text NOT NULL DEFAULT '',
    PRIMARY KEY (repo_id, num, reviewer_ulid)
);

-- Fill the columns from the records.
UPDATE reviews SET
    author_ulid = coalesce(record->>'author_ulid', ''),
    title       = coalesce(record->>'title', ''),
    created     = coalesce(record->>'created_at', ''),
    tip_sha     = CASE WHEN jsonb_typeof(record->'patchsets') = 'array'
                       THEN record->'patchsets'->-1->>'tip_sha' END,
    patchset    = CASE WHEN jsonb_typeof(record->'patchsets'->-1->'num') = 'number'
                       THEN (record->'patchsets'->-1->>'num')::numeric::integer END,
    pushed      = CASE WHEN jsonb_typeof(record->'patchsets') = 'array'
                       THEN record->'patchsets'->-1->>'created_at' END;

INSERT INTO review_patchsets (repo_id, num, patchset, kind, tip_sha, tip_tree_sha, base_sha, base_tree_sha,
                              commit_shas, old_tip_sha, predecessor, branch_push_id, created, pushed_by_ulid)
SELECT r.repo_id, r.num, p.num, coalesce(p.kind, ''), coalesce(p.tip_sha, ''), coalesce(p.tip_tree_sha, ''),
       coalesce(p.base_sha, ''), coalesce(p.base_tree_sha, ''), p.commit_shas, coalesce(p.old_tip_sha, ''),
       coalesce(p.predecessor, ''), coalesce(p.branch_push_id, ''), coalesce(p.created_at, ''),
       coalesce(p.pushed_by_ulid, '')
FROM reviews r,
     jsonb_to_recordset(CASE WHEN jsonb_typeof(r.record->'patchsets') = 'array'
                             THEN r.record->'patchsets' ELSE '[]' END) AS p(num integer, kind text, tip_sha text, tip_tree_sha text,
         base_sha text, base_tree_sha text, commit_shas text[], old_tip_sha text, predecessor text,
         branch_push_id text, created_at text, pushed_by_ulid text);

INSERT INTO review_reviewers (repo_id, num, reviewer_ulid)
SELECT DISTINCT r.repo_id, r.num, e.v
FROM reviews r,
     jsonb_array_elements_text(CASE WHEN jsonb_typeof(r.record->'reviewer_ulids') = 'array'
                                    THEN r.record->'reviewer_ulids' ELSE '[]' END) AS e(v)
WHERE e.v ~ '^[0-9A-HJKMNP-TV-Z]{26}$';

-- The record keeps the rest. Its patchsets go when there are any to move:
-- an empty list stays as written, and a record whose patchsets are not a
-- list (one that never loaded) keeps them, so it fails to load as before.
UPDATE reviews SET record = record - 'status' - 'branch_name' - 'base_branch' - 'landed_commit_sha'
    - 'author_ulid' - 'title' - 'created_at'
    - CASE WHEN jsonb_typeof(record->'patchsets') = 'array'
           THEN CASE WHEN jsonb_array_length(record->'patchsets') > 0 THEN 'patchsets' ELSE '' END
           ELSE '' END;

-- A build from before this migration writes the whole record, its status
-- included, and reads the columns' fields from it: this makes its record
-- writes fail loudly rather than land half a row. The split record never
-- holds the status.
ALTER TABLE reviews ADD CONSTRAINT reviews_record_split CHECK (NOT (record ? 'status'));

-- My open reviews, across repos.
CREATE INDEX reviews_by_author ON reviews (author_ulid, status);

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    RAISE EXCEPTION 'reviewdb migration 00003 is one way: restore the database from before it instead';
END
$$;
-- +goose StatementEnd

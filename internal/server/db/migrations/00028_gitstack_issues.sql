-- GitStack's own issue tracker (docs/design/2026-11-24-issue-trackers.md,
-- phase 2): its tables, the per-repo issue counter, and a gitstack
-- tracker row for every repo.
--
-- issues holds one row per issue, numbered per repo (I1, I2, ...). The
-- number comes from repos.issue_counter, raised in the statement that
-- inserts the issue, so numbers are never reused, even after a delete.
-- Times are text: "2006-01-02T15:04:05.000000Z", fixed width so they sort
-- as they read. closed_by is the account that closed it, closed_by_branch
-- the stack whose land closed it ("" when a person did).
--
-- issue_comments are plain comments (review comments live in review_ops
-- with threads and anchors, which issues do not have). deleted hides a
-- comment its author removed.
--
-- issue_labels are a repo's labels with their colors (six hex digits, no
-- "#"), made when first put on an issue; issue_label_assignments and
-- issue_assignees say which issue carries which label and who is on it.
--
-- Every repo gets a gitstack row in integrations (job 'issues') answering
-- to the prefix "I", and repo creation adds one for new repos. Turning
-- GitStack issues off sets the row's status to 'off' and keeps the row, so
-- its issue_links and issue_closes (which cascade from it) stay as history
-- and come back when it is turned on. integrations_one_gitstack_tracker
-- keeps a repo to one such row.
--
-- It adds tables, a column with a default and integrations rows. A build
-- from before it reads the new rows only when it lists a repo's
-- integrations, and knows no tracker of kind gitstack, so it skips them.

-- +goose Up
ALTER TABLE repos ADD COLUMN issue_counter bigint NOT NULL DEFAULT 0;

CREATE TABLE issues (
    repo_id          text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    number           bigint NOT NULL,
    title            text COLLATE "C" NOT NULL,
    body             text COLLATE "C" NOT NULL DEFAULT '',
    state            text COLLATE "C" NOT NULL DEFAULT 'open',
    state_reason     text COLLATE "C" NOT NULL DEFAULT '',
    author_id        text COLLATE "C" NOT NULL,
    created_at       text COLLATE "C" NOT NULL,
    updated_at       text COLLATE "C" NOT NULL,
    closed_at        text COLLATE "C" NOT NULL DEFAULT '',
    closed_by        text COLLATE "C" NOT NULL DEFAULT '',
    closed_by_branch text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (repo_id, number)
);
CREATE INDEX issues_by_update ON issues (repo_id, updated_at DESC, number DESC);

CREATE TABLE issue_comments (
    id         text COLLATE "C" PRIMARY KEY,
    repo_id    text COLLATE "C" NOT NULL,
    number     bigint NOT NULL,
    author_id  text COLLATE "C" NOT NULL,
    body       text COLLATE "C" NOT NULL,
    created_at text COLLATE "C" NOT NULL,
    updated_at text COLLATE "C" NOT NULL,
    deleted    boolean NOT NULL DEFAULT false,
    FOREIGN KEY (repo_id, number) REFERENCES issues (repo_id, number) ON DELETE CASCADE
);
CREATE INDEX issue_comments_by_issue ON issue_comments (repo_id, number, created_at);

CREATE TABLE issue_labels (
    repo_id text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    name    text COLLATE "C" NOT NULL,
    color   text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (repo_id, name)
);

CREATE TABLE issue_label_assignments (
    repo_id text COLLATE "C" NOT NULL,
    number  bigint NOT NULL,
    name    text COLLATE "C" NOT NULL,
    PRIMARY KEY (repo_id, number, name),
    FOREIGN KEY (repo_id, number) REFERENCES issues (repo_id, number) ON DELETE CASCADE,
    FOREIGN KEY (repo_id, name) REFERENCES issue_labels (repo_id, name) ON DELETE CASCADE
);
CREATE INDEX issue_label_assignments_by_name ON issue_label_assignments (repo_id, name);

CREATE TABLE issue_assignees (
    repo_id text COLLATE "C" NOT NULL,
    number  bigint NOT NULL,
    user_id text COLLATE "C" NOT NULL,
    PRIMARY KEY (repo_id, number, user_id),
    FOREIGN KEY (repo_id, number) REFERENCES issues (repo_id, number) ON DELETE CASCADE
);

CREATE UNIQUE INDEX integrations_one_gitstack_tracker ON integrations (repo_id) WHERE kind = 'gitstack' AND job = 'issues';

-- A ULID-shaped id: hex digits are Crockford base32 digits.
INSERT INTO integrations (id, repo_id, kind, job, settings_json, secrets_sealed, created_at, updated_at)
SELECT '0' || upper(substr(md5(random()::text || repos.id || 'gitstack'), 1, 25)), repos.id, 'gitstack', 'issues',
       '{"prefixes":"I"}', ''::bytea,
       to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
       to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
FROM repos;

-- +goose Down
DELETE FROM integrations WHERE kind = 'gitstack' AND job = 'issues';
DROP INDEX integrations_one_gitstack_tracker;
DROP TABLE issue_assignees;
DROP TABLE issue_label_assignments;
DROP TABLE issue_labels;
DROP TABLE issue_comments;
DROP TABLE issues;
ALTER TABLE repos DROP COLUMN issue_counter;

-- An issue's history beside its comments: who labeled, assigned,
-- retitled, closed or reopened it, and which stacks named it
-- (docs/design/2026-11-24-issue-trackers.md). The issue page interleaves
-- these with the comments by time, and the issue emails read what
-- happened since a subscriber's last one.
--
-- One row per change, keyed by the issue as core names it: the tracker's
-- integration and its own key ("12"), so a link event reads the same for
-- every tracker. GitStack's own tracker writes its rows in the
-- transaction that makes the change; core writes the link rows when a
-- push names an issue or stops naming it.
--
-- id is a ULID. created_at is fixed width ("2006-01-02T15:04:05.000000Z"),
-- as the issues tables keep time, so events and comments sort together.
-- actor_id is the account that made the change, '' for GitStack itself.
-- kind is one of labeled, assigned, retitled, closed, reopened, linked,
-- unlinked, commented; data_json holds what changed (the labels added and
-- removed, the old and new title, the close reason, the stack and review).
-- There is no foreign key to integrations: a tracker row is turned off,
-- never deleted, and its issues' history stays with the repo.
--
-- It only adds a table. A build from before it never reads it.

-- +goose Up
CREATE TABLE issue_events (
    id             text COLLATE "C" PRIMARY KEY,
    repo_id        text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    integration_id text COLLATE "C" NOT NULL,
    issue_key      text COLLATE "C" NOT NULL,
    actor_id       text COLLATE "C" NOT NULL DEFAULT '',
    kind           text COLLATE "C" NOT NULL,
    data_json      text COLLATE "C" NOT NULL DEFAULT '{}',
    created_at     text COLLATE "C" NOT NULL
);
CREATE INDEX issue_events_by_issue ON issue_events (integration_id, issue_key, created_at, id);

-- +goose Down
DROP TABLE issue_events;

-- Drops gh_review_issue_links, the per-review issue links
-- (docs/design/2026-11-24-issue-trackers.md, GitHub as one
-- implementation). Nothing wrote them but POST .../reviews/{id}/link-issue,
-- which no client called and which is gone; issue_links holds which stacks
-- name which issues.
--
-- ONE-WAY: Down recreates the table empty; any rows it held are discarded.
-- A build from before the link path's removal reads the table on every
-- land, so this deploys after it, in a deploy of its own.

-- +goose Up
DROP TABLE gh_review_issue_links;

-- +goose Down
CREATE TABLE gh_review_issue_links (
    namespace       text COLLATE "C" NOT NULL,
    name            text COLLATE "C" NOT NULL,
    review_id       text COLLATE "C" NOT NULL,
    issue_number    bigint NOT NULL,
    created_by_ulid text COLLATE "C" NOT NULL DEFAULT '',
    created_at      text COLLATE "C" NOT NULL DEFAULT '',
    close_on_land   bigint NOT NULL DEFAULT 1,
    PRIMARY KEY (namespace, name, review_id, issue_number),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX gh_review_issue_links_by_review ON gh_review_issue_links (namespace, name, review_id);

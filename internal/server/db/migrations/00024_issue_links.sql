-- issue_links, issue_closes and a GitHub tracker for every linked repo
-- (docs/design/2026-11-24-issue-trackers.md, phase 1).
--
-- Every issue tracker a repo uses is an integrations row with job
-- 'issues'. Its settings_json holds "prefixes", the spellings a reference
-- to one of its issues starts with, space separated, the first canonical
-- (settings are string values). GitHub's row answers to "#". It holds no
-- secrets (GitHub's tracker uses the App installation), so its
-- secrets_sealed is empty, which the integration store reads as none.
-- integrations_one_github_tracker keeps a repo to one GitHub tracker,
-- the row linking a repo to GitHub creates (or turns back on).
--
-- issue_links is the one source of truth for which stacks name which
-- issues: a row per stack (repo and branch) and issue, written when a
-- push's manifest names the issue under fixes, resolved to its tracker
-- and the tracker's own key ("12"). Rows outlive the stack's land, as the
-- issue's history; closed_at is when the stack's close reached the
-- tracker.
--
-- issue_closes is the durable queue of the closes a completed stack owes,
-- the shape of ci_build_requests: one row per link and completion
-- (completion is the stack's landed reviews, "R3,R4"), so a land and an
-- abandon racing to complete one stack close once. A cluster job claims
-- due rows with FOR UPDATE SKIP LOCKED, moving next_at on as a lease, and
-- a failed close waits and tries again until expires_at. done_json is
-- the back-reference the tracker is given (connect.Done).
--
-- It adds two tables, an index and integrations rows. A build from before
-- it reads the new rows only when it lists a repo's integrations, and
-- fails to open their empty secrets: a linked repo with CI integrations
-- cannot queue builds from that build until the deploy replaces it.

-- +goose Up
CREATE TABLE issue_links (
    repo_id        text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    branch         text COLLATE "C" NOT NULL,
    integration_id text COLLATE "C" NOT NULL REFERENCES integrations (id) ON DELETE CASCADE,
    issue_key      text COLLATE "C" NOT NULL,
    created_at     text COLLATE "C" NOT NULL,
    closed_at      text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (repo_id, branch, integration_id, issue_key)
);
CREATE INDEX issue_links_by_issue ON issue_links (integration_id, issue_key);

CREATE TABLE issue_closes (
    id             text COLLATE "C" PRIMARY KEY,
    repo_id        text COLLATE "C" NOT NULL,
    branch         text COLLATE "C" NOT NULL,
    integration_id text COLLATE "C" NOT NULL,
    issue_key      text COLLATE "C" NOT NULL,
    completion     text COLLATE "C" NOT NULL,
    done_json      text COLLATE "C" NOT NULL,
    state          text COLLATE "C" NOT NULL DEFAULT 'pending',
    attempt        bigint NOT NULL DEFAULT 0,
    next_at        timestamptz NOT NULL,
    expires_at     timestamptz NOT NULL,
    last_error     text COLLATE "C" NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    FOREIGN KEY (repo_id, branch, integration_id, issue_key)
        REFERENCES issue_links (repo_id, branch, integration_id, issue_key) ON DELETE CASCADE
);
CREATE UNIQUE INDEX issue_closes_once ON issue_closes (repo_id, branch, integration_id, issue_key, completion);
CREATE INDEX issue_closes_due ON issue_closes (next_at) WHERE state = 'pending';

CREATE UNIQUE INDEX integrations_one_github_tracker ON integrations (repo_id) WHERE kind = 'github' AND job = 'issues';

-- A ULID-shaped id: hex digits are Crockford base32 digits.
INSERT INTO integrations (id, repo_id, kind, job, settings_json, secrets_sealed, created_at, updated_at)
SELECT '0' || upper(substr(md5(random()::text || repos.id), 1, 25)), repos.id, 'github', 'issues',
       '{"prefixes":"#"}', ''::bytea,
       to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
       to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
FROM repos
WHERE repos.gh_owner <> '' AND repos.gh_repo <> '' AND repos.gh_installation_id <> 0;

-- +goose Down
DELETE FROM integrations WHERE kind = 'github' AND job = 'issues';
DROP INDEX integrations_one_github_tracker;
DROP TABLE issue_closes;
DROP TABLE issue_links;

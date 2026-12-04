-- The app tables on Postgres (docs/design/2026-10-30-app-tables-to-postgres.md,
-- "Schema"): the SQLite schema after its migration 00050, translated, plus
-- feedback_screenshots and app_import. TestBaselineMatchesSQLite holds it to
-- the SQLite migrations, kept frozen for the import's tests
-- (internal/server/appdb/sqlitefixture).
--
-- Translation rules: INTEGER is bigint, TEXT is text COLLATE "C" (SQLite
-- compares text byte by byte, and so does "C"; every text column carries
-- it, which the migration lint checks), BOOLEAN is boolean, BLOB is bytea.
-- Timestamps stay text (RFC 3339) or integer seconds and nanoseconds, and
-- integer flags stay bigint, as on SQLite. Column order is SQLite's, so
-- sqlc's generated structs keep their field order.

-- +goose Up

CREATE TABLE users (
    ulid                                text COLLATE "C" PRIMARY KEY,
    handle                              text COLLATE "C" NOT NULL UNIQUE,
    display_name                        text COLLATE "C" NOT NULL DEFAULT '',
    email                               text COLLATE "C" NOT NULL DEFAULT '',
    created_at                          text COLLATE "C" NOT NULL DEFAULT '',
    is_admin                            boolean NOT NULL DEFAULT false,
    github_id                           bigint NOT NULL DEFAULT 0,
    github_login                        text COLLATE "C" NOT NULL DEFAULT '',
    github_installations                text COLLATE "C" NOT NULL DEFAULT '[]',
    github_app_access_token             text COLLATE "C" NOT NULL DEFAULT '',
    github_app_access_token_expires_at  text COLLATE "C" NOT NULL DEFAULT '',
    github_app_refresh_token            text COLLATE "C" NOT NULL DEFAULT '',
    github_app_refresh_token_expires_at text COLLATE "C" NOT NULL DEFAULT '',
    github_avatar_url                   text COLLATE "C" NOT NULL DEFAULT '',     -- '' for dev_auth users: the UI shows initials
    disabled                            boolean NOT NULL DEFAULT false,
    post_as_self                        boolean NOT NULL DEFAULT false,
    invited_by                          text COLLATE "C" NOT NULL DEFAULT '',     -- the inviter's ulid; '' when not invited
    invite_quota                        bigint NOT NULL DEFAULT 10,
    changelog_seen_at                   text COLLATE "C" NOT NULL DEFAULT '',     -- '' never opened: read created_at
    github_pr_queue                     text COLLATE "C" NOT NULL DEFAULT '',     -- '' unset: until_approved
    time_zone                           text COLLATE "C" NOT NULL DEFAULT '',     -- IANA; '' read as UTC
    chart_mode                          text COLLATE "C" NOT NULL DEFAULT ''      -- 'activity' or 'commits'; '' read as activity
);
-- github_id 0 is the "no GitHub identity" sentinel, so only real ids are unique.
CREATE UNIQUE INDEX users_github_id_unique ON users (github_id) WHERE github_id <> 0;

CREATE TABLE devices (
    ulid                text COLLATE "C" PRIMARY KEY,
    user_ulid           text COLLATE "C" NOT NULL,
    name                text COLLATE "C" NOT NULL DEFAULT '',
    token_hash          text COLLATE "C" NOT NULL DEFAULT '',
    created_at          text COLLATE "C" NOT NULL DEFAULT '',
    last_seen_at        text COLLATE "C" NOT NULL DEFAULT '',
    last_seen_ip        text COLLATE "C" NOT NULL DEFAULT '',
    last_client_version text COLLATE "C" NOT NULL DEFAULT ''                      -- X-GS-Client-Version, written when it changes
);
CREATE UNIQUE INDEX devices_token_hash_unique ON devices (token_hash) WHERE token_hash <> '';
CREATE INDEX devices_user_ulid ON devices (user_ulid);

-- repos.id is the repo's stable ULID (#304): it places the repo on disk and
-- survives renames. (namespace, name) stays the key the per-repo tables
-- reference, with their cascades.
CREATE TABLE repos (
    namespace            text COLLATE "C" NOT NULL,
    name                 text COLLATE "C" NOT NULL,
    owner_ulid           text COLLATE "C" NOT NULL DEFAULT '',
    created_at           text COLLATE "C" NOT NULL DEFAULT '',
    visibility           text COLLATE "C" NOT NULL DEFAULT 'private',
    default_branch       text COLLATE "C" NOT NULL DEFAULT 'main',
    gh_owner             text COLLATE "C" NOT NULL DEFAULT '',
    gh_repo              text COLLATE "C" NOT NULL DEFAULT '',
    gh_repo_id           bigint NOT NULL DEFAULT 0,
    gh_installation_id   bigint NOT NULL DEFAULT 0,
    gh_mirror_enabled    boolean NOT NULL DEFAULT false,
    gh_last_mirror_ref   text COLLATE "C" NOT NULL DEFAULT '',
    gh_last_mirror_sha   text COLLATE "C" NOT NULL DEFAULT '',
    gh_last_mirror_at    text COLLATE "C" NOT NULL DEFAULT '',
    gh_last_mirror_error text COLLATE "C" NOT NULL DEFAULT '',
    allow_merge_commit   boolean NOT NULL DEFAULT true,
    allow_squash_merge   boolean NOT NULL DEFAULT true,
    allow_rebase_merge   boolean NOT NULL DEFAULT true,
    id                   text COLLATE "C" NOT NULL,
    gh_stars             bigint NOT NULL DEFAULT 0,
    gh_public            boolean NOT NULL DEFAULT false,
    gh_stats_at          text COLLATE "C" NOT NULL DEFAULT '',                    -- '' never: the reconcile poll fetches them
    PRIMARY KEY (namespace, name)
);
CREATE UNIQUE INDEX repos_id ON repos (id);

CREATE TABLE sessions (
    id         text COLLATE "C" PRIMARY KEY,
    user_ulid  text COLLATE "C" NOT NULL,
    csrf_token text COLLATE "C" NOT NULL DEFAULT '',
    expires_at bigint NOT NULL                                                    -- unix seconds
);

-- screenshot names the image's file, <id><extension>; the extension is its
-- MIME type. The bytes are in feedback_screenshots.
CREATE TABLE feedback (
    id             text COLLATE "C" PRIMARY KEY,
    kind           text COLLATE "C" NOT NULL,
    title          text COLLATE "C" NOT NULL,
    details        text COLLATE "C" NOT NULL DEFAULT '',
    created_at     text COLLATE "C" NOT NULL DEFAULT '',
    author_ulid    text COLLATE "C" NOT NULL DEFAULT '',
    screenshot     text COLLATE "C" NOT NULL DEFAULT '',
    page           text COLLATE "C" NOT NULL DEFAULT '',                          -- the in-app path the report came from
    response       text COLLATE "C" NOT NULL DEFAULT '',
    responded_at   text COLLATE "C" NOT NULL DEFAULT '',
    responder_ulid text COLLATE "C" NOT NULL DEFAULT '',
    status         text COLLATE "C" NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved')),
    archived_at    text COLLATE "C" NOT NULL DEFAULT '',
    visibility     text COLLATE "C" NOT NULL DEFAULT 'private' CHECK (visibility IN ('public', 'private')),
    build          text COLLATE "C" NOT NULL DEFAULT '',
    user_agent     text COLLATE "C" NOT NULL DEFAULT '',
    gs_version     text COLLATE "C" NOT NULL DEFAULT ''
);

CREATE TABLE feedback_votes (
    feedback_id text COLLATE "C" NOT NULL REFERENCES feedback (id) ON DELETE CASCADE,
    user_ulid   text COLLATE "C" NOT NULL,
    PRIMARY KEY (feedback_id, user_ulid)
);

-- New on Postgres: a feedback screenshot's bytes (at most 2 MiB), which
-- were a file in the data dir's feedback-assets folder.
CREATE TABLE feedback_screenshots (
    feedback_id text COLLATE "C" PRIMARY KEY REFERENCES feedback (id) ON DELETE CASCADE,
    body        bytea NOT NULL
);

-- The local projection of a linked repo's GitHub issues, pull requests,
-- their comments and reviews, and CI checks (githubinbound). deleted,
-- merged and draft are 0 or 1.
CREATE TABLE gh_issues (
    namespace         text COLLATE "C" NOT NULL,
    name              text COLLATE "C" NOT NULL,
    number            bigint NOT NULL,
    github_id         bigint NOT NULL DEFAULT 0,
    title             text COLLATE "C" NOT NULL DEFAULT '',
    body              text COLLATE "C" NOT NULL DEFAULT '',
    state             text COLLATE "C" NOT NULL DEFAULT 'open',
    author_login      text COLLATE "C" NOT NULL DEFAULT '',
    author_avatar_url text COLLATE "C" NOT NULL DEFAULT '',
    labels            text COLLATE "C" NOT NULL DEFAULT '[]',
    comments_count    bigint NOT NULL DEFAULT 0,
    html_url          text COLLATE "C" NOT NULL DEFAULT '',
    created_at        text COLLATE "C" NOT NULL DEFAULT '',
    updated_at        text COLLATE "C" NOT NULL DEFAULT '',
    closed_at         text COLLATE "C" NOT NULL DEFAULT '',
    deleted           bigint NOT NULL DEFAULT 0,
    state_reason      text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, name, number),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX gh_issues_list ON gh_issues (namespace, name, state, updated_at);

CREATE TABLE gh_issue_comments (
    namespace         text COLLATE "C" NOT NULL,
    name              text COLLATE "C" NOT NULL,
    github_id         bigint NOT NULL,
    issue_number      bigint NOT NULL,
    body              text COLLATE "C" NOT NULL DEFAULT '',
    author_login      text COLLATE "C" NOT NULL DEFAULT '',
    author_avatar_url text COLLATE "C" NOT NULL DEFAULT '',
    html_url          text COLLATE "C" NOT NULL DEFAULT '',
    origin            text COLLATE "C" NOT NULL DEFAULT 'github',
    author_ulid       text COLLATE "C" NOT NULL DEFAULT '',
    created_at        text COLLATE "C" NOT NULL DEFAULT '',
    updated_at        text COLLATE "C" NOT NULL DEFAULT '',
    deleted           bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (namespace, name, github_id),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX gh_issue_comments_by_issue ON gh_issue_comments (namespace, name, issue_number);

CREATE TABLE gh_checks (
    namespace    text COLLATE "C" NOT NULL,
    name         text COLLATE "C" NOT NULL,
    commit_sha   text COLLATE "C" NOT NULL,
    check_name   text COLLATE "C" NOT NULL,
    github_id    bigint NOT NULL DEFAULT 0,
    kind         text COLLATE "C" NOT NULL DEFAULT 'check_run',
    status       text COLLATE "C" NOT NULL DEFAULT '',
    conclusion   text COLLATE "C" NOT NULL DEFAULT '',
    details_url  text COLLATE "C" NOT NULL DEFAULT '',
    started_at   text COLLATE "C" NOT NULL DEFAULT '',
    completed_at text COLLATE "C" NOT NULL DEFAULT '',
    updated_at   text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, name, commit_sha, check_name),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX gh_checks_by_commit ON gh_checks (namespace, name, commit_sha);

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

CREATE TABLE admin_audit (
    id          text COLLATE "C" PRIMARY KEY,
    actor_ulid  text COLLATE "C" NOT NULL DEFAULT '',
    action      text COLLATE "C" NOT NULL DEFAULT '',
    target_type text COLLATE "C" NOT NULL DEFAULT '',
    target_id   text COLLATE "C" NOT NULL DEFAULT '',
    args        text COLLATE "C" NOT NULL DEFAULT '',
    created_at  text COLLATE "C" NOT NULL DEFAULT ''
);
CREATE INDEX admin_audit_created_at ON admin_audit (created_at);

CREATE TABLE gh_pull_requests (
    namespace             text COLLATE "C" NOT NULL,
    name                  text COLLATE "C" NOT NULL,
    number                bigint NOT NULL,
    github_id             bigint NOT NULL DEFAULT 0,
    title                 text COLLATE "C" NOT NULL DEFAULT '',
    body                  text COLLATE "C" NOT NULL DEFAULT '',
    state                 text COLLATE "C" NOT NULL DEFAULT 'open',
    merged                bigint NOT NULL DEFAULT 0,
    draft                 bigint NOT NULL DEFAULT 0,
    author_login          text COLLATE "C" NOT NULL DEFAULT '',
    author_avatar_url     text COLLATE "C" NOT NULL DEFAULT '',
    labels                text COLLATE "C" NOT NULL DEFAULT '[]',
    head_ref              text COLLATE "C" NOT NULL DEFAULT '',
    head_sha              text COLLATE "C" NOT NULL DEFAULT '',
    head_repo_full_name   text COLLATE "C" NOT NULL DEFAULT '',
    base_ref              text COLLATE "C" NOT NULL DEFAULT '',
    base_sha              text COLLATE "C" NOT NULL DEFAULT '',
    comments_count        bigint NOT NULL DEFAULT 0,
    review_comments_count bigint NOT NULL DEFAULT 0,
    html_url              text COLLATE "C" NOT NULL DEFAULT '',
    review_id             text COLLATE "C" NOT NULL DEFAULT '',
    created_at            text COLLATE "C" NOT NULL DEFAULT '',
    updated_at            text COLLATE "C" NOT NULL DEFAULT '',
    closed_at             text COLLATE "C" NOT NULL DEFAULT '',
    merged_at             text COLLATE "C" NOT NULL DEFAULT '',
    deleted               bigint NOT NULL DEFAULT 0,
    requested_reviewers   text COLLATE "C" NOT NULL DEFAULT '[]',                -- JSON [{"id": <GitHub user id>, "login": ...}]
    author_id             bigint NOT NULL DEFAULT 0,                              -- GitHub user id; 0 falls back to the login
    PRIMARY KEY (namespace, name, number),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX gh_pull_requests_list ON gh_pull_requests (namespace, name, state, updated_at);
CREATE INDEX gh_pull_requests_by_head ON gh_pull_requests (namespace, name, head_sha);

CREATE TABLE gh_pr_reviews (
    namespace         text COLLATE "C" NOT NULL,
    name              text COLLATE "C" NOT NULL,
    github_id         bigint NOT NULL,
    pr_number         bigint NOT NULL,
    state             text COLLATE "C" NOT NULL DEFAULT '',
    body              text COLLATE "C" NOT NULL DEFAULT '',
    author_login      text COLLATE "C" NOT NULL DEFAULT '',
    author_avatar_url text COLLATE "C" NOT NULL DEFAULT '',
    commit_sha        text COLLATE "C" NOT NULL DEFAULT '',
    html_url          text COLLATE "C" NOT NULL DEFAULT '',
    submitted_at      text COLLATE "C" NOT NULL DEFAULT '',
    updated_at        text COLLATE "C" NOT NULL DEFAULT '',
    deleted           bigint NOT NULL DEFAULT 0,
    author_id         bigint NOT NULL DEFAULT 0,                                  -- GitHub user id; 0 falls back to the login
    PRIMARY KEY (namespace, name, github_id),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX gh_pr_reviews_by_pr ON gh_pr_reviews (namespace, name, pr_number);

CREATE TABLE gh_pr_review_comments (
    namespace         text COLLATE "C" NOT NULL,
    name              text COLLATE "C" NOT NULL,
    github_id         bigint NOT NULL,
    pr_number         bigint NOT NULL,
    review_github_id  bigint NOT NULL DEFAULT 0,
    in_reply_to_id    bigint NOT NULL DEFAULT 0,
    body              text COLLATE "C" NOT NULL DEFAULT '',
    author_login      text COLLATE "C" NOT NULL DEFAULT '',
    author_avatar_url text COLLATE "C" NOT NULL DEFAULT '',
    path              text COLLATE "C" NOT NULL DEFAULT '',
    line              bigint NOT NULL DEFAULT 0,
    side              text COLLATE "C" NOT NULL DEFAULT '',
    commit_sha        text COLLATE "C" NOT NULL DEFAULT '',
    diff_hunk         text COLLATE "C" NOT NULL DEFAULT '',
    html_url          text COLLATE "C" NOT NULL DEFAULT '',
    origin            text COLLATE "C" NOT NULL DEFAULT 'github',
    author_ulid       text COLLATE "C" NOT NULL DEFAULT '',
    created_at        text COLLATE "C" NOT NULL DEFAULT '',
    updated_at        text COLLATE "C" NOT NULL DEFAULT '',
    deleted           bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (namespace, name, github_id),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX gh_pr_review_comments_by_pr ON gh_pr_review_comments (namespace, name, pr_number);

CREATE TABLE stack_automerge (
    namespace  text COLLATE "C" NOT NULL,
    name       text COLLATE "C" NOT NULL,
    branch     text COLLATE "C" NOT NULL,
    enabled    bigint NOT NULL DEFAULT 0,
    created_at text COLLATE "C" NOT NULL DEFAULT '',
    updated_at text COLLATE "C" NOT NULL DEFAULT '',
    expected_tips text COLLATE "C" NOT NULL DEFAULT '',
    disarm     text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, name, branch),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX stack_automerge_enabled ON stack_automerge (namespace, name, enabled);

-- GitHub-organization namespaces: they own repos and have no credentials.
-- handle is the lowercased GitHub org login; created_by_ulid is provenance
-- only (org_members holds the owners).
CREATE TABLE org_namespaces (
    handle          text COLLATE "C" PRIMARY KEY,
    github_owner    text COLLATE "C" NOT NULL,
    github_id       bigint NOT NULL DEFAULT 0,
    installation_id bigint NOT NULL DEFAULT 0,
    display_name    text COLLATE "C" NOT NULL DEFAULT '',
    avatar_url      text COLLATE "C" NOT NULL DEFAULT '',
    created_by_ulid text COLLATE "C" NOT NULL,
    created_at      text COLLATE "C" NOT NULL DEFAULT ''
);

CREATE TABLE account_plans (
    namespace  text COLLATE "C" PRIMARY KEY,
    tier       text COLLATE "C" NOT NULL DEFAULT 'free' CHECK (tier IN ('free', 'pro', 'max')),
    updated_at text COLLATE "C" NOT NULL DEFAULT '',
    managed_by text COLLATE "C" NOT NULL DEFAULT 'manual'
);

-- The durable inbox for inbound GitHub webhook deliveries, deduped by
-- GitHub's delivery id. status is pending, done, failed or parked.
CREATE TABLE webhook_events (
    id           bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    delivery_id  text COLLATE "C" NOT NULL UNIQUE,
    event_type   text COLLATE "C" NOT NULL,
    payload      bytea NOT NULL,
    status       text COLLATE "C" NOT NULL DEFAULT 'pending',
    attempts     bigint NOT NULL DEFAULT 0,
    last_error   text COLLATE "C" NOT NULL DEFAULT '',
    received_at  bigint NOT NULL,                                                 -- unix nanoseconds
    processed_at bigint NOT NULL DEFAULT 0                                        -- unix nanoseconds; 0 until processed
);
CREATE INDEX webhook_events_pending ON webhook_events (id) WHERE status = 'pending';

-- GitStack-owned org membership; GitHub sync seeds it but never removes or
-- demotes.
CREATE TABLE org_members (
    org_handle text COLLATE "C" NOT NULL REFERENCES org_namespaces (handle),
    user_ulid  text COLLATE "C" NOT NULL,
    role       text COLLATE "C" NOT NULL CHECK (role IN ('owner', 'admin', 'member')),
    created_at text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (org_handle, user_ulid)
);
CREATE INDEX idx_org_members_user ON org_members (user_ulid);

-- Per-ref GitHub mirror push status (#151). sha is the last tip confirmed
-- on GitHub, on a failing row too ('' when none).
CREATE TABLE repo_mirror_refs (
    namespace text COLLATE "C" NOT NULL,
    name      text COLLATE "C" NOT NULL,
    ref       text COLLATE "C" NOT NULL,
    sha       text COLLATE "C" NOT NULL DEFAULT '',
    at        text COLLATE "C" NOT NULL DEFAULT '',
    error     text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, name, ref),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);

-- Single-use invites (#170). token_hash is auth.HashToken of the raw
-- token, which only the invite link carries.
CREATE TABLE invites (
    ulid            text COLLATE "C" PRIMARY KEY,
    inviter_ulid    text COLLATE "C" NOT NULL,
    email           text COLLATE "C" NOT NULL DEFAULT '',
    token_hash      text COLLATE "C" NOT NULL UNIQUE,
    status          text COLLATE "C" NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'accepted', 'revoked', 'expired')),
    created_at      text COLLATE "C" NOT NULL DEFAULT '',
    expires_at      text COLLATE "C" NOT NULL DEFAULT '',
    redeemed_at     text COLLATE "C" NOT NULL DEFAULT '',
    redeemed_by     text COLLATE "C" NOT NULL DEFAULT '',
    delivery_status text COLLATE "C" NOT NULL DEFAULT 'none'
        CHECK (delivery_status IN ('none', 'pending', 'sent', 'failed')),
    delivery_error  text COLLATE "C" NOT NULL DEFAULT ''
);
CREATE INDEX invites_inviter ON invites (inviter_ulid);

CREATE TABLE billing_customers (
    namespace          text COLLATE "C" PRIMARY KEY,
    stripe_customer_id text COLLATE "C" NOT NULL UNIQUE,
    created_by_ulid    text COLLATE "C" NOT NULL,
    created_at         text COLLATE "C" NOT NULL DEFAULT ''
);

CREATE TABLE billing_subscriptions (
    stripe_subscription_id text COLLATE "C" PRIMARY KEY,
    namespace              text COLLATE "C" NOT NULL,
    status                 text COLLATE "C" NOT NULL,
    price_id               text COLLATE "C" NOT NULL,
    quantity               bigint NOT NULL DEFAULT 1,
    current_period_end     text COLLATE "C" NOT NULL DEFAULT '',
    grace_until            text COLLATE "C" NOT NULL DEFAULT '',
    updated_at             text COLLATE "C" NOT NULL DEFAULT '',
    stripe_customer_id     text COLLATE "C" NOT NULL DEFAULT ''                   -- '' is the namespace's current customer
);
CREATE INDEX billing_subscriptions_namespace ON billing_subscriptions (namespace);

CREATE TABLE billing_events (
    stripe_event_id text COLLATE "C" PRIMARY KEY,
    type            text COLLATE "C" NOT NULL,
    payload         text COLLATE "C" NOT NULL,
    received_at     text COLLATE "C" NOT NULL DEFAULT '',
    processed_at    text COLLATE "C" NOT NULL DEFAULT '',
    error           text COLLATE "C" NOT NULL DEFAULT ''
);

-- The one open Stripe Checkout Session per namespace, so a new checkout can
-- expire the one it supersedes.
CREATE TABLE billing_checkout_sessions (
    namespace         text COLLATE "C" PRIMARY KEY,
    stripe_session_id text COLLATE "C" NOT NULL,
    created_at        text COLLATE "C" NOT NULL DEFAULT ''
);

-- Monthly sync-operation counters: month is UTC 'YYYY-MM', kind is 'push'
-- or 'mirror'. Old months are kept as usage history.
CREATE TABLE sync_usage (
    namespace text COLLATE "C" NOT NULL,
    month     text COLLATE "C" NOT NULL,
    kind      text COLLATE "C" NOT NULL,
    ops       bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (namespace, month, kind)
);

-- The latest size the git side reported for each repo (#303). No foreign
-- key on purpose: an import reports its repo's size before the app
-- registers it. repo_sizes_follow_repo keeps the rows in step with repos
-- instead.
CREATE TABLE repo_sizes (
    namespace   text COLLATE "C" NOT NULL,
    name        text COLLATE "C" NOT NULL,
    bytes       bigint NOT NULL,
    measured_at bigint NOT NULL,                                                  -- unix nanoseconds
    PRIMARY KEY (namespace, name)
);

-- A renamed repo carries its size row, and a deleted one drops it.
-- +goose StatementBegin
CREATE FUNCTION repo_sizes_follow_repo() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        DELETE FROM repo_sizes WHERE namespace = OLD.namespace AND name = OLD.name;
    ELSIF OLD.namespace <> NEW.namespace OR OLD.name <> NEW.name THEN
        DELETE FROM repo_sizes WHERE namespace = NEW.namespace AND name = NEW.name;
        UPDATE repo_sizes SET namespace = NEW.namespace, name = NEW.name
        WHERE namespace = OLD.namespace AND name = OLD.name;
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER repo_sizes_follow_repo
AFTER UPDATE OF namespace, name OR DELETE ON repos
FOR EACH ROW EXECUTE FUNCTION repo_sizes_follow_repo();

-- An owner's or admin's removal of a user from an org, so membership sync
-- never re-adds them. Only an explicit add clears it.
CREATE TABLE org_member_removals (
    org_handle text COLLATE "C" NOT NULL REFERENCES org_namespaces (handle),
    user_ulid  text COLLATE "C" NOT NULL,
    removed_at text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (org_handle, user_ulid)
);

-- Who may read, write or own a repo beyond its owner and its org's members.
CREATE TABLE repo_grants (
    namespace  text COLLATE "C" NOT NULL,
    name       text COLLATE "C" NOT NULL,
    user_ulid  text COLLATE "C" NOT NULL,
    role       text COLLATE "C" NOT NULL CHECK (role IN ('owner', 'write', 'read')),
    created_at text COLLATE "C" NOT NULL DEFAULT '',
    created_by text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, name, user_ulid),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX idx_repo_grants_user ON repo_grants (user_ulid);

-- The profile contribution chart: one row per user, local day
-- ('YYYY-MM-DD' in their time zone when written) and repo (repos.id, with
-- no foreign key: a deleted repo's rows are dropped at read time). The
-- primary key serves the chart's range read.
CREATE TABLE user_activity_days (
    user_ulid   text COLLATE "C" NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    day         text COLLATE "C" NOT NULL,
    repo_id     text COLLATE "C" NOT NULL,
    pushes      bigint NOT NULL DEFAULT 0,
    lands       bigint NOT NULL DEFAULT 0,
    approvals   bigint NOT NULL DEFAULT 0,
    stacks      bigint NOT NULL DEFAULT 0,
    deep_stacks bigint NOT NULL DEFAULT 0,
    commits     bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (user_ulid, day, repo_id)
);
-- How a rebuild finds one repo's commit counts without scanning everyone's.
CREATE INDEX user_activity_days_repo_commits ON user_activity_days (repo_id) WHERE commits > 0;

-- How far each repo's default branch is counted into user_activity_days.commits.
CREATE TABLE repo_commit_index (
    repo_id    text COLLATE "C" NOT NULL PRIMARY KEY,
    branch     text COLLATE "C" NOT NULL,
    tip        text COLLATE "C" NOT NULL,
    indexed_at text COLLATE "C" NOT NULL
);

-- Batch GitHub imports from the import page. Item timestamps are
-- fixed-width UTC ('2006-01-02T15:04:05.000Z') so they compare as text.
CREATE TABLE import_batches (
    id         text COLLATE "C" NOT NULL PRIMARY KEY,
    owner_ulid text COLLATE "C" NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    created_at text COLLATE "C" NOT NULL
);
CREATE INDEX idx_import_batches_owner ON import_batches (owner_ulid, created_at);

CREATE TABLE import_batch_items (
    id               text COLLATE "C" NOT NULL PRIMARY KEY,
    batch_id         text COLLATE "C" NOT NULL REFERENCES import_batches (id) ON DELETE CASCADE,
    kind             text COLLATE "C" NOT NULL,                                   -- 'org' or 'repo'
    namespace        text COLLATE "C" NOT NULL,
    github_owner     text COLLATE "C" NOT NULL,
    github_repo      text COLLATE "C" NOT NULL DEFAULT '',
    owner_avatar_url text COLLATE "C" NOT NULL DEFAULT '',
    owner_github_id  bigint NOT NULL DEFAULT 0,
    installation_id  bigint NOT NULL DEFAULT 0,
    size_bytes       bigint NOT NULL DEFAULT 0,
    status           text COLLATE "C" NOT NULL DEFAULT 'queued',
    error_code       text COLLATE "C" NOT NULL DEFAULT '',
    error_message    text COLLATE "C" NOT NULL DEFAULT '',
    attempts         bigint NOT NULL DEFAULT 0,
    not_before       text COLLATE "C" NOT NULL DEFAULT '',
    result_namespace text COLLATE "C" NOT NULL DEFAULT '',
    result_name      text COLLATE "C" NOT NULL DEFAULT '',
    backfill         text COLLATE "C" NOT NULL DEFAULT '',
    created_at       text COLLATE "C" NOT NULL,
    started_at       text COLLATE "C" NOT NULL DEFAULT '',
    finished_at      text COLLATE "C" NOT NULL DEFAULT ''
);
CREATE INDEX idx_import_batch_items_batch ON import_batch_items (batch_id, id);
CREATE INDEX idx_import_batch_items_status ON import_batch_items (status, not_before);
CREATE INDEX idx_import_batch_items_backfill ON import_batch_items (backfill, finished_at);

-- The auto-revert watcher (docs/design/2026-10-17-auto-revert-on-red.md):
-- one row per land whose top commit turned a required check red. Every
-- update is a compare-and-set on version.
CREATE TABLE land_reds (
    namespace     text COLLATE "C" NOT NULL,
    name          text COLLATE "C" NOT NULL,
    top_sha       text COLLATE "C" NOT NULL,
    state         text COLLATE "C" NOT NULL,
    version       bigint NOT NULL DEFAULT 1,
    revert_branch text COLLATE "C" NOT NULL DEFAULT '',
    data          text COLLATE "C" NOT NULL DEFAULT '{}',
    created_at    text COLLATE "C" NOT NULL,
    updated_at    text COLLATE "C" NOT NULL,
    PRIMARY KEY (namespace, name, top_sha),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX land_reds_open ON land_reds (state) WHERE state IN ('retrying', 'searching', 'reverting');
CREATE INDEX land_reds_revert_branch ON land_reds (namespace, name, revert_branch) WHERE revert_branch <> '';

CREATE TABLE land_red_commits (
    namespace text COLLATE "C" NOT NULL,
    name      text COLLATE "C" NOT NULL,
    sha       text COLLATE "C" NOT NULL,
    top_sha   text COLLATE "C" NOT NULL,
    PRIMARY KEY (namespace, name, sha),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);

CREATE TABLE reverted_reviews (
    namespace        text COLLATE "C" NOT NULL,
    name             text COLLATE "C" NOT NULL,
    review_id        text COLLATE "C" NOT NULL,
    revert_review_id text COLLATE "C" NOT NULL,
    base_branch      text COLLATE "C" NOT NULL,
    red_sha          text COLLATE "C" NOT NULL,
    checks           text COLLATE "C" NOT NULL DEFAULT '[]',
    reverted_at      text COLLATE "C" NOT NULL,
    PRIMARY KEY (namespace, name, review_id),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);

-- Pinned repositories, position 0..n-1 per namespace, pointing at the repo
-- by its id so renames keep the pin.
CREATE TABLE namespace_pins (
    namespace  text COLLATE "C" NOT NULL,
    position   bigint NOT NULL,
    repo_id    text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    created_at text COLLATE "C" NOT NULL,
    PRIMARY KEY (namespace, position),
    UNIQUE (namespace, repo_id)
);
CREATE INDEX namespace_pins_repo ON namespace_pins (repo_id);

-- Every email verified for a user, stored lowercased. Not unique across
-- users: matching treats an email two users hold as nobody's.
CREATE TABLE user_emails (
    user_ulid   text COLLATE "C" NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    email       text COLLATE "C" NOT NULL,
    source      text COLLATE "C" NOT NULL,
    verified_at text COLLATE "C" NOT NULL,
    PRIMARY KEY (user_ulid, email)
);
CREATE INDEX user_emails_email ON user_emails (email);

-- One namespace for user and org handles: every user and org insert,
-- handle change and delete writes its row here in the same transaction.
CREATE TABLE handles (
    handle text COLLATE "C" PRIMARY KEY,
    kind   text COLLATE "C" NOT NULL CHECK (kind IN ('user', 'org'))
);

-- What a new account did on a UTC day, for the new-account rate limits on
-- contributor lanes: a lane push and a comment each count one.
CREATE TABLE account_daily_usage (
    user_ulid text COLLATE "C" NOT NULL,
    day       text COLLATE "C" NOT NULL,
    kind      text COLLATE "C" NOT NULL,
    n         bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (user_ulid, day, kind)
);

-- The users a repo's maintainers blocked: their pushes and comments on the
-- repo are refused and their lanes in it dropped.
CREATE TABLE repo_blocks (
    namespace  text COLLATE "C" NOT NULL,
    name       text COLLATE "C" NOT NULL,
    user_ulid  text COLLATE "C" NOT NULL,
    created_at text COLLATE "C" NOT NULL DEFAULT '',
    created_by text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, name, user_ulid),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);

-- The review comments a repo's maintainers hid; the comment stays in the
-- review data and is served without its body.
CREATE TABLE hidden_comments (
    namespace  text COLLATE "C" NOT NULL,
    name       text COLLATE "C" NOT NULL,
    comment_id text COLLATE "C" NOT NULL,
    created_at text COLLATE "C" NOT NULL DEFAULT '',
    created_by text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, name, comment_id),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);

-- A contributor's agreement to a repo's CLA: the account, the repo and the
-- blob of the CLA file they agreed to (docs/design/2026-10-31-open-source.md,
-- "The CLA gate").
CREATE TABLE cla_agreements (
    namespace text COLLATE "C" NOT NULL,
    name      text COLLATE "C" NOT NULL,
    user_ulid text COLLATE "C" NOT NULL,
    blob_sha  text COLLATE "C" NOT NULL,
    agreed_at text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, name, user_ulid, blob_sha),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);

-- The cache of app entities (internal/server/entitycache): a statement
-- that writes a table it reads sends NOTIFY on the entity_cache channel,
-- with the table's name, in the statement's transaction, so every
-- server's listener drops what it holds from that table when the write
-- commits, whichever server or process made it. It writes no row, so two
-- transactions writing one table never conflict over a shared one.
-- entity_cache_versions is the table SQLite's migration 00050 bumps from
-- three row triggers a table; it stays here, empty, for the schema's
-- parity with SQLite, and nothing on Postgres reads or writes it.
CREATE TABLE entity_cache_versions (
    tbl     text COLLATE "C" PRIMARY KEY,
    version bigint NOT NULL
);

-- +goose StatementBegin
CREATE FUNCTION entity_cache_bump() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('entity_cache', TG_TABLE_NAME);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER users_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON users
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();
CREATE TRIGGER org_members_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON org_members
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();
CREATE TRIGGER org_namespaces_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON org_namespaces
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();
CREATE TRIGGER repos_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON repos
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();
CREATE TRIGGER repo_grants_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON repo_grants
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();
CREATE TRIGGER account_plans_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON account_plans
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();
CREATE TRIGGER billing_customers_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON billing_customers
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();
CREATE TRIGGER billing_subscriptions_cache
AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON billing_subscriptions
FOR EACH STATEMENT EXECUTE FUNCTION entity_cache_bump();

-- New on Postgres: the import of the SQLite file (gitstack-server appdb
-- import), or a fresh install's first migration (source ''). The server
-- waits while the file exists and this table has no row. tables is JSON:
-- each table's row count and SHA-256, as the import verified them.
CREATE TABLE app_import (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    imported_at   text COLLATE "C" NOT NULL,                                      -- RFC 3339 UTC
    source        text COLLATE "C" NOT NULL DEFAULT '',
    source_bytes  bigint NOT NULL DEFAULT 0,
    source_mtime  text COLLATE "C" NOT NULL DEFAULT '',
    goose_version bigint NOT NULL DEFAULT 0,                                      -- the SQLite file's last migration
    tables        text COLLATE "C" NOT NULL DEFAULT '{}',
    method        text COLLATE "C" NOT NULL DEFAULT ''                         -- command, boot (a server's gate) or fresh
);

-- +goose Down
DROP TABLE app_import;
DROP TABLE entity_cache_versions;
DROP TABLE cla_agreements;
DROP TABLE hidden_comments;
DROP TABLE repo_blocks;
DROP TABLE account_daily_usage;
DROP TABLE handles;
DROP TABLE user_emails;
DROP TABLE namespace_pins;
DROP TABLE reverted_reviews;
DROP TABLE land_red_commits;
DROP TABLE land_reds;
DROP TABLE import_batch_items;
DROP TABLE import_batches;
DROP TABLE repo_commit_index;
DROP TABLE user_activity_days;
DROP TABLE repo_grants;
DROP TABLE org_member_removals;
DROP TRIGGER repo_sizes_follow_repo ON repos;
DROP FUNCTION repo_sizes_follow_repo();
DROP TABLE repo_sizes;
DROP TABLE sync_usage;
DROP TABLE billing_checkout_sessions;
DROP TABLE billing_events;
DROP TABLE billing_subscriptions;
DROP TABLE billing_customers;
DROP TABLE invites;
DROP TABLE repo_mirror_refs;
DROP TABLE org_members;
DROP TABLE webhook_events;
DROP TABLE account_plans;
DROP TABLE org_namespaces;
DROP TABLE stack_automerge;
DROP TABLE gh_pr_review_comments;
DROP TABLE gh_pr_reviews;
DROP TABLE gh_pull_requests;
DROP TABLE admin_audit;
DROP TABLE gh_review_issue_links;
DROP TABLE gh_checks;
DROP TABLE gh_issue_comments;
DROP TABLE gh_issues;
DROP TABLE feedback_screenshots;
DROP TABLE feedback_votes;
DROP TABLE feedback;
DROP TABLE sessions;
DROP TABLE repos;
DROP TABLE devices;
DROP TABLE users;
DROP FUNCTION entity_cache_bump();

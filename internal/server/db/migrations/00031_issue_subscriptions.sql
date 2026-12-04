-- Who follows an issue, for the issue emails: a row per person and issue,
-- keyed as issue_events names an issue (the tracker's integration and its
-- own key). Filing, commenting on or being assigned an issue subscribes
-- a person; the issue page's Subscribe and Unsubscribe set subscribed.
-- An unsubscribe keeps its row (subscribed false), so a later comment does
-- not subscribe them again.
--
-- notified_at is the created_at of the newest event the person has had,
-- or was not owed (their own changes, a burst before they subscribed):
-- the email job sends each subscriber what came after it, once an issue
-- has been quiet for a moment, and moves it on.
--
-- users.issue_email is the person's setting for these emails (Settings,
-- Account); off sends them none and keeps their subscriptions.
--
-- It adds a table and a column with a default. A build from before it
-- never reads either.

-- +goose Up
CREATE TABLE issue_subscriptions (
    repo_id        text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    integration_id text COLLATE "C" NOT NULL,
    issue_key      text COLLATE "C" NOT NULL,
    user_id        text COLLATE "C" NOT NULL,
    subscribed     boolean NOT NULL,
    notified_at    text COLLATE "C" NOT NULL DEFAULT '',
    created_at     text COLLATE "C" NOT NULL,
    updated_at     text COLLATE "C" NOT NULL,
    PRIMARY KEY (integration_id, issue_key, user_id)
);
CREATE INDEX issue_subscriptions_by_user ON issue_subscriptions (user_id);

ALTER TABLE users ADD COLUMN issue_email boolean NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE users DROP COLUMN issue_email;
DROP TABLE issue_subscriptions;

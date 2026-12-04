-- The server's errors by the hour (internal/server/errcount), for the usage
-- ping's errors of the last 24 hours. Each server counts in memory and adds
-- its counts here about once a minute, so the rows hold every server's,
-- across restarts. Rows older than a week are deleted as counts are added.
--
-- It only adds a table. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE TABLE error_counts (
    -- the UTC hour the errors happened in
    hour  timestamptz NOT NULL,
    -- http_5xx, panic, email_failed, mirror_push_failed or job_error
    kind  text COLLATE "C" NOT NULL,
    -- the background job, for job_error; '' for the rest
    name  text COLLATE "C" NOT NULL DEFAULT '',
    count bigint NOT NULL,
    PRIMARY KEY (hour, kind, name)
);

-- +goose Down
DROP TABLE error_counts;

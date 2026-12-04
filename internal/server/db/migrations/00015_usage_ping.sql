-- The usage ping's schedule (internal/server/usageping): one row, the
-- time of the next ping. A server sends only after it moves next_at on
-- to a time in the next day (a claim, FOR UPDATE SKIP LOCKED), so however
-- many servers run the job, each ping time is claimed once, and a ping
-- that failed waits for the next day's.
--
-- It only adds a table. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE TABLE usage_ping (
    id      boolean PRIMARY KEY DEFAULT true CHECK (id),
    next_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE usage_ping;

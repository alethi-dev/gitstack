-- users_by_lower_github_login: the vouch gate finds the accounts a trust
-- list entry names by GitHub login, compared lowercased as Vouch compares
-- them (docs/design/2026-11-24-vouch.md, Identity mapping): a lane push
-- whose pusher is vouched under github:<login> asks whether another
-- account holds the same login, and the repo settings page matches every
-- entry to its account.
--
-- It only adds an index. A build from before it never uses it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE INDEX users_by_lower_github_login ON users (lower(github_login)) WHERE github_login <> '';

-- +goose Down
DROP INDEX users_by_lower_github_login;

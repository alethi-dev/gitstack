-- scoped_tokens: credentials narrower than an account
-- (docs/design/2026-12-24-scoped-tokens.md). A scoped token acts as the
-- user who made it, in one repo (bound by its stable id, so a rename keeps
-- it working and a new repo under the old name never inherits it), within
-- its scopes: read always, push for the branches its patterns match.
--
-- scopes and branches are comma-joined lists, as on integration_tokens.
-- Only the SHA-256 of the token is stored (hash). expires_at is required:
-- RFC 3339 UTC text, as the other timestamps here.
--
-- It adds a table. A build from before it never reads it.

-- +goose Up
CREATE TABLE scoped_tokens (
    id           text COLLATE "C" PRIMARY KEY,
    user_ulid    text COLLATE "C" NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    repo_id      text COLLATE "C" NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    name         text COLLATE "C" NOT NULL,
    hash         text COLLATE "C" NOT NULL UNIQUE,
    scopes       text COLLATE "C" NOT NULL,
    branches     text COLLATE "C" NOT NULL DEFAULT '',
    expires_at   text COLLATE "C" NOT NULL,
    created_at   text COLLATE "C" NOT NULL,
    last_used_at text COLLATE "C" NOT NULL DEFAULT '',
    last_used_ip text COLLATE "C" NOT NULL DEFAULT ''
);
CREATE INDEX scoped_tokens_by_user ON scoped_tokens (user_ulid);
CREATE INDEX scoped_tokens_by_repo ON scoped_tokens (repo_id);

-- +goose Down
DROP TABLE scoped_tokens;

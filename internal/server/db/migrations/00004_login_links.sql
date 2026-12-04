-- Recovery login links (docs/design/2026-11-01-sign-in.md, "Recovery login
-- link"): `gitstack-server admin login-link <handle>` mints one for an
-- operator to hand to a user who cannot sign in. Only the token's hash is
-- stored; the token itself is printed once, to the operator's terminal.
--
-- A link is used at most once (used_at is set by the statement that
-- consumes it) and lasts 10 minutes. Its session is restricted to the
-- recovery page until the user adds a sign-in method. admin marks a link
-- minted with --admin: the user becomes a site admin only when the
-- recovery completes, never at the link's use.

-- +goose Up
CREATE TABLE login_links (
    -- "sha256:<hex>" of the token (auth.HashToken), like device tokens.
    token_hash text COLLATE "C" PRIMARY KEY,
    user_ulid  text COLLATE "C" NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    admin      boolean NOT NULL DEFAULT false,
    created_at text COLLATE "C" NOT NULL,
    -- unix seconds
    expires_at bigint NOT NULL,
    used_at    text COLLATE "C" NOT NULL DEFAULT ''
);
CREATE INDEX login_links_user ON login_links (user_ulid);

-- +goose Down
DROP TABLE login_links;

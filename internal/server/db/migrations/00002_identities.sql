-- Sign-in identities (docs/design/2026-11-01-sign-in.md, "Data model"):
-- every way a user signs in, keyed by the provider's own name for the
-- account. users.github_id stays as the user's connected GitHub account;
-- a user's github identity, when there is one, has it as its subject.
--
-- The fill gives every user with a GitHub account its github identity, so
-- GitHub sign-in reads this table from the deploy that adds it. Users with
-- no GitHub account (dev-auth users, the demo personas: github_id 0) get
-- none, and sign in as before or not at all.

-- +goose Up
CREATE TABLE identities (
    user_ulid    text COLLATE "C" NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    -- 'github', 'passkey', 'oidc' today; Go validates it, no CHECK, so a
    -- new method needs no constraint change.
    method       text COLLATE "C" NOT NULL,
    -- oidc: the issuer URL; passkey: the RP ID it was made for; github: ''.
    provider     text COLLATE "C" NOT NULL DEFAULT '',
    -- github: numeric user id; oidc: the sub claim; passkey: base64url
    -- credential id.
    subject      text COLLATE "C" NOT NULL,
    -- passkey: the user's label; github: login at link time; oidc: the
    -- provider's display name for the account.
    name         text COLLATE "C" NOT NULL DEFAULT '',
    -- passkey: credential JSON (public key, sign count, flags,
    -- transports, AAGUID); '' for github and oidc.
    credential   text COLLATE "C" NOT NULL DEFAULT '',
    created_at   text COLLATE "C" NOT NULL,
    last_used_at text COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (method, provider, subject)
);
CREATE INDEX identities_user ON identities (user_ulid);
CREATE UNIQUE INDEX identities_one_github ON identities (user_ulid) WHERE method = 'github';
INSERT INTO identities (user_ulid, method, provider, subject, name, created_at)
SELECT ulid, 'github', '', github_id::text, github_login, created_at
FROM users WHERE github_id != 0;

-- +goose Down
DROP TABLE identities;

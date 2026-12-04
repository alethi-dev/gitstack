-- Server settings an admin changes in the app, beside the env variables
-- that set them (docs/design/2026-11-11-setup-wizard.md): who can sign
-- up, the GitHub App the setup wizard made, the usage ping. An env
-- variable, when set, decides over its row; the hosted service sets them
-- all.
--
-- A secret's value is sealed under GITSTACK_SECRET_KEY with the setting's
-- name bound in, so it opens only under that key and only as that
-- setting. Startup opens every sealed row and refuses to start when one
-- does not.

-- +goose Up
CREATE TABLE server_settings (
    name       text COLLATE "C" PRIMARY KEY,
    value      text COLLATE "C" NOT NULL,
    sealed     boolean NOT NULL DEFAULT false,
    updated_at text COLLATE "C" NOT NULL,
    -- the admin who saved it; '' when the server wrote it (instance_id)
    updated_by text COLLATE "C" NOT NULL DEFAULT ''
);

-- +goose Down
DROP TABLE server_settings;

-- integrations.secret_by: who made the integration's current secrets,
-- its webhook signing secret among them. Create sets it to the creator;
-- making a new signing secret sets it to whoever made it. A signing
-- secret that verifies deliveries to GitStack stops working once that
-- person no longer administers the repo, as an integration token does
-- once its created_by does.
--
-- Rows from before it read '', unattributed, and keep working: there is
-- no backfill (integrations.created_by is who connected it, not who made
-- a secret replaced since).
--
-- It only adds a column with a default. A build from before it never
-- reads it, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE integrations ADD COLUMN secret_by text COLLATE "C" NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE integrations DROP COLUMN secret_by;

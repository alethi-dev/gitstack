-- A gs token can be minted as an agent's (gs login --agent): what is pushed
-- or approved with it counts as an agent's
-- (docs/design/2026-12-03-policy-star.md, Agent tokens). The flag is set
-- when the device is created and never changes.
--
-- It adds one column with a default. A build from before it never reads
-- it, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE devices ADD COLUMN agent boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE devices DROP COLUMN agent;

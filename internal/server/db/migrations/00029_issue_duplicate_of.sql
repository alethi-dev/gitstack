-- An issue closed as a duplicate names the issue it repeats
-- (state_reason 'duplicate'). duplicate_of holds that issue as
-- "<integration id>/<key>", so it reads the same after a tracker's prefix
-- changes and may name an issue of another tracker of the repo (a GitHub
-- issue); '' for any other issue. A reopen or another close clears it.
--
-- It adds a column with a default. A build from before it never writes
-- the column and reads the reason 'duplicate' as a plain close.

-- +goose Up
ALTER TABLE issues ADD COLUMN duplicate_of text COLLATE "C" NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE issues DROP COLUMN duplicate_of;

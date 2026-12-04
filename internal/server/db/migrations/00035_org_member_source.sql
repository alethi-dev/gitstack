-- source records who put an org membership row there. 'github' is a row
-- the GitHub sync added because GitHub said the person is an admin of the
-- org there; GitHub may take such a row away again when the person leaves
-- the GitHub org or stops being an admin of it. 'manual' is every other row:
-- the org's seeded owner, a member an owner or admin added by hand, and a
-- GitHub row an owner or admin has since changed the role of. GitHub never
-- removes a manual row.
--
-- Rows from before it read as manual, so nothing that exists now is ever
-- removed by GitHub; no backfill is needed (the hosted server has one real
-- user). A build from before it never reads the column, and the rows it
-- writes keep the default.

-- +goose Up
ALTER TABLE org_members ADD COLUMN source text COLLATE "C" NOT NULL DEFAULT 'manual'
    CHECK (source IN ('github', 'manual'));

-- +goose Down
ALTER TABLE org_members DROP COLUMN source;

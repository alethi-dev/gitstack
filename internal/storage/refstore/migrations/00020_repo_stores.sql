-- A repo's storage under an id of its own
-- (docs/design/2026-12-26-rewrite-landed-history.md, "A repo's storage
-- gets its own id"). A repo with no row here keeps its data under its own
-- id, as every repo did before; rewriting a repo's history builds a new
-- store beside the old one and points the repo at it.
--
-- No foreign key to repo_state: a server from before this table purges a
-- store without knowing of the row.

-- +goose Up
CREATE TABLE repo_stores (
    repo_id  text PRIMARY KEY,      -- the repo's id in the app
    store_id text NOT NULL UNIQUE   -- the repo_state row that holds its data
);

-- When a store that is marked deleted may be purged, in place of the
-- general age: 'infinity' holds it until someone sets a date. Null is the
-- general age, counted from deleted_at. A server from before this column
-- goes by the age alone, which is longer than any date set here.
ALTER TABLE repo_state ADD COLUMN purge_after timestamptz;

-- +goose Down
ALTER TABLE repo_state DROP COLUMN purge_after;
DROP TABLE repo_stores;

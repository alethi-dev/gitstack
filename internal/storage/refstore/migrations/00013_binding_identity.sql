-- Which database a binding belongs to (docs/design/2026-10-17-cloud-
-- storage.md, "Deletion safety", rule 6). A copy of a database carries
-- its storage_binding row, so the id alone cannot tell the real database
-- from a copy pointed at the same bucket. The row, and the bucket's
-- marker, now also hold the Postgres cluster's system identifier
-- (pg_control_system()) and the database's name, and VerifyBinding
-- compares both with the database it is connected to. Rows from before
-- this are NULL: gsadmin storage bind --adopt records them once.

-- +goose Up
ALTER TABLE storage_binding ADD COLUMN system_identifier text;
ALTER TABLE storage_binding ADD COLUMN database_name text;

-- +goose Down
ALTER TABLE storage_binding DROP COLUMN database_name;
ALTER TABLE storage_binding DROP COLUMN system_identifier;

-- repo_shadow's columns about the shadow's own copies (00008): nothing in
-- this build reads or writes name, copied_at, copy_error, copy_failed_at
-- or copy_diff. The table keeps the last failed integrity check
-- (check_kind, check_error, check_failed_at) and copied_version, which a
-- copy of a folder into the truth still records and reads. A build from
-- before batch C of docs/design/2026-11-15-no-volume.md (f05da52 and
-- older) selects the copy columns in its storage status, check, explain,
-- doctor and history views (gsadmin storage, /admin/storage), which then
-- fail; one from before batch B (934f7ff and older) also reads copy_diff
-- in its storage health reading, which then fails and raises the down
-- alarm. The down adds the columns back, empty.

-- +goose Up
ALTER TABLE repo_shadow
    DROP COLUMN name,
    DROP COLUMN copied_at,
    DROP COLUMN copy_error,
    DROP COLUMN copy_failed_at,
    DROP COLUMN copy_diff;

-- +goose Down
ALTER TABLE repo_shadow
    ADD COLUMN name text,
    ADD COLUMN copied_at timestamptz,
    ADD COLUMN copy_error text,
    ADD COLUMN copy_failed_at timestamptz,
    ADD COLUMN copy_diff text;

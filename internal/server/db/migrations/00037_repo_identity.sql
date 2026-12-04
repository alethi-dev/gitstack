-- A repo's identity as its owners set it on the settings page: a tagline
-- (one line, the repo pages' description and link previews) and an icon
-- (the top bar, repo lists and the share card).
--
-- repos.icon_version is '' for no icon, else a short hash of the stored
-- PNG: the icon's URL carries it, so a new icon is a new URL. The bytes
-- are in repo_icons, apart from the row every repo read loads: always a
-- PNG the server encoded itself (repoicon), at most 256x256.
--
-- It adds two columns with defaults and a table. A build from before it
-- never reads them, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE repos ADD COLUMN tagline text COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN icon_version text COLLATE "C" NOT NULL DEFAULT '';

CREATE TABLE repo_icons (
    namespace text COLLATE "C" NOT NULL,
    name      text COLLATE "C" NOT NULL,
    body      bytea NOT NULL,
    PRIMARY KEY (namespace, name),
    FOREIGN KEY (namespace, name) REFERENCES repos (namespace, name) ON UPDATE CASCADE ON DELETE CASCADE
);

-- +goose Down
DROP TABLE repo_icons;
ALTER TABLE repos DROP COLUMN icon_version;
ALTER TABLE repos DROP COLUMN tagline;

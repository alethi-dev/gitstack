-- Drops app_import and entity_cache_versions, left from the app tables'
-- move from SQLite. app_import records that one-time import, and only the
-- import and its ready gate read it. entity_cache_versions was kept so the
-- schema matched SQLite's; it is always empty, since the cache trigger
-- notifies and writes no row.
--
-- ONE-WAY: Down recreates both tables empty. A server that imported a
-- SQLite file loses its record of that import (when it ran, the file, each
-- table's row count and hash).
--
-- contract: R2988 removed the import and its gate; R2562 had already
-- removed the query that read entity_cache_versions

-- +goose Up
DROP TABLE app_import;
DROP TABLE entity_cache_versions;

-- +goose Down
CREATE TABLE entity_cache_versions (
    tbl     text COLLATE "C" PRIMARY KEY,
    version bigint NOT NULL
);
CREATE TABLE app_import (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    imported_at   text COLLATE "C" NOT NULL,
    source        text COLLATE "C" NOT NULL DEFAULT '',
    source_bytes  bigint NOT NULL DEFAULT 0,
    source_mtime  text COLLATE "C" NOT NULL DEFAULT '',
    goose_version bigint NOT NULL DEFAULT 0,
    tables        text COLLATE "C" NOT NULL DEFAULT '{}',
    method        text COLLATE "C" NOT NULL DEFAULT ''
);

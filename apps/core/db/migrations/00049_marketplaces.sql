-- +goose Up
-- Stack marketplaces: git repos whose homelab-marketplace.json index the host
-- fetches and caches for local search. Each row keeps the last good validated
-- index JSON even when a later refresh fails. The default marketplace is
-- seeded unfetched as an ordinary row the operator may remove.
CREATE TABLE marketplaces (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    source     TEXT NOT NULL UNIQUE,
    added_at   INTEGER NOT NULL,
    fetched_at INTEGER NOT NULL DEFAULT 0,
    index_json TEXT NOT NULL DEFAULT '',
    skipped    INTEGER NOT NULL DEFAULT 0 CHECK (skipped >= 0),
    error      TEXT NOT NULL DEFAULT '',
    error_at   INTEGER NOT NULL DEFAULT 0,
    next_try   INTEGER NOT NULL DEFAULT 0
);

INSERT INTO marketplaces (source, added_at)
VALUES ('github:homelab-ngx/marketplace', CAST(strftime('%s', 'now') AS INTEGER) * 1000);

-- +goose Down
DROP TABLE marketplaces;

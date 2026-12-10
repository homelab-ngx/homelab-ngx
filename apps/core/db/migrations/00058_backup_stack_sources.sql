-- +goose Up
-- Backups move to stack-unit sources and a server source; rclone destinations
-- are dropped (s3 stays as a legacy mirror kind). Existing backups, their
-- sources, previews, run history and rclone destinations are removed with no
-- conversion; s3 and restic destinations stay.

DELETE FROM backup_previews;
DELETE FROM backup_run_items;
DELETE FROM backup_runs;
DELETE FROM backup_sources;
DELETE FROM backup_targets;
DELETE FROM backups;

-- Drop backup_targets before rebuilding backup_destinations so foreign keys
-- cleanly bind to the rebuilt table.
DROP TABLE backup_targets;

CREATE TABLE backup_destinations_new (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    name                  TEXT NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 64),
    kind                  TEXT NOT NULL CHECK (kind IN ('s3', 'restic')),
    config                TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(config)),
    delete_removed        BOOLEAN NOT NULL DEFAULT FALSE,
    keep_daily            INTEGER NOT NULL DEFAULT 0 CHECK (keep_daily >= 0),
    keep_weekly           INTEGER NOT NULL DEFAULT 0 CHECK (keep_weekly >= 0),
    keep_monthly          INTEGER NOT NULL DEFAULT 0 CHECK (keep_monthly >= 0),
    keep_yearly           INTEGER NOT NULL DEFAULT 0 CHECK (keep_yearly >= 0),
    secret                BLOB NOT NULL,
    password_confirmed_at INTEGER,
    created_at            INTEGER NOT NULL,
    updated_at            INTEGER NOT NULL
);
INSERT INTO backup_destinations_new (id, name, kind, config, delete_removed, keep_daily, keep_weekly, keep_monthly,
    keep_yearly, secret, password_confirmed_at, created_at, updated_at)
SELECT id, name, kind, config, delete_removed, keep_daily, keep_weekly, keep_monthly,
    keep_yearly, secret, password_confirmed_at, created_at, updated_at
FROM backup_destinations
WHERE kind IN ('s3', 'restic');
DROP TABLE backup_destinations;
ALTER TABLE backup_destinations_new RENAME TO backup_destinations;

CREATE TABLE backup_targets (
    backup_id      INTEGER NOT NULL REFERENCES backups (id) ON DELETE CASCADE,
    destination_id INTEGER NOT NULL REFERENCES backup_destinations (id) ON DELETE RESTRICT,
    position       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (backup_id, destination_id)
);
CREATE INDEX backup_targets_destination ON backup_targets (destination_id);

DROP TABLE backup_sources;
CREATE TABLE backup_sources (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    backup_id    INTEGER NOT NULL REFERENCES backups (id) ON DELETE CASCADE,
    kind         TEXT NOT NULL CHECK (kind IN ('stack', 'path', 'server')),
    -- kind stack: the stack name and keys of its recommended folders to skip.
    stack        TEXT NOT NULL DEFAULT '',
    skip_folders TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(skip_folders)),
    -- kind path: an absolute directory on the host.
    path         TEXT NOT NULL DEFAULT '',
    -- kind path: folder at an s3 destination; NULL mirrors the host path.
    remote_path  TEXT,
    -- Extra skip patterns: [{"pattern": ..., "reason": ...}].
    excludes     TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(excludes)),
    -- s3: a file is unchanged when its size is; for copies whose modification
    -- times were not kept (an upload made with another tool).
    size_only    BOOLEAN NOT NULL DEFAULT FALSE,
    position     INTEGER NOT NULL DEFAULT 0,
    UNIQUE (backup_id, kind, stack, path)
);

-- Coverage is now per stack; per-folder ignores are replaced by per-stack ignores.
DROP TABLE backup_ignored_folders;
CREATE TABLE backup_ignored_stacks (
    stack      TEXT PRIMARY KEY,
    ignored_at INTEGER NOT NULL
);

-- +goose Down
-- Removed backups, runs, ignored folders and rclone destinations do not come back.
DROP TABLE backup_ignored_stacks;
CREATE TABLE backup_ignored_folders (
    stack      TEXT NOT NULL,
    folder_key TEXT NOT NULL,
    ignored_at INTEGER NOT NULL,
    PRIMARY KEY (stack, folder_key)
);

DELETE FROM backup_previews;
DELETE FROM backup_run_items;
DELETE FROM backup_runs;
DELETE FROM backup_sources;
DELETE FROM backup_targets;
DELETE FROM backups;

DROP TABLE backup_targets;

CREATE TABLE backup_destinations_old (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    name                  TEXT NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 64),
    kind                  TEXT NOT NULL CHECK (kind IN ('s3', 'rclone', 'restic')),
    config                TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(config)),
    delete_removed        BOOLEAN NOT NULL DEFAULT FALSE,
    keep_daily            INTEGER NOT NULL DEFAULT 0 CHECK (keep_daily >= 0),
    keep_weekly           INTEGER NOT NULL DEFAULT 0 CHECK (keep_weekly >= 0),
    keep_monthly          INTEGER NOT NULL DEFAULT 0 CHECK (keep_monthly >= 0),
    keep_yearly           INTEGER NOT NULL DEFAULT 0 CHECK (keep_yearly >= 0),
    secret                BLOB NOT NULL,
    password_confirmed_at INTEGER,
    created_at            INTEGER NOT NULL,
    updated_at            INTEGER NOT NULL
);
INSERT INTO backup_destinations_old (id, name, kind, config, delete_removed, keep_daily, keep_weekly, keep_monthly,
    keep_yearly, secret, password_confirmed_at, created_at, updated_at)
SELECT id, name, kind, config, delete_removed, keep_daily, keep_weekly, keep_monthly,
    keep_yearly, secret, password_confirmed_at, created_at, updated_at
FROM backup_destinations;
DROP TABLE backup_destinations;
ALTER TABLE backup_destinations_old RENAME TO backup_destinations;

CREATE TABLE backup_targets (
    backup_id      INTEGER NOT NULL REFERENCES backups (id) ON DELETE CASCADE,
    destination_id INTEGER NOT NULL REFERENCES backup_destinations (id) ON DELETE RESTRICT,
    position       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (backup_id, destination_id)
);
CREATE INDEX backup_targets_destination ON backup_targets (destination_id);

DROP TABLE backup_sources;
CREATE TABLE backup_sources (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    backup_id   INTEGER NOT NULL REFERENCES backups (id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('stack', 'path', 'core')),
    stack       TEXT NOT NULL DEFAULT '',
    folder      TEXT NOT NULL DEFAULT '',
    path        TEXT NOT NULL DEFAULT '',
    remote_path TEXT,
    excludes    TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(excludes)),
    size_only   BOOLEAN NOT NULL DEFAULT FALSE,
    position    INTEGER NOT NULL DEFAULT 0,
    UNIQUE (backup_id, kind, stack, folder, path)
);

-- +goose Up
-- Each restic destination's cached per-server snapshot summary, read from
-- `restic snapshots --json --tag homelab-ngx` on add, after runs, and on demand.
CREATE TABLE backup_destination_summaries (
    destination_id INTEGER PRIMARY KEY REFERENCES backup_destinations (id) ON DELETE CASCADE,
    updated_at     INTEGER NOT NULL,
    servers        TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(servers))
);

-- +goose Down
DROP TABLE backup_destination_summaries;

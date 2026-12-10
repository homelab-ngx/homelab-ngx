-- +goose Up
-- Each restic destination's latest repository check (restic check --read-data-subset=5%).
-- Only the newest check per destination is kept.
CREATE TABLE backup_destination_checks (
    destination_id INTEGER PRIMARY KEY REFERENCES backup_destinations (id) ON DELETE CASCADE,
    started_at     INTEGER NOT NULL,
    finished_at    INTEGER,
    result         TEXT NOT NULL CHECK (result IN ('running', 'success', 'failure', 'cancelled', 'unknown')),
    error          TEXT NOT NULL DEFAULT ''
);

-- +goose Down
DROP TABLE backup_destination_checks;

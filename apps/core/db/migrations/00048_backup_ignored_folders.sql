-- +goose Up
-- Recommended stack folders the operator permanently ignores for "Not backed up"
-- warnings and notifications. Ignored folders stay selectable in the backup picker.
CREATE TABLE backup_ignored_folders (
    stack      TEXT NOT NULL,
    folder_key TEXT NOT NULL,
    ignored_at INTEGER NOT NULL,
    PRIMARY KEY (stack, folder_key)
);

-- +goose Down
DROP TABLE backup_ignored_folders;

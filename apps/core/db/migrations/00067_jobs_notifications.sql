-- +goose Up
-- Share failure links, 4-level severity, and read status between Jobs and Notifications.
ALTER TABLE notifications ADD COLUMN job_id INTEGER;
ALTER TABLE notifications ADD COLUMN level TEXT NOT NULL DEFAULT '';
ALTER TABLE notifications ADD COLUMN read_at INTEGER;

ALTER TABLE notification_problems ADD COLUMN job_id INTEGER;
ALTER TABLE notification_problems ADD COLUMN level TEXT NOT NULL DEFAULT '';
ALTER TABLE notification_problems ADD COLUMN read_at INTEGER;

CREATE INDEX notifications_job_id ON notifications (job_id) WHERE job_id IS NOT NULL;

ALTER TABLE jobs ADD COLUMN severity TEXT NOT NULL DEFAULT '';
ALTER TABLE job_items ADD COLUMN severity TEXT NOT NULL DEFAULT '';

-- +goose Down
DROP INDEX IF EXISTS notifications_job_id;
ALTER TABLE job_items DROP COLUMN severity;
ALTER TABLE jobs DROP COLUMN severity;
ALTER TABLE notification_problems DROP COLUMN read_at;
ALTER TABLE notification_problems DROP COLUMN level;
ALTER TABLE notification_problems DROP COLUMN job_id;
ALTER TABLE notifications DROP COLUMN read_at;
ALTER TABLE notifications DROP COLUMN level;
ALTER TABLE notifications DROP COLUMN job_id;

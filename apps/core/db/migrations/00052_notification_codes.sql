-- +goose Up
-- A notification and an open problem carry a code and its fields, which the
-- dashboard words; title and body stay the text sent to channels. An open
-- problem keeps the dashboard path it links to.
ALTER TABLE notifications ADD COLUMN code TEXT NOT NULL DEFAULT '';
ALTER TABLE notifications ADD COLUMN fields TEXT NOT NULL DEFAULT '';
ALTER TABLE notification_problems ADD COLUMN code TEXT NOT NULL DEFAULT '';
ALTER TABLE notification_problems ADD COLUMN fields TEXT NOT NULL DEFAULT '';
ALTER TABLE notification_problems ADD COLUMN path TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE notification_problems DROP COLUMN path;
ALTER TABLE notification_problems DROP COLUMN fields;
ALTER TABLE notification_problems DROP COLUMN code;
ALTER TABLE notifications DROP COLUMN fields;
ALTER TABLE notifications DROP COLUMN code;

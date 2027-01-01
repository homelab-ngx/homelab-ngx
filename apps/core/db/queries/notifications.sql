-- name: ListNotificationProblems :many
SELECT * FROM notification_problems ORDER BY opened_at, key;

-- name: UpsertNotificationProblem :exec
INSERT INTO notification_problems (key, title, opened_at, last_sent_at, count, code, fields, path, job_id, level, read_at, first_job_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (key) DO UPDATE SET
    title = excluded.title, opened_at = excluded.opened_at,
    last_sent_at = excluded.last_sent_at, count = excluded.count,
    code = excluded.code, fields = excluded.fields, path = excluded.path,
    job_id = excluded.job_id, level = excluded.level, read_at = excluded.read_at,
    first_job_id = excluded.first_job_id;

-- name: DeleteNotificationProblem :exec
DELETE FROM notification_problems WHERE key = ?;

-- name: InsertNotification :one
INSERT INTO notifications (at, key, kind, event, path, severity, title, body, code, fields, job_id, level, read_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING id;

-- name: ListNotifications :many
SELECT * FROM notifications ORDER BY at DESC, id DESC LIMIT ?;

-- name: PruneNotifications :execrows
DELETE FROM notifications WHERE at < ?;

-- name: ClearNotifications :exec
DELETE FROM notifications;

-- name: InsertNotificationDelivery :exec
INSERT INTO notification_deliveries (notification_id, at, channel, ok, filtered, error)
VALUES (?, ?, ?, ?, ?, ?);

-- name: ListNotificationDeliveries :many
SELECT * FROM notification_deliveries WHERE notification_id IN (sqlc.slice(ids))
ORDER BY notification_id, id;

-- name: ListNotificationsBefore :many
SELECT * FROM notifications WHERE id < ? ORDER BY id DESC LIMIT ?;

-- name: CountUnreadNotifications :one
SELECT COUNT(*) FROM notifications n
WHERE n.id > ?
  AND n.read_at IS NULL
  AND NOT (
    n.kind IN ('opened', 'reminded')
    AND n.key IS NOT NULL
    AND EXISTS (SELECT 1 FROM notification_problems p WHERE p.key = n.key)
  );

-- name: MarkNotificationsReadByJobID :execrows
UPDATE notifications SET read_at = ?
WHERE job_id = ? AND read_at IS NULL;

-- name: MarkNotificationsReadByKey :execrows
UPDATE notifications SET read_at = ?
WHERE key = ? AND read_at IS NULL;

-- name: MarkNotificationProblemRead :execrows
UPDATE notification_problems SET read_at = ?
WHERE key = ? AND read_at IS NULL;

-- name: MarkNotificationProblemsReadByJobID :execrows
UPDATE notification_problems SET read_at = ?
WHERE job_id = ? AND read_at IS NULL;

-- name: MarkAllNotificationProblemsRead :execrows
UPDATE notification_problems SET read_at = ?
WHERE read_at IS NULL;

-- name: ListNotificationJobRefsUpTo :many
SELECT DISTINCT job_id, key FROM notifications
WHERE id <= ?
  AND (job_id IS NOT NULL OR key IS NOT NULL);

-- name: ListLatestNotificationIDsByJobIDs :many
SELECT job_id, CAST(MAX(id) AS INTEGER) AS notification_id
FROM notifications
WHERE job_id IN (sqlc.slice(job_ids))
GROUP BY job_id;

-- name: ListOpenNotificationProblemKeys :many
SELECT key, first_job_id, job_id FROM notification_problems
WHERE key IN (sqlc.slice(keys));

-- name: LatestNotificationID :one
SELECT CAST(COALESCE(MAX(id), 0) AS INTEGER) FROM notifications;

-- name: ListNotificationChannels :many
SELECT * FROM notification_channels ORDER BY name;

-- name: GetNotificationChannel :one
SELECT * FROM notification_channels WHERE id = ?;

-- name: InsertNotificationChannel :one
INSERT INTO notification_channels (name, kind, config, secret, enabled, created_at) VALUES (?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateNotificationChannel :one
UPDATE notification_channels SET name = ?, config = ?, secret = ?, enabled = ? WHERE id = ?
RETURNING *;

-- name: DeleteNotificationChannel :execrows
DELETE FROM notification_channels WHERE id = ?;

-- name: GetNotificationProblem :one
SELECT * FROM notification_problems WHERE key = ?;

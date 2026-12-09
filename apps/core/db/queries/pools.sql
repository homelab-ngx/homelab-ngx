-- name: ListPools :many
SELECT uuid, mountpoint, auto_mount, name, options, role, label, legacy_mountpoint, updated_at FROM pools ORDER BY uuid;

-- name: UpsertPool :exec
INSERT INTO pools (uuid, mountpoint, auto_mount, name, options, role, label, legacy_mountpoint, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (uuid) DO UPDATE SET
    mountpoint = excluded.mountpoint, auto_mount = excluded.auto_mount,
    name = excluded.name, options = excluded.options, role = excluded.role,
    label = excluded.label, legacy_mountpoint = excluded.legacy_mountpoint,
    updated_at = excluded.updated_at;

-- name: DeletePool :exec
DELETE FROM pools WHERE uuid = ?;

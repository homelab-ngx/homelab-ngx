-- name: ListRoutes :many
SELECT id, label, domain, stack, port, max_body, grant_key, created_at, updated_at
FROM routes
ORDER BY domain, label, id;

-- name: GetRoute :one
SELECT id, label, domain, stack, port, max_body, grant_key, created_at, updated_at
FROM routes
WHERE id = ?;

-- name: ListRoutesByStack :many
SELECT id, label, domain, stack, port, max_body, grant_key, created_at, updated_at
FROM routes
WHERE stack = ?
ORDER BY domain, label, id;

-- name: InsertRoute :one
INSERT INTO routes (label, domain, stack, port, max_body, grant_key, created_at, updated_at)
VALUES (sqlc.arg(label), sqlc.arg(domain), sqlc.arg(stack), sqlc.arg(port), sqlc.arg(max_body), sqlc.arg(grant_key), sqlc.arg(created_at), sqlc.arg(updated_at))
RETURNING id, label, domain, stack, port, max_body, grant_key, created_at, updated_at;

-- name: UpdateRoute :one
UPDATE routes
SET label = sqlc.arg(label),
    domain = sqlc.arg(domain),
    port = sqlc.arg(port),
    max_body = sqlc.arg(max_body),
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
RETURNING id, label, domain, stack, port, max_body, grant_key, created_at, updated_at;

-- name: UpdateRouteGrantKey :exec
UPDATE routes
SET grant_key = sqlc.arg(grant_key), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id);

-- name: DeleteRoute :execrows
DELETE FROM routes WHERE id = ?;

-- name: DeleteRoutesByStack :exec
DELETE FROM routes WHERE stack = ?;

-- name: DeleteRouteByStackGrantKey :execrows
DELETE FROM routes WHERE stack = sqlc.arg(stack) AND grant_key = sqlc.arg(grant_key);

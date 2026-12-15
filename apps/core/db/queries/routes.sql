-- name: ListRoutes :many
SELECT id, label, domain, stack, port, max_body, grant_key, created_at, updated_at, publish, public, tunnel_path, require_signin, signin_bypass
FROM routes
ORDER BY domain, label, id;

-- name: ListPublishedRoutes :many
SELECT id, label, domain, stack, port, max_body, grant_key, created_at, updated_at, publish, public, tunnel_path, require_signin, signin_bypass
FROM routes
WHERE publish = 1
ORDER BY domain, label, id;

-- name: ListSigninRoutes :many
SELECT id, label, domain, stack, port, max_body, grant_key, created_at, updated_at, publish, public, tunnel_path, require_signin, signin_bypass
FROM routes
WHERE require_signin = 1
ORDER BY domain, label, id;

-- name: GetRoute :one
SELECT id, label, domain, stack, port, max_body, grant_key, created_at, updated_at, publish, public, tunnel_path, require_signin, signin_bypass
FROM routes
WHERE id = ?;

-- name: ListRoutesByStack :many
SELECT id, label, domain, stack, port, max_body, grant_key, created_at, updated_at, publish, public, tunnel_path, require_signin, signin_bypass
FROM routes
WHERE stack = ?
ORDER BY domain, label, id;

-- name: InsertRoute :one
INSERT INTO routes (label, domain, stack, port, max_body, grant_key, publish, public, tunnel_path, require_signin, signin_bypass, created_at, updated_at)
VALUES (sqlc.arg(label), sqlc.arg(domain), sqlc.arg(stack), sqlc.arg(port), sqlc.arg(max_body), sqlc.arg(grant_key), sqlc.arg(publish), sqlc.arg(public), sqlc.arg(tunnel_path), sqlc.arg(require_signin), sqlc.arg(signin_bypass), sqlc.arg(created_at), sqlc.arg(updated_at))
RETURNING id, label, domain, stack, port, max_body, grant_key, created_at, updated_at, publish, public, tunnel_path, require_signin, signin_bypass;

-- name: UpdateRoute :one
UPDATE routes
SET label = sqlc.arg(label),
    domain = sqlc.arg(domain),
    port = sqlc.arg(port),
    max_body = sqlc.arg(max_body),
    publish = sqlc.arg(publish),
    public = sqlc.arg(public),
    tunnel_path = sqlc.arg(tunnel_path),
    require_signin = sqlc.arg(require_signin),
    signin_bypass = sqlc.arg(signin_bypass),
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
RETURNING id, label, domain, stack, port, max_body, grant_key, created_at, updated_at, publish, public, tunnel_path, require_signin, signin_bypass;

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

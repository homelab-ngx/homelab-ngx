-- name: ListMarketplaces :many
SELECT * FROM marketplaces ORDER BY id;

-- name: GetMarketplace :one
SELECT * FROM marketplaces WHERE id = ?;

-- name: GetMarketplaceBySource :one
SELECT * FROM marketplaces WHERE source = ?;

-- name: CountMarketplaces :one
SELECT COUNT(*) FROM marketplaces;

-- name: InsertMarketplace :one
INSERT INTO marketplaces (source, added_at, fetched_at, index_json, skipped, error, error_at, next_try)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateMarketplaceFetched :one
UPDATE marketplaces
SET fetched_at = ?, index_json = ?, skipped = ?, error = '', error_at = 0, next_try = ?
WHERE id = ?
RETURNING *;

-- name: UpdateMarketplaceError :one
UPDATE marketplaces
SET error = ?, error_at = ?, next_try = ?
WHERE id = ?
RETURNING *;

-- name: DeleteMarketplace :execrows
DELETE FROM marketplaces WHERE id = ?;

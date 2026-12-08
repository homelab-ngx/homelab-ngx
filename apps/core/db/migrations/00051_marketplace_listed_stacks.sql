-- +goose Up
-- A marketplace's cache now holds each listed stack as the host read it from
-- the stack's own manifest, not a generated index. Every cache is emptied so
-- that each marketplace is read again soon.
UPDATE marketplaces
SET fetched_at = 0, index_json = '', skipped = 0, error = '', error_at = 0, next_try = 0;

-- +goose Down
-- An older host reads its index again at its next refresh.
UPDATE marketplaces
SET fetched_at = 0, index_json = '', skipped = 0, error = '', error_at = 0, next_try = 0;

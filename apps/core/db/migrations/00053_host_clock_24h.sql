-- +goose Up
-- The clock has no empty (automatic) format any more: a host that never
-- chose is 24-hour.
UPDATE host_settings SET value = json_set(value, '$.clock', '24h')
WHERE section = 'time' AND coalesce(json_extract(value, '$.clock'), '') = '';

-- +goose Down
SELECT 1;

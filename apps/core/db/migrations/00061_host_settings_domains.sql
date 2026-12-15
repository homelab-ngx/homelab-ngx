-- +goose Up
-- The domain section becomes a list of domains; the first is the primary and
-- keeps the existing single domain and its dashboard label.
UPDATE host_settings
SET value = CASE
    WHEN coalesce(json_extract(value, '$.domain'), '') != '' THEN
        json_object(
            'dashboard_label', coalesce(json_extract(value, '$.dashboard_label'), ''),
            'domains', json_array(json_object(
                'name', json_extract(value, '$.domain'),
                'acme_email', coalesce(json_extract(value, '$.acme_email'), ''),
                'dns_provider', coalesce(json_extract(value, '$.dns_provider'), ''),
                'region', coalesce(json_extract(value, '$.region'), '')
            ))
        )
    ELSE
        json_object(
            'dashboard_label', coalesce(json_extract(value, '$.dashboard_label'), ''),
            'domains', json_array()
        )
    END
WHERE section = 'domain' AND json_type(value, '$.domains') IS NULL;

-- +goose Down
UPDATE host_settings
SET value = json_object(
    'domain', coalesce(json_extract(value, '$.domains[0].name'), ''),
    'dashboard_label', coalesce(json_extract(value, '$.dashboard_label'), ''),
    'acme_email', coalesce(json_extract(value, '$.domains[0].acme_email'), ''),
    'dns_provider', coalesce(json_extract(value, '$.domains[0].dns_provider'), ''),
    'region', coalesce(json_extract(value, '$.domains[0].region'), '')
)
WHERE section = 'domain' AND json_type(value, '$.domains') = 'array';

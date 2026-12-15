-- +goose Up
-- Sign-in gate settings live in host_settings (section 'signin'), and
-- individual host routes can require sign-in with an optional bypass regex.
ALTER TABLE routes ADD COLUMN require_signin INTEGER NOT NULL DEFAULT 0;
ALTER TABLE routes ADD COLUMN signin_bypass TEXT NOT NULL DEFAULT '';

CREATE TABLE host_settings_new (
    section    TEXT PRIMARY KEY CHECK (section IN ('host', 'domain', 'network', 'firewall', 'wireguard', 'tunnel', 'tailscale', 'ddns', 'time', 'console', 'power', 'power_meter', 'smtp', 'backups', 'memory', 'signin')),
    value      TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(value)),
    secret     BLOB,
    updated_at INTEGER NOT NULL
);
INSERT INTO host_settings_new SELECT section, value, secret, updated_at FROM host_settings;
DROP TABLE host_settings;
ALTER TABLE host_settings_new RENAME TO host_settings;

-- +goose Down
DELETE FROM host_settings WHERE section = 'signin';
CREATE TABLE host_settings_old (
    section    TEXT PRIMARY KEY CHECK (section IN ('host', 'domain', 'network', 'firewall', 'wireguard', 'tunnel', 'tailscale', 'ddns', 'time', 'console', 'power', 'power_meter', 'smtp', 'backups', 'memory')),
    value      TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(value)),
    secret     BLOB,
    updated_at INTEGER NOT NULL
);
INSERT INTO host_settings_old SELECT section, value, secret, updated_at FROM host_settings;
DROP TABLE host_settings;
ALTER TABLE host_settings_old RENAME TO host_settings;

ALTER TABLE routes DROP COLUMN signin_bypass;
ALTER TABLE routes DROP COLUMN require_signin;

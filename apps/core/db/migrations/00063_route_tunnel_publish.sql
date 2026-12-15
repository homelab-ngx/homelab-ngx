-- +goose Up
-- Tunnel publishing moves from host_settings.tunnel onto individual host routes.
ALTER TABLE routes ADD COLUMN publish INTEGER NOT NULL DEFAULT 0;
ALTER TABLE routes ADD COLUMN public INTEGER NOT NULL DEFAULT 0;
ALTER TABLE routes ADD COLUMN tunnel_path TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE routes DROP COLUMN tunnel_path;
ALTER TABLE routes DROP COLUMN public;
ALTER TABLE routes DROP COLUMN publish;

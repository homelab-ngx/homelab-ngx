-- +goose Up
-- A pool record is now an array: a bcachefs with a role (pool or cache), a
-- free display label and a fixed mount path by role and number (/pool,
-- /pool2 … /cache …) on a folder the image ships. Each existing pool becomes
-- role pool at the next mount path, in the order the pools were made, and
-- keeps its old name as its label. legacy_mountpoint keeps where it mounted
-- until then (/var/mnt/<name>): the daemon goes on mounting it there until
-- the image has the new folders, then rewrites the paths stored under it and
-- clears legacy_mountpoint.
ALTER TABLE pools ADD COLUMN role TEXT NOT NULL DEFAULT 'pool' CHECK (role IN ('pool', 'cache'));
ALTER TABLE pools ADD COLUMN label TEXT NOT NULL DEFAULT '';
ALTER TABLE pools ADD COLUMN legacy_mountpoint TEXT NOT NULL DEFAULT '';
UPDATE pools SET label = CASE WHEN name <> '' THEN name ELSE substr(mountpoint, length('/var/mnt/') + 1) END
WHERE mountpoint LIKE '/var/mnt/%';
UPDATE pools SET label = CASE WHEN name <> '' THEN name ELSE 'Pool' END WHERE label = '';
CREATE TEMP TABLE pool_numbers AS
    SELECT uuid, ROW_NUMBER() OVER (ORDER BY rowid) AS k FROM pools WHERE mountpoint LIKE '/var/mnt/%';
UPDATE pools SET legacy_mountpoint = mountpoint,
    mountpoint = (SELECT CASE WHEN k = 1 THEN '/pool' ELSE '/pool' || k END FROM pool_numbers n WHERE n.uuid = pools.uuid)
WHERE uuid IN (SELECT uuid FROM pool_numbers WHERE k <= 9);
DROP TABLE pool_numbers;

-- +goose Down
UPDATE pools SET mountpoint = legacy_mountpoint WHERE legacy_mountpoint <> '';
ALTER TABLE pools DROP COLUMN legacy_mountpoint;
ALTER TABLE pools DROP COLUMN label;
ALTER TABLE pools DROP COLUMN role;

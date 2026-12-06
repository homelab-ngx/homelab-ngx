-- +goose Up
-- app_versions: the versions of the apps a stack's manifest names
-- (services[].package), as JSON {"nixpkgs_rev": ..., "versions": {...}}: on
-- the stack at the nixpkgs commit it would build with now, on a generation
-- at the commit it was built with. Comparing the two tells an app update
-- from a dependency-only one.
ALTER TABLE stacks ADD COLUMN app_versions TEXT NOT NULL DEFAULT '';
ALTER TABLE stack_generations ADD COLUMN app_versions TEXT NOT NULL DEFAULT '';
-- quiet_updates: the stack's choice for applying dependency-only updates
-- without asking; '' follows the host's setting.
ALTER TABLE stacks ADD COLUMN quiet_updates TEXT NOT NULL DEFAULT '' CHECK (quiet_updates IN ('', 'on', 'off'));
-- quiet_applied_at: when a dependency-only update was last started without
-- asking (ms), so it runs at most once a week.
ALTER TABLE stacks ADD COLUMN quiet_applied_at INTEGER NOT NULL DEFAULT 0;
-- dependencies_since: when the update check first saw a dependency-only
-- update waiting (ms); 0 when none waits.
ALTER TABLE stacks ADD COLUMN dependencies_since INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE stacks DROP COLUMN dependencies_since;
ALTER TABLE stacks DROP COLUMN quiet_applied_at;
ALTER TABLE stacks DROP COLUMN quiet_updates;
ALTER TABLE stack_generations DROP COLUMN app_versions;
ALTER TABLE stacks DROP COLUMN app_versions;

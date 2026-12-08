-- +goose Up
-- The minimum version manifest validation computed for each stored manifest:
-- the fetched and the approved one, and each generation's. A stored
-- manifest is read as accepted while its minimum version is at most the
-- host's; one stored before this counts as 1.0.
ALTER TABLE stacks ADD COLUMN fetched_min_version TEXT NOT NULL DEFAULT '1.0';
ALTER TABLE stacks ADD COLUMN approved_min_version TEXT NOT NULL DEFAULT '1.0';
ALTER TABLE stack_generations ADD COLUMN min_version TEXT NOT NULL DEFAULT '1.0';

-- +goose Down
ALTER TABLE stack_generations DROP COLUMN min_version;
ALTER TABLE stacks DROP COLUMN approved_min_version;
ALTER TABLE stacks DROP COLUMN fetched_min_version;

-- +goose Up
-- Track the last pending update signature notified per stack so stack updates
-- send deduplicated info notifications rather than open problems, and remove
-- legacy update-available rows from notification_problems without emitting
-- false resolved alerts.
ALTER TABLE stacks ADD COLUMN notified_update TEXT NOT NULL DEFAULT '';

UPDATE stacks
SET notified_update = (
    SELECT 'gen=' || g.id
        || '|def=' || CASE
            WHEN stacks.fetched_rev != stacks.approved_rev THEN stacks.fetched_rev
            WHEN stacks.approved_rev != '' AND g.rev != stacks.approved_rev THEN stacks.approved_rev
            ELSE ''
        END
        || '|pkg=' || CASE
            WHEN stacks.nixpkgs_rev != '' AND g.nixpkgs_rev != stacks.nixpkgs_rev THEN 'true'
            ELSE 'false'
        END
        || '|own=' || CASE
            WHEN g.host_ids != stacks.host_ids THEN 'true'
            ELSE 'false'
        END
    FROM stack_generations g
    WHERE g.stack = stacks.name AND g.id = stacks.generation
)
WHERE EXISTS (
    SELECT 1 FROM notification_problems p
    WHERE p.key = 'stack-update:' || stacks.name
)
AND EXISTS (
    SELECT 1 FROM stack_generations g
    WHERE g.stack = stacks.name AND g.id = stacks.generation
      AND (
          stacks.fetched_rev != stacks.approved_rev
          OR (stacks.approved_rev != '' AND g.rev != stacks.approved_rev)
          OR (stacks.nixpkgs_rev != '' AND g.nixpkgs_rev != stacks.nixpkgs_rev)
          OR g.host_ids != stacks.host_ids
      )
);

DELETE FROM notification_problems
WHERE key LIKE 'stack-update:%' OR key LIKE 'image-release:%';

-- +goose Down
ALTER TABLE stacks DROP COLUMN notified_update;

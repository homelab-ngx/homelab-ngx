-- +goose Up
-- `declined_grants`: the stack's declined grants, a JSON array of stable
-- grant keys the operator declined. A declined grant is not applied by the
-- daemon and carries over across updates.
ALTER TABLE stacks ADD COLUMN declined_grants TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE stacks DROP COLUMN declined_grants;

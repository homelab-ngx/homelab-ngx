-- +goose Up
-- The inputs of a stack's flake that bring a nixpkgs of their own instead of
-- the one chosen for the stack, as a JSON list. Empty: not looked up yet.
ALTER TABLE stack_generations ADD COLUMN own_nixpkgs TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE stack_generations DROP COLUMN own_nixpkgs;

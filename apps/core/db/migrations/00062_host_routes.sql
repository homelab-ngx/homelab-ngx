-- +goose Up
-- Host-owned reverse proxy routes. Each route maps one name (label + domain)
-- to a target (a stack and port today; later an address target). Routes seeded
-- from a stack's route grant record its grant_key so updates and removals stay
-- in step with the stack's manifest and declined_grants.
CREATE TABLE routes (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    label      TEXT    NOT NULL,
    domain     TEXT    NOT NULL,
    stack      TEXT    NOT NULL DEFAULT '',
    port       INTEGER NOT NULL,
    max_body   TEXT    NOT NULL DEFAULT '',
    grant_key  TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE(label, domain)
);
CREATE INDEX idx_routes_stack ON routes(stack);
CREATE INDEX idx_routes_domain ON routes(domain);

-- +goose Down
DROP TABLE routes;

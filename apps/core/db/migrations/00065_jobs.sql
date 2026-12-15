-- +goose Up
-- Durable job history, grouped job items, and queue/reconciliation metadata.
-- All timestamps are INTEGER unix milliseconds.
-- Credentials and raw request bodies must never be stored in jobs or job_items.
CREATE TABLE jobs (
    id                        INTEGER PRIMARY KEY AUTOINCREMENT,
    retry_of                  INTEGER REFERENCES jobs (id) ON DELETE SET NULL,
    attempt                   INTEGER NOT NULL DEFAULT 1 CHECK (attempt >= 1),
    dedupe_key                TEXT    NOT NULL DEFAULT '',
    feature                   TEXT    NOT NULL CHECK (length(feature) > 0),
    action                    TEXT    NOT NULL CHECK (length(action) > 0),
    target_kind               TEXT    NOT NULL DEFAULT '',
    target_id                 TEXT    NOT NULL DEFAULT '',
    target_label              TEXT    NOT NULL DEFAULT '',
    initiator_kind            TEXT    NOT NULL CHECK (initiator_kind IN ('operator', 'stack', 'schedule', 'system')),
    initiator_name            TEXT    NOT NULL DEFAULT '',
    required_scope            TEXT    NOT NULL DEFAULT 'operator' CHECK (required_scope IN ('operator', 'read', 'control')),
    state                     TEXT    NOT NULL CHECK (state IN ('queued', 'running', 'completed', 'partially_completed', 'rolled_back', 'failed', 'canceled', 'interrupted', 'unknown')),
    outcome_code              TEXT    NOT NULL DEFAULT '',
    wait_code                 TEXT    NOT NULL DEFAULT '',
    wait_detail               TEXT    NOT NULL DEFAULT '',
    wait_job_id               INTEGER REFERENCES jobs (id) ON DELETE SET NULL,
    steps_json                TEXT    NOT NULL DEFAULT '[]',
    step                      TEXT    NOT NULL DEFAULT '',
    progress_kind             TEXT    NOT NULL DEFAULT '' CHECK (progress_kind IN ('', 'items', 'bytes', 'files', 'steps')),
    progress_current          INTEGER NOT NULL DEFAULT 0 CHECK (progress_current >= 0),
    progress_total            INTEGER CHECK (progress_total IS NULL OR progress_total >= 0),
    error_code                TEXT    NOT NULL DEFAULT '',
    error_message             TEXT    NOT NULL DEFAULT '',
    feature_record_kind       TEXT    NOT NULL DEFAULT '',
    feature_record_id         TEXT    NOT NULL DEFAULT '',
    feature_path              TEXT    NOT NULL DEFAULT '',
    log_unit                  TEXT    NOT NULL DEFAULT '',
    log_path                  TEXT    NOT NULL DEFAULT '',
    problem_key               TEXT    NOT NULL DEFAULT '',
    read_at                   INTEGER,
    cancellable_while_running BOOLEAN NOT NULL DEFAULT FALSE,
    retryable                 BOOLEAN NOT NULL DEFAULT FALSE,
    reconcile_policy          TEXT    NOT NULL DEFAULT 'interrupt' CHECK (reconcile_policy IN ('interrupt', 'reconnect', 'requeue_safe')),
    locks_json                TEXT    NOT NULL DEFAULT '[]',
    payload_json              TEXT    NOT NULL DEFAULT '{}',
    boot_id                   TEXT    NOT NULL DEFAULT '',
    created_at                INTEGER NOT NULL,
    started_at                INTEGER,
    updated_at                INTEGER NOT NULL,
    finished_at               INTEGER
);

CREATE INDEX jobs_state_id ON jobs (state, id);
CREATE INDEX jobs_created_id ON jobs (created_at DESC, id DESC);
CREATE INDEX jobs_finished_state ON jobs (finished_at, state) WHERE finished_at IS NOT NULL;
CREATE INDEX jobs_problem_key ON jobs (problem_key) WHERE problem_key != '';
CREATE INDEX jobs_retry_of ON jobs (retry_of) WHERE retry_of IS NOT NULL;
CREATE INDEX jobs_feature_record ON jobs (feature_record_kind, feature_record_id) WHERE feature_record_kind != '' AND feature_record_id != '';
CREATE INDEX jobs_dedupe_key ON jobs (dedupe_key) WHERE dedupe_key != '';
CREATE UNIQUE INDEX jobs_dedupe_active ON jobs (dedupe_key) WHERE dedupe_key != '' AND state IN ('queued', 'running');

CREATE TABLE job_items (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id              INTEGER NOT NULL REFERENCES jobs (id) ON DELETE CASCADE,
    item_key            TEXT    NOT NULL CHECK (length(item_key) > 0),
    item_label          TEXT    NOT NULL DEFAULT '',
    position            INTEGER NOT NULL DEFAULT 0,
    state               TEXT    NOT NULL CHECK (state IN ('queued', 'running', 'completed', 'failed', 'canceled', 'interrupted', 'skipped', 'unknown')),
    step                TEXT    NOT NULL DEFAULT '',
    wait_code           TEXT    NOT NULL DEFAULT '',
    wait_detail         TEXT    NOT NULL DEFAULT '',
    error_code          TEXT    NOT NULL DEFAULT '',
    error_message       TEXT    NOT NULL DEFAULT '',
    feature_record_kind TEXT    NOT NULL DEFAULT '',
    feature_record_id   TEXT    NOT NULL DEFAULT '',
    started_at          INTEGER,
    finished_at         INTEGER,
    UNIQUE (job_id, item_key)
);

CREATE INDEX job_items_job_pos ON job_items (job_id, position, id);

-- +goose Down
DROP TABLE job_items;
DROP TABLE jobs;

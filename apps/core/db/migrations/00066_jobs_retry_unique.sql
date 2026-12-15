-- +goose Up
-- Enforce at most one active (queued or running) retry attempt per parent job.
CREATE UNIQUE INDEX jobs_retry_of_active
    ON jobs (retry_of)
    WHERE retry_of IS NOT NULL AND state IN ('queued', 'running');

-- +goose Down
DROP INDEX jobs_retry_of_active;

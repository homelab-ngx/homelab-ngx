-- +goose Up
-- Index non-null wait_job_id foreign keys so pruning expired jobs does not
-- scan the jobs table for each removed parent.
CREATE INDEX jobs_wait_job_id
    ON jobs (wait_job_id)
    WHERE wait_job_id IS NOT NULL;

-- +goose Down
DROP INDEX jobs_wait_job_id;

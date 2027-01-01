-- +goose Up
-- When the user closed the problem a failed attempt opened; NULL when not closed.
ALTER TABLE jobs ADD COLUMN problem_closed_at INTEGER;
-- The first attempt of an open problem. With job_id, the latest, it bounds the
-- attempts that are part of it: one key serves every occurrence over time.
ALTER TABLE notification_problems ADD COLUMN first_job_id INTEGER;
UPDATE notification_problems SET first_job_id = COALESCE((
    SELECT MIN(j.id) FROM jobs j
    WHERE j.problem_key = notification_problems.key
      AND j.state IN ('failed', 'partially_completed', 'rolled_back', 'interrupted', 'unknown')
      AND j.finished_at >= notification_problems.opened_at - 60000
), job_id) WHERE job_id IS NOT NULL;

-- +goose Down
ALTER TABLE notification_problems DROP COLUMN first_job_id;
ALTER TABLE jobs DROP COLUMN problem_closed_at;

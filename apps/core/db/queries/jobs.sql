-- name: InsertJob :one
INSERT INTO jobs (
    retry_of, attempt, dedupe_key,
    feature, action,
    target_kind, target_id, target_label,
    initiator_kind, initiator_name, required_scope,
    state, severity, outcome_code,
    wait_code, wait_detail, wait_job_id,
    steps_json, step,
    progress_kind, progress_current, progress_total,
    error_code, error_message,
    feature_record_kind, feature_record_id, feature_path,
    log_unit, log_path,
    problem_key, read_at,
    cancellable_while_running, retryable, reconcile_policy,
    locks_json, payload_json, boot_id,
    created_at, started_at, updated_at, finished_at
) VALUES (
    ?, ?, ?,
    ?, ?,
    ?, ?, ?,
    ?, ?, ?,
    ?, ?, ?,
    ?, ?, ?,
    ?, ?,
    ?, ?, ?,
    ?, ?,
    ?, ?, ?,
    ?, ?,
    ?, ?,
    ?, ?, ?,
    ?, ?, ?,
    ?, ?, ?, ?
)
RETURNING *;

-- name: GetJob :one
SELECT * FROM jobs WHERE id = ?;

-- name: GetJobByDedupeKey :one
SELECT * FROM jobs WHERE dedupe_key = ? ORDER BY id DESC LIMIT 1;

-- name: GetActiveJobByDedupeKey :one
SELECT * FROM jobs WHERE dedupe_key = ? AND state IN ('queued', 'running') ORDER BY id DESC LIMIT 1;

-- name: GetActiveRetryOf :one
SELECT * FROM jobs WHERE retry_of = ? AND state IN ('queued', 'running') ORDER BY id DESC LIMIT 1;

-- name: GetJobByFeatureRecord :one
SELECT * FROM jobs
WHERE feature_record_kind = ? AND feature_record_id = ?
ORDER BY id DESC LIMIT 1;

-- name: ListJobs :many
SELECT * FROM jobs
WHERE (CAST(sqlc.arg(before_id) AS INTEGER) <= 0 OR id < CAST(sqlc.arg(before_id) AS INTEGER))
  AND (CAST(sqlc.arg(feature_filter) AS TEXT) = '' OR feature = CAST(sqlc.arg(feature_filter) AS TEXT))
  AND (CAST(sqlc.arg(state_filter) AS TEXT) = '' OR state = CAST(sqlc.arg(state_filter) AS TEXT))
  AND (
    CAST(sqlc.arg(view_filter) AS TEXT) = '' OR CAST(sqlc.arg(view_filter) AS TEXT) = 'all'
    OR (CAST(sqlc.arg(view_filter) AS TEXT) = 'active' AND state IN ('queued', 'running'))
    OR (CAST(sqlc.arg(view_filter) AS TEXT) = 'failed' AND state IN ('failed', 'partially_completed', 'rolled_back', 'interrupted', 'unknown'))
  )
ORDER BY id DESC
LIMIT CAST(sqlc.arg(lim) AS INTEGER);

-- name: ListActiveJobs :many
SELECT * FROM jobs
WHERE state IN ('queued', 'running')
ORDER BY id ASC;

-- name: ListJobRetryChildren :many
SELECT id, retry_of FROM jobs
WHERE retry_of IN (sqlc.slice(ids))
ORDER BY id ASC;

-- name: CountJobsSummary :one
SELECT
    CAST(COALESCE(SUM(CASE WHEN state = 'running' THEN 1 ELSE 0 END), 0) AS INTEGER) AS running_count,
    CAST(COALESCE(SUM(CASE WHEN state = 'queued' THEN 1 ELSE 0 END), 0) AS INTEGER) AS queued_count,
    CAST(COALESCE(SUM(CASE WHEN state IN ('failed', 'partially_completed', 'rolled_back', 'interrupted', 'unknown') AND read_at IS NULL THEN 1 ELSE 0 END), 0) AS INTEGER) AS unread_failed_count
FROM jobs;

-- name: UpdateJobProgress :one
UPDATE jobs SET
    step = ?,
    steps_json = ?,
    progress_kind = ?,
    progress_current = ?,
    progress_total = ?,
    feature_record_kind = ?,
    feature_record_id = ?,
    feature_path = ?,
    log_unit = ?,
    log_path = ?,
    problem_key = ?,
    cancellable_while_running = ?,
    updated_at = ?
WHERE id = ?
RETURNING *;

-- name: UpdateJobWait :one
UPDATE jobs SET
    wait_code = ?,
    wait_detail = ?,
    wait_job_id = ?,
    updated_at = ?
WHERE id = ? AND state = 'queued'
RETURNING *;

-- name: UpdateJobLocksIfQueued :execrows
UPDATE jobs SET
    locks_json = ?,
    wait_code = '',
    wait_detail = '',
    wait_job_id = NULL,
    updated_at = ?
WHERE id = ? AND state = 'queued';

-- name: StartJobIfQueued :execrows
UPDATE jobs SET
    state = 'running',
    wait_code = '',
    wait_detail = '',
    wait_job_id = NULL,
    boot_id = ?,
    started_at = ?,
    updated_at = ?
WHERE id = ? AND state = 'queued';

-- name: RequeueJobIfRunning :execrows
UPDATE jobs SET
    state = 'queued',
    started_at = NULL,
    wait_code = ?,
    wait_detail = ?,
    wait_job_id = NULL,
    updated_at = ?
WHERE id = ? AND state = 'running' AND reconcile_policy = 'requeue_safe';

-- name: CancelJobIfQueued :execrows
UPDATE jobs SET
    state = 'canceled',
    outcome_code = 'canceled',
    error_code = ?,
    error_message = ?,
    wait_code = '',
    wait_detail = '',
    wait_job_id = NULL,
    updated_at = ?,
    finished_at = ?
WHERE id = ? AND state = 'queued';

-- name: FinishJob :one
UPDATE jobs SET
    state = ?,
    severity = ?,
    outcome_code = ?,
    step = ?,
    progress_kind = ?,
    progress_current = ?,
    progress_total = ?,
    error_code = ?,
    error_message = ?,
    feature_record_kind = ?,
    feature_record_id = ?,
    feature_path = ?,
    log_unit = ?,
    log_path = ?,
    problem_key = ?,
    wait_code = '',
    wait_detail = '',
    wait_job_id = NULL,
    updated_at = ?,
    finished_at = ?
WHERE id = ? AND state IN ('queued', 'running')
RETURNING *;

-- name: MarkJobRead :execrows
UPDATE jobs SET read_at = ?, updated_at = ?
WHERE id = ? AND read_at IS NULL;

-- name: MarkJobsReadByProblemKey :execrows
UPDATE jobs SET read_at = ?, updated_at = ?
WHERE problem_key = ? AND read_at IS NULL;

-- name: ListUnreadJobIDsByProblemKey :many
SELECT id FROM jobs
WHERE problem_key = ? AND read_at IS NULL;

-- name: ListJobItems :many
SELECT * FROM job_items
WHERE job_id IN (sqlc.slice(job_ids))
ORDER BY job_id ASC, position ASC, id ASC;

-- name: UpsertJobItem :exec
INSERT INTO job_items (
    job_id, item_key, item_label, position,
    state, severity, step, wait_code, wait_detail,
    error_code, error_message,
    feature_record_kind, feature_record_id,
    started_at, finished_at
) VALUES (
    ?, ?, ?, ?,
    ?, ?, ?, ?, ?,
    ?, ?,
    ?, ?,
    ?, ?
)
ON CONFLICT (job_id, item_key) DO UPDATE SET
    item_label = excluded.item_label,
    position = excluded.position,
    state = excluded.state,
    severity = excluded.severity,
    step = excluded.step,
    wait_code = excluded.wait_code,
    wait_detail = excluded.wait_detail,
    error_code = excluded.error_code,
    error_message = excluded.error_message,
    feature_record_kind = excluded.feature_record_kind,
    feature_record_id = excluded.feature_record_id,
    started_at = excluded.started_at,
    finished_at = excluded.finished_at;

-- name: DeleteJobItems :exec
DELETE FROM job_items WHERE job_id = ?;

-- name: PruneCompletedJobs :execrows
DELETE FROM jobs
WHERE state IN ('completed', 'canceled')
  AND finished_at IS NOT NULL
  AND finished_at < ?
  AND (
    problem_key = ''
    OR NOT EXISTS (SELECT 1 FROM notification_problems p WHERE p.key = jobs.problem_key)
  );

-- name: PruneFailedJobs :execrows
DELETE FROM jobs
WHERE state IN ('failed', 'partially_completed', 'rolled_back', 'interrupted', 'unknown')
  AND finished_at IS NOT NULL
  -- A closed problem's attempts are kept 90 days from the close.
  AND COALESCE(problem_closed_at, finished_at) < ?
  AND (
    problem_key = ''
    OR NOT EXISTS (SELECT 1 FROM notification_problems p WHERE p.key = jobs.problem_key)
  );

-- name: CloseJobProblem :many
-- Stamps the failed attempts of the open problem, first to latest.
UPDATE jobs SET
    problem_closed_at = sqlc.arg(closed_at),
    read_at = COALESCE(read_at, sqlc.arg(closed_at)),
    updated_at = CAST(sqlc.arg(updated_at) AS INTEGER)
WHERE problem_key = sqlc.arg(problem_key)
  AND problem_closed_at IS NULL
  AND state IN ('failed', 'partially_completed', 'rolled_back', 'interrupted', 'unknown')
  AND id BETWEEN CAST(sqlc.arg(first_id) AS INTEGER) AND CAST(sqlc.arg(last_id) AS INTEGER)
RETURNING id;

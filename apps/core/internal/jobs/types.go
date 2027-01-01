package jobs

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// Sentinel errors returned by Service methods.
var (
	ErrNotFound        = errors.New("job not found")
	ErrInvalid         = errors.New("invalid job")
	ErrDuplicateActive = errors.New("an active job with the same dedupe key already exists")
	ErrAlreadyFinished = errors.New("job is already finished")
	ErrJobActive       = errors.New("cannot retry a job while it is still active")
	ErrNotCancellable  = errors.New("this job cannot be safely canceled while running")
	ErrCancelRequested = errors.New("cancellation was already requested")
	ErrNotRetryable    = errors.New("this job cannot be retried")
	ErrForbidden       = errors.New("not authorized for this job")
	ErrProblemNotOpen  = errors.New("this job has no open problem")
	ErrUnknownAction   = errors.New("no handler registered for this job action")
	ErrPayloadUnsafe   = errors.New("job payload contains credentials or raw request data")
)

// ValidationError carries a structured code when prerequisite, target, or
// approval checks fail at enqueue, before start, or on retry.
type ValidationError struct {
	Code    string
	Message string
	Status  int // optional HTTP status (defaults to 422 Unprocessable Entity)
}

func (e *ValidationError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// JobState is the lifecycle state of a job attempt.
type JobState string

const (
	StateQueued             JobState = "queued"
	StateRunning            JobState = "running"
	StateCompleted          JobState = "completed"
	StatePartiallyCompleted JobState = "partially_completed"
	StateRolledBack         JobState = "rolled_back"
	StateFailed             JobState = "failed"
	StateCanceled           JobState = "canceled"
	StateInterrupted        JobState = "interrupted"
	StateUnknown            JobState = "unknown"
)

// Valid reports whether s is a defined JobState.
func (s JobState) Valid() bool {
	switch s {
	case StateQueued, StateRunning, StateCompleted, StatePartiallyCompleted,
		StateRolledBack, StateFailed, StateCanceled, StateInterrupted, StateUnknown:
		return true
	default:
		return false
	}
}

// IsActive reports whether a job is still queued or running.
func (s JobState) IsActive() bool {
	return s == StateQueued || s == StateRunning
}

// IsTerminal reports whether a job has ended.
func (s JobState) IsTerminal() bool {
	return s.Valid() && !s.IsActive()
}

// IsFailure reports whether a terminal job represents a failure or outcome that
// needs operator attention (kept for 90 days and counted in the Failed filter).
func (s JobState) IsFailure() bool {
	switch s {
	case StateFailed, StatePartiallyCompleted, StateRolledBack, StateInterrupted, StateUnknown:
		return true
	default:
		return false
	}
}

// DisplayLabel returns the product-language display label for s.
func (s JobState) DisplayLabel() string {
	switch s {
	case StateQueued:
		return "Queued"
	case StateRunning:
		return "Running"
	case StateCompleted:
		return "Completed"
	case StatePartiallyCompleted:
		return "Partially completed"
	case StateRolledBack:
		return "Rolled back"
	case StateFailed:
		return "Failed"
	case StateCanceled:
		return "Canceled"
	case StateInterrupted:
		return "Interrupted"
	case StateUnknown:
		return "Unknown"
	default:
		return string(s)
	}
}

// Schema documents JobState as its enum.
func (JobState) Schema(huma.Registry) *huma.Schema {
	return enumSchema(
		StateQueued, StateRunning, StateCompleted, StatePartiallyCompleted,
		StateRolledBack, StateFailed, StateCanceled, StateInterrupted, StateUnknown,
	)
}

// JobSeverity is the shared four-level severity scale used across Jobs,
// Notifications, and external messages. It is kept separate from job outcome,
// read status, and problem resolution.
type JobSeverity string

const (
	SeverityInfo     JobSeverity = "info"
	SeverityWarning  JobSeverity = "warning"
	SeverityError    JobSeverity = "error"
	SeverityCritical JobSeverity = "critical"
)

// Valid reports whether s is a defined JobSeverity.
func (s JobSeverity) Valid() bool {
	switch s {
	case SeverityInfo, SeverityWarning, SeverityError, SeverityCritical:
		return true
	default:
		return false
	}
}

func jobSeverityRank(s JobSeverity) int {
	switch s {
	case SeverityInfo:
		return 1
	case SeverityWarning:
		return 2
	case SeverityError:
		return 3
	case SeverityCritical:
		return 4
	default:
		return 0
	}
}

// HighestSeverity returns the more severe of a and b.
func HighestSeverity(a, b JobSeverity) JobSeverity {
	if jobSeverityRank(b) > jobSeverityRank(a) {
		return b
	}
	return a
}

// DefaultSeverityForState returns the baseline severity for a job state.
func DefaultSeverityForState(state JobState) JobSeverity {
	switch state {
	case StateFailed, StateRolledBack:
		return SeverityError
	case StatePartiallyCompleted, StateInterrupted, StateUnknown:
		return SeverityWarning
	default:
		return SeverityInfo
	}
}

// DefaultSeverityForItemState returns the baseline severity for a grouped job item state.
func DefaultSeverityForItemState(state JobItemState) JobSeverity {
	switch state {
	case ItemFailed:
		return SeverityError
	case ItemInterrupted, ItemUnknown:
		return SeverityWarning
	default:
		return SeverityInfo
	}
}

// Schema documents JobSeverity as its enum.
func (JobSeverity) Schema(huma.Registry) *huma.Schema {
	return enumSchema(SeverityInfo, SeverityWarning, SeverityError, SeverityCritical)
}

// JobItemState is the state of one item inside a grouped job.
type JobItemState string

const (
	ItemQueued      JobItemState = "queued"
	ItemRunning     JobItemState = "running"
	ItemCompleted   JobItemState = "completed"
	ItemFailed      JobItemState = "failed"
	ItemCanceled    JobItemState = "canceled"
	ItemInterrupted JobItemState = "interrupted"
	ItemSkipped     JobItemState = "skipped"
	ItemUnknown     JobItemState = "unknown"
)

// Valid reports whether s is a defined JobItemState.
func (s JobItemState) Valid() bool {
	switch s {
	case ItemQueued, ItemRunning, ItemCompleted, ItemFailed,
		ItemCanceled, ItemInterrupted, ItemSkipped, ItemUnknown:
		return true
	default:
		return false
	}
}

// DisplayLabel returns the product-language display label for an item state.
func (s JobItemState) DisplayLabel() string {
	switch s {
	case ItemQueued:
		return "Queued"
	case ItemRunning:
		return "Running"
	case ItemCompleted:
		return "Completed"
	case ItemFailed:
		return "Failed"
	case ItemCanceled:
		return "Canceled"
	case ItemInterrupted:
		return "Interrupted"
	case ItemSkipped:
		return "Skipped"
	case ItemUnknown:
		return "Unknown"
	default:
		return string(s)
	}
}

// Schema documents JobItemState as its enum.
func (JobItemState) Schema(huma.Registry) *huma.Schema {
	return enumSchema(
		ItemQueued, ItemRunning, ItemCompleted, ItemFailed,
		ItemCanceled, ItemInterrupted, ItemSkipped, ItemUnknown,
	)
}

// JobInitiatorKind identifies who requested a job using only identities the host knows.
type JobInitiatorKind string

const (
	InitiatorOperator JobInitiatorKind = "operator"
	InitiatorStack    JobInitiatorKind = "stack"
	InitiatorSchedule JobInitiatorKind = "schedule"
	InitiatorSystem   JobInitiatorKind = "system"
)

// Valid reports whether k is a known initiator kind.
func (k JobInitiatorKind) Valid() bool {
	switch k {
	case InitiatorOperator, InitiatorStack, InitiatorSchedule, InitiatorSystem:
		return true
	default:
		return false
	}
}

// Schema documents JobInitiatorKind as its enum.
func (JobInitiatorKind) Schema(huma.Registry) *huma.Schema {
	return enumSchema(InitiatorOperator, InitiatorStack, InitiatorSchedule, InitiatorSystem)
}

// JobInitiator records who requested the job.
type JobInitiator struct {
	Kind JobInitiatorKind `json:"kind" doc:"Who requested the job: the user, a named stack, a schedule, or the system."`
	Name string           `json:"name,omitempty" doc:"The calling stack, schedule, or subsystem name when applicable."`
}

// JobTarget identifies what resource a job acts on.
type JobTarget struct {
	Kind  string `json:"kind" doc:"Target resource kind, such as stack, stacks, backup, destination, host, pool, disk, draft, or audit."`
	ID    string `json:"id,omitempty" doc:"Stable target identifier."`
	Label string `json:"label,omitempty" doc:"Human-readable target name captured when the job was accepted."`
}

// JobProgressKind is the unit of measured progress on a job.
type JobProgressKind string

const (
	ProgressItems JobProgressKind = "items"
	ProgressBytes JobProgressKind = "bytes"
	ProgressFiles JobProgressKind = "files"
	ProgressSteps JobProgressKind = "steps"
)

// Valid reports whether k is a known progress unit kind.
func (k JobProgressKind) Valid() bool {
	switch k {
	case ProgressItems, ProgressBytes, ProgressFiles, ProgressSteps:
		return true
	default:
		return false
	}
}

// Schema documents JobProgressKind as its enum.
func (JobProgressKind) Schema(huma.Registry) *huma.Schema {
	return enumSchema(ProgressItems, ProgressBytes, ProgressFiles, ProgressSteps)
}

// JobProgress holds measured progress. Only render a percentage when Total is present and > 0.
type JobProgress struct {
	Kind    JobProgressKind `json:"kind" doc:"Measured unit: items, bytes, files, or steps."`
	Current int64           `json:"current" doc:"Measured units completed so far."`
	Total   *int64          `json:"total,omitempty" doc:"Known total units; omitted or null when the total is unknown."`
}

// JobWait explains why a queued job or item is waiting.
type JobWait struct {
	Code          string `json:"code" doc:"Structured wait reason code, such as resource_busy, backup_destination_busy, stack_busy, or power_hold."`
	Detail        string `json:"detail,omitempty" doc:"Short explanation of what is blocking the job."`
	BlockingJobID *int64 `json:"blocking_job_id,omitempty" doc:"Active job ID blocking this job, when known."`
}

// JobError carries a structured error code and redacted summary.
type JobError struct {
	Code    string `json:"code,omitempty" doc:"Structured error code."`
	Message string `json:"message" doc:"Redacted error summary."`
}

// JobLinks connect a job to its owning feature record and safe logs.
type JobLinks struct {
	FeatureRecordKind string `json:"feature_record_kind,omitempty" doc:"Owning feature record type, such as backup_run, stack_update, core_deploy, or security_audit."`
	FeatureRecordID   string `json:"feature_record_id,omitempty" doc:"Identifier of the owning feature record."`
	FeaturePath       string `json:"feature_path,omitempty" doc:"Dashboard path to the owning feature."`
	LogUnit           string `json:"log_unit,omitempty" doc:"Systemd unit or log source identifier for safe logs."`
	LogPath           string `json:"log_path,omitempty" doc:"Relative path to the job's safe logs."`
}

// JobItem is one item's status inside a grouped job (for example one stack in a
// boot startup, bulk action, or multi-stack restore).
type JobItem struct {
	Key               string       `json:"key" doc:"Stable item key within the job, such as a stack name."`
	Label             string       `json:"label,omitempty" doc:"Display label for the item."`
	State             JobItemState `json:"state"`
	Severity          JobSeverity  `json:"severity,omitempty" doc:"Shared severity level for this item: info, warning, error, or critical."`
	Step              string       `json:"step,omitempty" doc:"Current or last step code for this item."`
	Wait              *JobWait     `json:"wait"`
	Error             *JobError    `json:"error"`
	FeatureRecordKind string       `json:"feature_record_kind,omitempty"`
	FeatureRecordID   string       `json:"feature_record_id,omitempty"`
	StartedAt         *time.Time   `json:"started_at"`
	FinishedAt        *time.Time   `json:"finished_at"`
}

// TransformSchema makes wait and error nullable.
func (JobItem) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	nullable(s, "wait", "Why this item is waiting; null when not waiting.")
	nullable(s, "error", "Redacted error for this item; null when none.")
	return s
}

// Job is one durable attempt at a long-running operation or grouped action.
type Job struct {
	ID          int64        `json:"id" doc:"Stable monotonic job identifier."`
	Feature     string       `json:"feature" doc:"Owning feature domain, such as stacks, drafts, backups, restore, updates, storage, audit, or system."`
	Action      string       `json:"action" doc:"Structured action code, such as stack.update, backup.run, or update.extension."`
	Target      JobTarget    `json:"target"`
	Initiator   JobInitiator `json:"initiator"`
	State       JobState     `json:"state"`
	Severity    JobSeverity  `json:"severity,omitempty" doc:"Shared severity level (info, warning, error, or critical), separate from outcome and read status. For grouped jobs, this is the highest severity among affected items."`
	OutcomeCode string       `json:"outcome_code,omitempty" doc:"Structured feature outcome code when finished, such as healthy, unchanged, build_failed, or unknown."`
	Step        string       `json:"step,omitempty" doc:"Current or last step code."`
	Steps       []string     `json:"steps" doc:"Ordered step codes for this job when known."`
	Progress    *JobProgress `json:"progress"`
	Wait        *JobWait     `json:"wait"`
	Error       *JobError    `json:"error"`
	Links       JobLinks     `json:"links"`
	Attempt     int          `json:"attempt" doc:"Attempt number starting at 1."`
	RetryOf     *int64       `json:"retry_of,omitempty" doc:"Previous job ID when this attempt is a retry."`
	RetriedBy   []int64      `json:"retried_by" doc:"Job IDs of retries linked to this attempt."`
	ProblemKey  string       `json:"problem_key,omitempty" doc:"Notification problem key linked to this job when applicable."`
	ProblemOpen bool         `json:"problem_open,omitempty" doc:"True while the linked notification problem remains open."`
	// ProblemClosedAt is set when the user closed the problem.
	ProblemClosedAt *time.Time `json:"problem_closed_at,omitempty" doc:"When the user closed the problem this failed attempt opened; absent when not closed."`
	NotificationID  *int64     `json:"notification_id,omitempty" doc:"Latest notification log entry ID linked to this exact attempt."`
	ReadAt          *time.Time `json:"read_at" doc:"When the user read this failure; null when unread."`
	CanCancel       bool       `json:"can_cancel" doc:"Whether this job can be canceled in its current state."`
	CanRetry        bool       `json:"can_retry" doc:"Whether this job can be retried as a new linked attempt."`
	ItemCount       int        `json:"item_count" doc:"Number of items in a grouped job; 0 for a single-target job."`
	Items           []JobItem  `json:"items" doc:"Per-item states and results for grouped jobs."`
	CreatedAt       time.Time  `json:"created_at"`
	StartedAt       *time.Time `json:"started_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	FinishedAt      *time.Time `json:"finished_at"`
}

// TransformSchema makes progress, wait, and error nullable.
func (Job) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	nullable(s, "progress", "Measured progress while running or when finished; null when none is reported.")
	nullable(s, "wait", "Why the job is waiting in the queue; null when not waiting.")
	nullable(s, "error", "Redacted error summary when the job did not complete cleanly; null otherwise.")
	return s
}

// JobCounts summarizes active and unread failed jobs for the top-bar panel.
type JobCounts struct {
	Running      int `json:"running" doc:"Jobs currently running."`
	Queued       int `json:"queued" doc:"Jobs waiting in the queue."`
	UnreadFailed int `json:"unread_failed" doc:"Unread jobs that ended in failed, partially_completed, rolled_back, interrupted, or unknown."`
}

// JobFilter selects a preset view of job history.
type JobFilter string

const (
	FilterAll    JobFilter = "all"
	FilterActive JobFilter = "active"
	FilterFailed JobFilter = "failed"
)

// Valid reports whether f is a supported list filter.
func (f JobFilter) Valid() bool {
	return f == "" || f == FilterAll || f == FilterActive || f == FilterFailed
}

// Schema documents JobFilter as its enum.
func (JobFilter) Schema(huma.Registry) *huma.Schema {
	return enumSchema(FilterAll, FilterActive, FilterFailed)
}

// JobListResponse is returned by GET /jobs and as the initial SSE snapshot.
type JobListResponse struct {
	Jobs    []Job     `json:"jobs"`
	Counts  JobCounts `json:"counts"`
	HasMore bool      `json:"has_more" doc:"True when older matching jobs exist before the last item's id."`
}

// JobPing is the SSE keep-alive payload.
type JobPing struct {
	Time time.Time `json:"time"`
}

// JobStreamError is sent on an SSE stream when the requested job does not exist.
type JobStreamError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ReconcilePolicy determines how a daemon restart treats a job that was running.
type ReconcilePolicy string

const (
	// ReconcileInterrupt marks interrupted running jobs as Interrupted (never replayed).
	ReconcileInterrupt ReconcilePolicy = "interrupt"
	// ReconcileReconnect allows the feature to inspect and adopt a surviving external runner/unit.
	ReconcileReconnect ReconcilePolicy = "reconnect"
	// ReconcileRequeueSafe allows idempotent read-only work to be re-queued after validation.
	ReconcileRequeueSafe ReconcilePolicy = "requeue_safe"
)

// Valid reports whether p is a known reconcile policy.
func (p ReconcilePolicy) Valid() bool {
	return p == "" || p == ReconcileInterrupt || p == ReconcileReconnect || p == ReconcileRequeueSafe
}

// Lock names a resource that cannot be used by two conflicting jobs at once.
type Lock struct {
	Key        string `json:"key"`
	WaitCode   string `json:"wait_code,omitempty"`
	WaitDetail string `json:"wait_detail,omitempty"`
}

// CreateRequest describes a new durable job attempt to persist.
type CreateRequest struct {
	Feature                 string
	Action                  string
	Target                  JobTarget
	Initiator               JobInitiator
	RequiredScope           httpx.Scope
	State                   JobState // defaults to StateQueued
	Severity                JobSeverity
	OutcomeCode             string
	Steps                   []string
	Step                    string
	Progress                *JobProgress
	Wait                    *JobWait
	Error                   *JobError
	Links                   JobLinks
	RetryOf                 *int64
	Attempt                 int
	DedupeKey               string
	ProblemKey              string
	CancellableWhileRunning bool
	Retryable               bool
	ReconcilePolicy         ReconcilePolicy
	Locks                   []Lock
	Payload                 map[string]any
	AllowedPayloadKeys      []string
	Secrets                 []string
	Items                   []ItemSpec
}

// ItemSpec describes an item to insert or update in a grouped job.
type ItemSpec struct {
	Key               string
	Label             string
	Position          int
	State             JobItemState
	Severity          JobSeverity
	Step              string
	Wait              *JobWait
	Error             *JobError
	FeatureRecordKind string
	FeatureRecordID   string
	StartedAt         *time.Time
	FinishedAt        *time.Time
}

// ProgressUpdate updates an active job's step, measured progress, links,
// cancellability, or grouped items in one transaction. Nil pointer fields leave
// the stored values unchanged.
type ProgressUpdate struct {
	Step                    *string
	Steps                   []string
	Progress                *JobProgress
	ClearProgress           bool
	Links                   *JobLinks
	ProblemKey              *string
	CancellableWhileRunning *bool
	Items                   []ItemSpec
}

// FinishRequest records the terminal state and outcome of an active job.
type FinishRequest struct {
	State       JobState
	Severity    JobSeverity
	OutcomeCode string
	Step        *string
	Progress    *JobProgress
	Error       *JobError
	Links       *JobLinks
	ProblemKey  *string
	Record      RecordFunc
}

// RecordFunc writes a job's end into the feature's own record. It runs in the
// transaction that ends the job, so the two cannot disagree. job is the row as
// it ends. It must use q only, and it runs again when the transaction is
// retried.
type RecordFunc func(ctx context.Context, q *store.Queries, job store.Job) error

// ListOptions filters GET /jobs and Service.List.
type ListOptions struct {
	Filter  JobFilter
	State   JobState
	Feature string
	Before  int64
	Limit   int
}

func enumSchema[T ~string](vals ...T) *huma.Schema {
	out := make([]any, len(vals))
	for i, v := range vals {
		out[i] = string(v)
	}
	return &huma.Schema{Type: huma.TypeString, Enum: out}
}

// nullable turns an object property into "that object or null": huma refuses
// the nullable tag on an object field.
func nullable(s *huma.Schema, prop, doc string) {
	if p := s.Properties[prop]; p != nil && p.Ref != "" {
		s.Properties[prop] = &huma.Schema{Description: doc, OneOf: []*huma.Schema{{Ref: p.Ref}, {Type: "null"}}}
	}
}

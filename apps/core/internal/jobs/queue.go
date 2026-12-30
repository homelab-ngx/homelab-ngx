package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// AuthOp identifies which lifecycle operation is being authorized.
type AuthOp string

const (
	AuthOpEnqueue AuthOp = "enqueue"
	AuthOpStart   AuthOp = "start"
	AuthOpCancel  AuthOp = "cancel"
	AuthOpRetry   AuthOp = "retry"
)

// AuthRequest describes the job action being authorized against the caller in ctx.
type AuthRequest struct {
	Op      AuthOp
	Action  string
	Target  JobTarget
	Payload map[string]any
	Job     *Job // populated for start, cancel, and retry
}

// EnqueueRequest asks the queue to accept and schedule one job attempt.
type EnqueueRequest struct {
	JobID      int64 // populated by the queue during pre-start validation; zero on initial Enqueue
	Feature    string
	Action     string
	Target     JobTarget
	Initiator  JobInitiator
	Steps      []string
	Links      JobLinks
	DedupeKey  string
	ProblemKey string
	Locks      []Lock
	Payload    map[string]any
	Items      []ItemSpec
}

// RunResult is the outcome returned by an ActionHandler's Run or adopted runner.
type RunResult struct {
	State       JobState // defaults to StateCompleted when empty and Error == ""
	Severity    JobSeverity
	OutcomeCode string
	Step        *string
	Progress    *JobProgress
	ErrorCode   string
	Error       string
	Links       *JobLinks
	ProblemKey  *string
	// Secrets lists known secret values to scrub from Error before persistence.
	Secrets []string
	Record  RecordFunc
}

// ReconcileAction tells the queue how to handle a job that was running when the
// daemon stopped or the host rebooted.
type ReconcileAction string

const (
	// ReconcileActionInterrupt marks the attempt Interrupted (default, safest).
	ReconcileActionInterrupt ReconcileAction = "interrupt"
	// ReconcileActionAdopt keeps the job Running and attaches to a surviving
	// external runner/unit via ReconcileDecision.Attach.
	ReconcileActionAdopt ReconcileAction = "adopt"
	// ReconcileActionFinish records a terminal outcome discovered from the
	// feature's own record.
	ReconcileActionFinish ReconcileAction = "finish"
	// ReconcileActionRequeue puts the job back in Queued (permitted ONLY when
	// the job's reconcile policy is ReconcileRequeueSafe).
	ReconcileActionRequeue ReconcileAction = "requeue"
)

// ReconcileDecision is returned by ActionHandler.Reconcile on daemon startup.
type ReconcileDecision struct {
	Action    ReconcileAction
	Result    RunResult
	Attach    func(ctx context.Context, rc *RunContext) RunResult
	ErrorCode string
	Error     string
	Wait      *JobWait
}

// RunContext is handed to an ActionHandler while its job executes.
type RunContext struct {
	svc     *Service
	ar      *activeRun
	jobID   int64
	secrets []string
	Job     Job
	Payload map[string]any
}

func (rc *RunContext) id() int64 {
	if rc.jobID != 0 {
		return rc.jobID
	}
	return rc.Job.ID
}

func (rc *RunContext) scrubItems(items []ItemSpec) []ItemSpec {
	if len(rc.secrets) == 0 || len(items) == 0 {
		return items
	}
	scrubbed := make([]ItemSpec, len(items))
	for i, it := range items {
		it.Label = RedactKnown(it.Label, rc.secrets...)
		if it.Wait != nil {
			w := *it.Wait
			w.Detail = RedactKnown(w.Detail, rc.secrets...)
			it.Wait = &w
		}
		if it.Error != nil {
			e := *it.Error
			e.Message = RedactKnown(e.Message, rc.secrets...)
			it.Error = &e
		}
		scrubbed[i] = it
	}
	return scrubbed
}

// Redact scrubs known job secrets and standard credential patterns from s.
func (rc *RunContext) Redact(s string, extraSecrets ...string) string {
	all := rc.secrets
	if len(extraSecrets) > 0 {
		all = append(append([]string(nil), rc.secrets...), extraSecrets...)
	}
	return RedactKnown(s, all...)
}

// UpdateProgress durably updates the job's step, progress, links, cancellability,
// and/or grouped items in one transaction.
func (rc *RunContext) UpdateProgress(ctx context.Context, upd ProgressUpdate) error {
	if len(upd.Items) > 0 {
		upd.Items = rc.scrubItems(upd.Items)
	}
	j, err := rc.svc.UpdateProgress(ctx, rc.id(), upd)
	if err == nil {
		rc.Job = j
	}
	return err
}

// ReportProgress queues a non-blocking, coalesced progress update for this job.
// Safe to call from high-frequency callbacks such as child-process output readers
// without blocking on SQLite.
func (rc *RunContext) ReportProgress(upd ProgressUpdate) {
	if rc == nil || rc.svc == nil {
		return
	}
	if len(upd.Items) > 0 {
		upd.Items = rc.scrubItems(upd.Items)
	}
	rc.svc.ReportProgress(rc.id(), upd)
}

// SetStep updates the job's current step.
func (rc *RunContext) SetStep(ctx context.Context, step string) error {
	return rc.UpdateProgress(ctx, ProgressUpdate{Step: &step})
}

// SetProgress updates the job's measured progress.
func (rc *RunContext) SetProgress(ctx context.Context, p *JobProgress) error {
	upd := ProgressUpdate{Progress: p}
	if p == nil {
		upd.ClearProgress = true
	}
	return rc.UpdateProgress(ctx, upd)
}

// SetLinks attaches or updates feature record and safe log links.
func (rc *RunContext) SetLinks(ctx context.Context, links JobLinks) error {
	return rc.UpdateProgress(ctx, ProgressUpdate{Links: &links})
}

// BindFeatureRecord durably persists the owning feature's attempt identifier
// before external writes begin, so crash recovery can correlate the job row
// with external state and never replay a write.
func (rc *RunContext) BindFeatureRecord(ctx context.Context, kind, id string) error {
	kind = strings.TrimSpace(kind)
	id = strings.TrimSpace(id)
	if kind == "" || id == "" {
		return fmt.Errorf("%w: feature record kind and id are required", ErrInvalid)
	}
	return rc.SetLinks(ctx, JobLinks{
		FeatureRecordKind: kind,
		FeatureRecordID:   id,
	})
}

// UpsertItems updates grouped item states for this job, scrubbing any known job
// secrets from item labels, wait details, and error messages.
func (rc *RunContext) UpsertItems(ctx context.Context, items []ItemSpec) error {
	return rc.UpdateProgress(ctx, ProgressUpdate{Items: items})
}

// Finish ends the job before its handler returns, for a handler with cleanup
// left that must not decide how the job ended. The job keeps its locks until
// the handler returns. The handler returns res too: it has no effect once the
// job has ended, and is the next try when this one could not be stored. During
// a daemon shutdown the job stays running, as at the end of a handler.
func (rc *RunContext) Finish(res RunResult) {
	if !rc.svc.finishAfterRun(rc.jobID, rc.ar, res, rc.secrets) {
		rc.svc.scheduleRetry()
	}
}

// CancelRequested reports whether an explicit cancellation was requested for
// this run, distinguishing user cancellation from daemon shutdown when ctx is
// canceled.
func (rc *RunContext) CancelRequested() bool {
	if rc == nil || rc.svc == nil || rc.ar == nil {
		return false
	}
	rc.svc.qMu.Lock()
	canceled := rc.ar.cancelRequested
	rc.svc.qMu.Unlock()
	return canceled
}

// SetCancellable updates whether this running job can currently be canceled
// safely (for example, turning off cancellation once a disk wipe or final swap
// point is reached). Turning cancellation off fails with ErrCancelRequested
// (wrapping context.Canceled) if a cancel request was already accepted, so the
// handler must check the returned error before starting irreversible work.
func (rc *RunContext) SetCancellable(ctx context.Context, ok bool) error {
	rc.svc.qMu.Lock()
	if rc.ar != nil {
		if !ok && rc.ar.cancelRequested {
			rc.svc.qMu.Unlock()
			return fmt.Errorf("%w: %w", ErrCancelRequested, context.Canceled)
		}
		rc.ar.cancellable = ok
	}
	rc.svc.qMu.Unlock()
	j, err := rc.svc.UpdateProgress(ctx, rc.id(), ProgressUpdate{CancellableWhileRunning: &ok})
	if err == nil {
		rc.Job = j
	}
	return err
}

// ActionHandler defines how a feature owns validation, locks, execution,
// cancellation, and restart recovery for one job action.
type ActionHandler struct {
	// Feature is the default feature domain if EnqueueRequest.Feature is empty.
	Feature string
	// RequiredScope is the API scope required to enqueue, cancel, or retry this
	// action. Defaults to httpx.ScopeOperator.
	RequiredScope httpx.Scope
	// ReconcilePolicy controls restart behavior. Defaults to ReconcileInterrupt.
	ReconcilePolicy ReconcilePolicy
	// CancellableWhileRunning indicates whether Run supports safe cancellation
	// via its context.
	CancellableWhileRunning bool
	// Retryable indicates whether terminal attempts may be retried.
	Retryable bool
	// DefaultSteps lists the ordered step codes for this action when known.
	DefaultSteps []string
	// AllowedPayloadKeys restricts persisted payload parameters to an explicit
	// allowlist of safe field names (such as IDs and references). When non-nil,
	// any key outside this list is rejected with ErrPayloadUnsafe (an empty
	// non-nil slice []string{} rejects all payload fields).
	AllowedPayloadKeys []string
	// SecretValues optionally returns known secret values associated with the
	// job's target or payload so Jobs scrubs them before persisting errors,
	// wait details, or item text.
	SecretValues func(ctx context.Context, target JobTarget, payload map[string]any) []string

	// Authorize checks whether the caller in ctx may enqueue, start, cancel, or
	// retry this job. Called in addition to RequiredScope enforcement.
	Authorize func(ctx context.Context, req AuthRequest) error
	// Validate checks target existence, approvals, and prerequisites. Called on
	// Enqueue, immediately before starting a queued job, and on Retry.
	Validate func(ctx context.Context, req EnqueueRequest) error
	// PrepareRetry optionally rebuilds a retry request from the previous
	// attempt (for example, keeping only failed or interrupted items after a
	// partial restore and recomputing payload or locks) before Validate runs.
	PrepareRetry func(ctx context.Context, orig Job, req EnqueueRequest) (EnqueueRequest, error)
	// Locks computes the resource locks required by this job. Disjoint lock sets
	// run in parallel; intersecting lock sets serialize in FIFO request order.
	Locks func(ctx context.Context, req EnqueueRequest) ([]Lock, error)
	// Run executes the job after Validate succeeds and all Locks are acquired.
	Run func(ctx context.Context, rc *RunContext) RunResult
	// Reconcile inspects a job that was StateRunning when the daemon stopped or
	// rebooted, before any queued work is dispatched. Must never blindly replay
	// a write. When nil, interrupted running jobs are marked StateInterrupted.
	Reconcile func(ctx context.Context, job Job, payload map[string]any, rebooted bool) ReconcileDecision
	// WaitForJobs, when non-nil and returning a non-nil JobWait, tells the queue
	// that this job waits until all other active non-held jobs finish before
	// starting, and while queued or running holds new scheduled jobs with the
	// returned JobWait reason (for example power_hold or update_hold).
	WaitForJobs func(initiator JobInitiator, payload map[string]any) *JobWait
}

type scheduledHold struct {
	ownerJobID int64
	fromSched  bool
	wait       *JobWait
}

type activeRun struct {
	jobID             int64
	label             string
	locks             []Lock
	waitForJobs       bool
	starting          bool
	finished          bool
	cancellable       bool
	cancelRequested   bool
	canceledInHandoff bool
	cancelErr         error
	handoffCancel     context.CancelFunc
	cancel            context.CancelFunc
	done              chan struct{}
}

type lockClaim struct {
	jobID int64
	label string
}

// RegisterAction registers the owning feature's handler for action.
func (s *Service) RegisterAction(action string, h ActionHandler) {
	action = strings.TrimSpace(action)
	if action == "" {
		panic("jobs: action name must not be empty")
	}
	if h.RequiredScope == "" {
		h.RequiredScope = httpx.ScopeOperator
	}
	if h.ReconcilePolicy == "" {
		h.ReconcilePolicy = ReconcileInterrupt
	}
	s.qMu.Lock()
	s.handlers[action] = h
	s.qMu.Unlock()
}

func (s *Service) handlerFor(action string) (ActionHandler, bool) {
	s.qMu.Lock()
	h, ok := s.handlers[action]
	s.qMu.Unlock()
	return h, ok
}

// HoldScheduled holds queued scheduled jobs while a host power action or
// deferred update is waiting for running jobs to finish.
func (s *Service) HoldScheduled(code, detail string) {
	s.qMu.Lock()
	s.holdSched = &JobWait{
		Code:   strings.TrimSpace(code),
		Detail: truncate(RedactText(strings.TrimSpace(detail)), maxDetailBytes),
	}
	s.qMu.Unlock()
	s.notifyDispatch()
}

// RequireFeatureReady gates reconciliation and dispatch for each named feature
// domain until MarkFeatureReady is called for it. Call before Run so a feature's
// own startup recovery (such as stack attempt cleanup or backup runner
// adoption) finishes before Jobs dispatches or reconciles work for that feature.
func (s *Service) RequireFeatureReady(features ...string) {
	s.qMu.Lock()
	for _, f := range features {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if _, exists := s.featureGates[f]; !exists {
			s.featureGates[f] = false
		}
	}
	s.qMu.Unlock()
}

// MarkFeatureReady records that startup recovery for each named feature domain
// has completed and wakes the queue to reconcile and dispatch pending work for
// those features.
func (s *Service) MarkFeatureReady(features ...string) {
	s.qMu.Lock()
	for _, f := range features {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		s.featureGates[f] = true
	}
	s.qMu.Unlock()
	s.notifyDispatch()
}

func (s *Service) isFeatureReady(feature string) bool {
	feature = strings.TrimSpace(feature)
	s.qMu.Lock()
	ready, gated := s.featureGates[feature]
	s.qMu.Unlock()
	return !gated || ready
}

// ReleaseScheduledHold releases any scheduled-job hold and wakes the queue.
func (s *Service) ReleaseScheduledHold() {
	s.qMu.Lock()
	s.holdSched = nil
	s.qMu.Unlock()
	s.notifyDispatch()
}

func sanitizeJobWait(w *JobWait) *JobWait {
	if w == nil {
		return nil
	}
	return &JobWait{
		Code:          strings.TrimSpace(w.Code),
		Detail:        truncate(RedactText(strings.TrimSpace(w.Detail)), maxDetailBytes),
		BlockingJobID: w.BlockingJobID,
	}
}

func (s *Service) scheduledHoldForLocked(jobID int64, initKind JobInitiatorKind) *JobWait {
	if initKind != InitiatorSchedule {
		return nil
	}
	if s.holdSched != nil {
		return s.holdSched
	}
	for _, h := range s.autoHolds {
		if !h.fromSched {
			return h.wait
		}
	}
	for _, h := range s.autoHolds {
		if h.ownerJobID != jobID {
			return h.wait
		}
	}
	return nil
}

func (s *Service) scheduledHoldFor(jobID int64, initKind JobInitiatorKind) *JobWait {
	s.qMu.Lock()
	defer s.qMu.Unlock()
	return s.scheduledHoldForLocked(jobID, initKind)
}

func (s *Service) rowWaitForJobsLocked(row store.Job) *JobWait {
	h, ok := s.handlers[row.Action]
	if !ok || h.WaitForJobs == nil {
		return nil
	}
	payload, _ := decodePayload(row.PayloadJson)
	return sanitizeJobWait(h.WaitForJobs(JobInitiator{
		Kind: JobInitiatorKind(row.InitiatorKind),
		Name: row.InitiatorName,
	}, payload))
}

func (s *Service) hasOtherActiveBlockerLocked(ctx context.Context, jobID int64) bool {
	rows, err := s.st.Queries().ListActiveJobs(ctx)
	if err != nil {
		// Fail closed: if we cannot verify the queue is idle, defer and retry.
		return true
	}
	for _, other := range rows {
		if _, pf := s.pendingFinishes[other.ID]; other.ID == jobID || pf {
			continue
		}
		switch JobState(other.State) {
		case StateRunning:
			return true
		case StateQueued:
			if s.scheduledHoldForLocked(other.ID, JobInitiatorKind(other.InitiatorKind)) != nil {
				continue
			}
			if s.rowWaitForJobsLocked(other) != nil && other.ID > jobID {
				continue
			}
			return true
		}
	}
	return false
}

// Enqueue validates, authorizes, persists, and schedules a new job attempt.
func (s *Service) Enqueue(ctx context.Context, req EnqueueRequest) (Job, error) {
	action := strings.TrimSpace(req.Action)
	if action == "" {
		return Job{}, fmt.Errorf("%w: action is required", ErrInvalid)
	}
	h, ok := s.handlerFor(action)
	if !ok {
		return Job{}, fmt.Errorf("%w: %s", ErrUnknownAction, action)
	}
	if strings.TrimSpace(req.Feature) == "" {
		req.Feature = h.Feature
	}
	if req.Initiator.Kind == "" {
		req.Initiator = initiatorFromContext(ctx)
	}
	if err := s.checkAuthorization(ctx, h.RequiredScope, h, true, AuthRequest{
		Op:      AuthOpEnqueue,
		Action:  action,
		Target:  req.Target,
		Payload: req.Payload,
	}); err != nil {
		return Job{}, err
	}
	if h.Validate != nil {
		if err := h.Validate(ctx, req); err != nil {
			return Job{}, err
		}
	}
	locks, err := resolveLocks(ctx, h, req)
	if err != nil {
		return Job{}, err
	}
	steps := req.Steps
	if len(steps) == 0 && len(h.DefaultSteps) > 0 {
		steps = append([]string(nil), h.DefaultSteps...)
	}

	var secrets []string
	if h.SecretValues != nil {
		secrets = h.SecretValues(ctx, req.Target, req.Payload)
	}

	job, err := s.Create(ctx, CreateRequest{
		Feature:                 req.Feature,
		Action:                  action,
		Target:                  req.Target,
		Initiator:               req.Initiator,
		RequiredScope:           h.RequiredScope,
		State:                   StateQueued,
		Steps:                   steps,
		Links:                   req.Links,
		DedupeKey:               req.DedupeKey,
		ProblemKey:              req.ProblemKey,
		CancellableWhileRunning: h.CancellableWhileRunning,
		Retryable:               h.Retryable,
		ReconcilePolicy:         h.ReconcilePolicy,
		Locks:                   locks,
		Payload:                 req.Payload,
		AllowedPayloadKeys:      h.AllowedPayloadKeys,
		Secrets:                 secrets,
		Items:                   req.Items,
	})
	if err != nil {
		return Job{}, err
	}
	if h.WaitForJobs != nil {
		if hw := sanitizeJobWait(h.WaitForJobs(req.Initiator, req.Payload)); hw != nil {
			s.qMu.Lock()
			s.autoHolds = append(s.autoHolds, scheduledHold{
				ownerJobID: job.ID,
				fromSched:  req.Initiator.Kind == InitiatorSchedule,
				wait:       hw,
			})
			s.qMu.Unlock()
		}
	}
	s.notifyDispatch()
	return job, nil
}

// Run reconciles any persisted running attempts against their owning features
// and then dispatches persisted and newly queued work until ctx is canceled.
func (s *Service) Run(ctx context.Context) error {
	s.qMu.Lock()
	if s.started {
		s.qMu.Unlock()
		return errors.New("jobs: queue already started")
	}
	s.bgCtx = ctx
	s.started = true
	s.qMu.Unlock()

	defer func() {
		s.closeSubscribers()
		s.qMu.Lock()
		// Cancel in-flight handoffs so Validate does not linger during shutdown;
		// running jobs observe bgCtx cancellation and stay Running in SQLite so
		// the next daemon start reconciles them cleanly.
		for _, ar := range s.activeRuns {
			if ar.starting && ar.handoffCancel != nil {
				ar.handoffCancel()
			}
		}
		s.qMu.Unlock()
		s.runWG.Wait()
		s.closeAllProgress()
		s.qMu.Lock()
		s.started = false
		s.bgCtx = nil
		s.qMu.Unlock()
	}()

	if err := s.reconcileOnStart(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		s.recordPersistFailure("reconcile_list", 0, err)
		s.scheduleRetry()
	} else {
		s.dispatchPass(ctx)
	}

	var retryTimer *time.Timer
	var retryC <-chan time.Time
	stopRetry := func() {
		if retryTimer != nil {
			if !retryTimer.Stop() {
				select {
				case <-retryTimer.C:
				default:
				}
			}
			retryTimer = nil
			retryC = nil
		}
	}
	defer stopRetry()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.retryCh:
			if retryTimer == nil {
				retryTimer = time.NewTimer(s.nextRetryDelay())
				retryC = retryTimer.C
			}
		case <-retryC:
			retryTimer = nil
			retryC = nil
			s.dispatchPass(ctx)
		case <-s.dispatchCh:
			s.dispatchPass(ctx)
		}
	}
}

func (s *Service) injectFault(op string) error {
	s.qMu.Lock()
	fn := s.testFault
	s.qMu.Unlock()
	if fn != nil {
		return fn(op)
	}
	return nil
}

func (s *Service) scheduleRetry() {
	select {
	case s.retryCh <- struct{}{}:
	default:
	}
}

func (s *Service) nextRetryDelay() time.Duration {
	s.qMu.Lock()
	base := s.retryBase
	maxDelay := s.retryMax
	failures := s.retryFailures
	s.qMu.Unlock()
	if base <= 0 {
		base = 250 * time.Millisecond
	}
	if maxDelay < base {
		maxDelay = base
	}
	shift := failures
	if shift > 5 {
		shift = 5
	}
	d := base << shift
	if d > maxDelay {
		d = maxDelay
	}
	return d
}

func (s *Service) recordPersistFailure(op string, jobID int64, err error) {
	s.qMu.Lock()
	s.retryFailures++
	n := s.retryFailures
	cb := s.onPersistFailure
	s.qMu.Unlock()

	if n >= 3 {
		s.log.Error("persistent job store failure", "op", op, "job_id", jobID, "consecutive_failures", n, "error", err)
	} else {
		s.log.Warn("job store operation failed; retrying", "op", op, "job_id", jobID, "consecutive_failures", n, "error", err)
	}
	if cb != nil {
		cb(op, jobID, err)
	}
}

func (s *Service) resetRetryFailuresIfHealthy() {
	s.qMu.Lock()
	if s.startupReconcile && len(s.pendingFinishes) == 0 && len(s.pendingReconcile) == 0 {
		s.retryFailures = 0
	}
	s.qMu.Unlock()
}

// reconcileOnStart inspects every job that was StateRunning before this daemon
// started, BEFORE any queued job is dispatched.
func (s *Service) reconcileOnStart(ctx context.Context) error {
	if err := s.injectFault("reconcile_list"); err != nil {
		return err
	}
	rows, err := s.st.Queries().ListActiveJobs(ctx)
	if err != nil {
		return err
	}
	s.qMu.Lock()
	s.startupReconcile = true
	s.qMu.Unlock()

	hadErr := false
	for _, row := range rows {
		if JobState(row.State) != StateRunning {
			continue
		}
		if !s.isFeatureReady(row.Feature) {
			// Wait for the owning feature's startup recovery (e.g. backup
			// adoption or stack attempt cleanup) before reconciling this row.
			s.qMu.Lock()
			s.pendingReconcile[row.ID] = true
			s.qMu.Unlock()
			continue
		}
		if err := s.reconcileRunningRow(ctx, row); err != nil {
			hadErr = true
			s.qMu.Lock()
			if _, queuedFinish := s.pendingFinishes[row.ID]; !queuedFinish {
				s.pendingReconcile[row.ID] = true
			}
			s.qMu.Unlock()
			s.recordPersistFailure("reconcile_row", row.ID, err)
		}
	}
	if hadErr {
		s.scheduleRetry()
	}
	return nil
}

func (s *Service) reconcileRunningRow(ctx context.Context, row store.Job) error {
	if err := s.injectFault("reconcile_row"); err != nil {
		return err
	}
	rebooted := row.BootID != "" && s.bootID != "" && row.BootID != s.bootID
	interruptMsg := "Interrupted by daemon restart."
	if rebooted {
		interruptMsg = "Interrupted by host reboot."
	}

	h, ok := s.handlerFor(row.Action)
	if !ok || h.Reconcile == nil {
		return s.finishOrQueue(ctx, row.ID, FinishRequest{
			State:       StateInterrupted,
			OutcomeCode: "interrupted",
			Error:       &JobError{Code: "interrupted", Message: interruptMsg},
		})
	}

	job, err := s.hydrateOne(ctx, row)
	if err != nil {
		return err
	}
	payload, perr := decodePayload(row.PayloadJson)
	if perr != nil {
		return s.finishOrQueue(ctx, row.ID, FinishRequest{
			State:       StateFailed,
			OutcomeCode: "corrupt_job_metadata",
			Error:       &JobError{Code: "corrupt_job_metadata", Message: perr.Error()},
		})
	}
	var secrets []string
	if h.SecretValues != nil {
		secrets = h.SecretValues(ctx, job.Target, payload)
	}
	decision := h.Reconcile(ctx, job, payload, rebooted)

	switch decision.Action {
	case ReconcileActionAdopt:
		if decision.Attach == nil {
			return s.finishOrQueue(ctx, row.ID, FinishRequest{
				State:       StateInterrupted,
				OutcomeCode: "interrupted",
				Error:       &JobError{Code: "interrupted", Message: interruptMsg},
			})
		}
		locks, lerr := decodeLocks(row.LocksJson)
		if lerr != nil {
			return s.finishOrQueue(ctx, row.ID, FinishRequest{
				State:       StateFailed,
				OutcomeCode: "corrupt_job_metadata",
				Error:       &JobError{Code: "corrupt_job_metadata", Message: lerr.Error()},
			})
		}
		execCtx, execCancel := context.WithCancel(s.bgCtx)
		ar := &activeRun{
			jobID:       row.ID,
			label:       jobLabel(row),
			locks:       locks,
			starting:    false,
			cancellable: row.CancellableWhileRunning,
			cancel:      execCancel,
			done:        make(chan struct{}),
		}
		s.qMu.Lock()
		if s.activeRuns[row.ID] != nil {
			s.qMu.Unlock()
			execCancel()
			return nil
		}
		s.activeRuns[row.ID] = ar
		s.runWG.Add(1)
		s.qMu.Unlock()

		go s.runAdopted(execCtx, row, job, payload, secrets, ar, decision.Attach)
		return nil

	case ReconcileActionFinish:
		st := decision.Result.State
		if !st.IsTerminal() {
			st = StateUnknown
		}
		allSecrets := append(append([]string(nil), secrets...), decision.Result.Secrets...)
		var jerr *JobError
		if decision.Result.Error != "" || decision.Result.ErrorCode != "" {
			jerr = &JobError{Code: decision.Result.ErrorCode, Message: RedactKnown(decision.Result.Error, allSecrets...)}
		}
		return s.finishOrQueue(ctx, row.ID, FinishRequest{
			State:       st,
			Severity:    decision.Result.Severity,
			OutcomeCode: decision.Result.OutcomeCode,
			Step:        decision.Result.Step,
			Progress:    sanitizeProgressForFinish(s.log, row.ID, decision.Result.Progress),
			Error:       jerr,
			Links:       decision.Result.Links,
			ProblemKey:  decision.Result.ProblemKey,
			Record:      decision.Result.Record,
		})

	case ReconcileActionRequeue:
		// Safety invariant: only jobs explicitly marked ReconcileRequeueSafe
		// may ever re-enter the queue after being interrupted mid-run.
		if ReconcilePolicy(row.ReconcilePolicy) != ReconcileRequeueSafe {
			return s.finishOrQueue(ctx, row.ID, FinishRequest{
				State:       StateInterrupted,
				OutcomeCode: "interrupted",
				Error: &JobError{
					Code:    "interrupted",
					Message: interruptMsg + " Automatic replay is disabled for this action.",
				},
			})
		}
		waitCode, waitDetail := "requeued_after_restart", "Waiting to re-validate after restart."
		if decision.Wait != nil {
			if decision.Wait.Code != "" {
				waitCode = decision.Wait.Code
			}
			if decision.Wait.Detail != "" {
				waitDetail = decision.Wait.Detail
			}
		}
		n, err := s.st.Queries().RequeueJobIfRunning(ctx, store.RequeueJobIfRunningParams{
			WaitCode:   waitCode,
			WaitDetail: truncate(RedactText(waitDetail), maxDetailBytes),
			UpdatedAt:  s.now().UnixMilli(),
			ID:         row.ID,
		})
		if err != nil {
			return err
		}
		if n > 0 {
			if updated, gerr := s.Get(ctx, row.ID); gerr == nil {
				s.publish(updated)
			}
		}
		return nil

	default:
		msg := decision.Error
		if msg == "" {
			msg = interruptMsg
		}
		code := decision.ErrorCode
		if code == "" {
			code = "interrupted"
		}
		return s.finishOrQueue(ctx, row.ID, FinishRequest{
			State:       StateInterrupted,
			OutcomeCode: "interrupted",
			Error:       &JobError{Code: code, Message: msg},
		})
	}
}

func (s *Service) finishOrQueue(ctx context.Context, id int64, req FinishRequest) error {
	if err := s.persistFinishAttempt(ctx, id, req); err != nil {
		s.qMu.Lock()
		s.pendingFinishes[id] = req
		s.qMu.Unlock()
		return err
	}
	return nil
}

func (s *Service) persistFinishAttempt(ctx context.Context, id int64, req FinishRequest) error {
	if err := s.injectFault("finish_job"); err != nil {
		return err
	}
	_, err := s.Finish(ctx, id, req)
	if err == nil || errors.Is(err, ErrAlreadyFinished) || errors.Is(err, ErrNotFound) {
		return nil
	}
	if errors.Is(err, ErrInvalid) {
		// Drop malformed optional fields (such as an invalid progress value) so
		// a buggy handler can never trap a job in Running forever.
		fallback := FinishRequest{
			State:       req.State,
			OutcomeCode: req.OutcomeCode,
			Error:       req.Error,
			Record:      req.Record,
		}
		if !fallback.State.IsTerminal() {
			fallback.State = StateUnknown
		}
		s.log.Warn("retrying finish without invalid optional fields", "job_id", id, "error", err)
		_, ferr := s.Finish(ctx, id, fallback)
		if ferr == nil || errors.Is(ferr, ErrAlreadyFinished) || errors.Is(ferr, ErrNotFound) {
			return nil
		}
		return ferr
	}
	return err
}

func (s *Service) flushPendingFinishes(ctx context.Context) bool {
	s.qMu.Lock()
	if len(s.pendingFinishes) == 0 {
		s.qMu.Unlock()
		return false
	}
	pending := make(map[int64]FinishRequest, len(s.pendingFinishes))
	for id, req := range s.pendingFinishes {
		pending[id] = req
	}
	s.qMu.Unlock()

	hadErr := false
	for id, req := range pending {
		if err := s.persistFinishAttempt(ctx, id, req); err != nil {
			hadErr = true
			s.recordPersistFailure("finish_job", id, err)
			continue
		}
		s.qMu.Lock()
		delete(s.pendingFinishes, id)
		s.qMu.Unlock()
	}
	return hadErr
}

func (s *Service) flushPendingReconcile(ctx context.Context) bool {
	s.qMu.Lock()
	if len(s.pendingReconcile) == 0 {
		s.qMu.Unlock()
		return false
	}
	ids := make([]int64, 0, len(s.pendingReconcile))
	for id := range s.pendingReconcile {
		ids = append(ids, id)
	}
	s.qMu.Unlock()

	hadErr := false
	for _, id := range ids {
		row, err := s.st.Queries().GetJob(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			s.qMu.Lock()
			delete(s.pendingReconcile, id)
			s.qMu.Unlock()
			continue
		}
		if err != nil {
			hadErr = true
			s.recordPersistFailure("reconcile_row", id, err)
			continue
		}
		if JobState(row.State) != StateRunning {
			s.qMu.Lock()
			delete(s.pendingReconcile, id)
			s.qMu.Unlock()
			continue
		}
		if !s.isFeatureReady(row.Feature) {
			continue
		}
		if err := s.reconcileRunningRow(ctx, row); err != nil {
			hadErr = true
			s.qMu.Lock()
			if _, queuedFinish := s.pendingFinishes[id]; queuedFinish {
				delete(s.pendingReconcile, id)
			}
			s.qMu.Unlock()
			s.recordPersistFailure("reconcile_row", id, err)
			continue
		}
		s.qMu.Lock()
		delete(s.pendingReconcile, id)
		s.qMu.Unlock()
	}
	return hadErr
}

func sanitizeProgressForFinish(log *slog.Logger, id int64, p *JobProgress) *JobProgress {
	if p == nil {
		return nil
	}
	if !p.Kind.Valid() || p.Current < 0 || (p.Total != nil && *p.Total < 0) {
		log.Warn("ignoring invalid final progress on finished job", "job_id", id, "kind", p.Kind, "current", p.Current)
		return nil
	}
	return p
}

func runningSnapshotFromRow(row store.Job, bootID string, nowMS int64) Job {
	cp := row
	cp.State = string(StateRunning)
	cp.WaitCode = ""
	cp.WaitDetail = ""
	cp.WaitJobID = nil
	cp.BootID = bootID
	cp.StartedAt = &nowMS
	cp.UpdatedAt = nowMS
	return jobFromStore(cp, nil, nil)
}

func (s *Service) notifyDispatch() {
	select {
	case s.dispatchCh <- struct{}{}:
	default:
	}
}

// dispatchPass walks queued jobs in strict FIFO order (id ASC), starting
// independent jobs in parallel and updating wait reasons for conflicting jobs.
func (s *Service) dispatchPass(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	s.qMu.Lock()
	reconciledStart := s.startupReconcile
	s.qMu.Unlock()
	if !reconciledStart {
		if err := s.reconcileOnStart(ctx); err != nil {
			if ctx.Err() == nil {
				s.recordPersistFailure("reconcile_list", 0, err)
				s.scheduleRetry()
			}
			return
		}
	}

	pendingErr := s.flushPendingFinishes(ctx)
	if s.flushPendingReconcile(ctx) {
		pendingErr = true
	}

	if err := s.injectFault("dispatch_list"); err != nil {
		s.recordPersistFailure("dispatch_list", 0, err)
		s.scheduleRetry()
		return
	}
	rows, err := s.st.Queries().ListActiveJobs(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.recordPersistFailure("dispatch_list", 0, err)
			s.scheduleRetry()
		}
		return
	}
	if pendingErr {
		s.scheduleRetry()
	} else {
		s.resetRetryFailuresIfHealthy()
	}

	s.qMu.Lock()
	claimed := make(map[string]lockClaim)
	for id, ar := range s.activeRuns {
		for _, l := range ar.locks {
			if l.Key != "" {
				claimed[l.Key] = lockClaim{jobID: id, label: ar.label}
			}
		}
	}
	pendingFinishIDs := make(map[int64]bool, len(s.pendingFinishes))
	for id := range s.pendingFinishes {
		pendingFinishIDs[id] = true
	}
	pendingReconcileIDs := make(map[int64]bool, len(s.pendingReconcile))
	for id := range s.pendingReconcile {
		pendingReconcileIDs[id] = true
	}
	// Runs whose job has ended while the handler still cleans up
	// (RunContext.Finish). The rows no longer have them as active.
	activeRows := make(map[int64]bool, len(rows))
	for _, row := range rows {
		activeRows[row.ID] = !pendingFinishIDs[row.ID]
	}
	var endedRuns []lockClaim
	for id, ar := range s.activeRuns {
		if !activeRows[id] {
			endedRuns = append(endedRuns, lockClaim{jobID: id, label: ar.label})
		}
	}
	// Derive automatic scheduled-work holds from active WaitForJobs jobs so
	// holds survive restarts and release automatically on cancel or finish.
	waitForJobsRows := make(map[int64]*JobWait)
	var autoHolds []scheduledHold
	for _, row := range rows {
		if pendingFinishIDs[row.ID] {
			continue
		}
		if hw := s.rowWaitForJobsLocked(row); hw != nil {
			waitForJobsRows[row.ID] = hw
			autoHolds = append(autoHolds, scheduledHold{
				ownerJobID: row.ID,
				fromSched:  JobInitiatorKind(row.InitiatorKind) == InitiatorSchedule,
				wait:       hw,
			})
		}
	}
	s.autoHolds = autoHolds
	heldSchedIDs := make(map[int64]bool)
	for _, row := range rows {
		if JobState(row.State) == StateQueued && !pendingFinishIDs[row.ID] {
			if s.scheduledHoldForLocked(row.ID, JobInitiatorKind(row.InitiatorKind)) != nil {
				heldSchedIDs[row.ID] = true
			}
		}
	}
	s.qMu.Unlock()

	// Also respect locks of any DB-running rows not tracked in activeRuns, and
	// remember which features still have unreconciled startup rows.
	unreconciledFeatures := make(map[string]bool)
	for _, row := range rows {
		if JobState(row.State) != StateRunning {
			continue
		}
		if pendingReconcileIDs[row.ID] {
			unreconciledFeatures[strings.TrimSpace(row.Feature)] = true
		}
		rowLocks, lerr := decodeLocks(row.LocksJson)
		if lerr != nil {
			s.log.Error("malformed locks_json on running job", "job_id", row.ID, "error", lerr)
			continue
		}
		for _, l := range rowLocks {
			if l.Key != "" {
				if _, exists := claimed[l.Key]; !exists {
					claimed[l.Key] = lockClaim{jobID: row.ID, label: jobLabel(row)}
				}
			}
		}
	}

	var waitUpdates []waitUpdate
	queueWait := func(row store.Job, want *JobWait) {
		if waitChanged(row, want) {
			waitUpdates = append(waitUpdates, waitUpdate{id: row.ID, wait: want})
		}
	}

	for _, row := range rows {
		if JobState(row.State) != StateQueued {
			continue
		}
		// Skip if already in handoff or awaiting a deferred terminal write.
		s.qMu.Lock()
		_, inFlight := s.activeRuns[row.ID]
		s.qMu.Unlock()
		if inFlight {
			continue
		}

		locks, lerr := decodeLocks(row.LocksJson)
		if lerr != nil {
			if ferr := s.finishOrQueue(ctx, row.ID, FinishRequest{
				State:       StateFailed,
				OutcomeCode: "corrupt_job_metadata",
				Error:       &JobError{Code: "corrupt_job_metadata", Message: lerr.Error()},
			}); ferr != nil {
				s.recordPersistFailure("corrupt_locks", row.ID, ferr)
				s.scheduleRetry()
			}
			continue
		}
		if pendingFinishIDs[row.ID] {
			// Keep locks reserved until the queued terminal state (such as a
			// handoff cancel or validation failure) commits cleanly.
			for _, l := range locks {
				if l.Key != "" {
					if _, exists := claimed[l.Key]; !exists {
						claimed[l.Key] = lockClaim{jobID: row.ID, label: jobLabel(row)}
					}
				}
			}
			continue
		}

		// Gate dispatch per feature until that feature has finished its own
		// startup recovery and its pre-existing running jobs are reconciled.
		if !s.isFeatureReady(row.Feature) || unreconciledFeatures[strings.TrimSpace(row.Feature)] {
			queueWait(row, &JobWait{
				Code:   "feature_recovering",
				Detail: "Waiting for feature recovery to finish.",
			})
			for _, l := range locks {
				if l.Key != "" {
					if _, exists := claimed[l.Key]; !exists {
						claimed[l.Key] = lockClaim{jobID: row.ID, label: jobLabel(row)}
					}
				}
			}
			continue
		}

		// Check scheduled-work hold (used by power actions and deferred updates).
		// Held scheduled jobs must not reserve locks so they cannot block the
		// deferred action that installed the hold.
		if hold := s.scheduledHoldFor(row.ID, JobInitiatorKind(row.InitiatorKind)); hold != nil {
			queueWait(row, hold)
			continue
		}

		// Check lock contention against active runs and earlier queued waiters.
		var blocker *lockClaim
		var blockedLock Lock
		for _, l := range locks {
			if l.Key == "" {
				continue
			}
			if c, busy := claimed[l.Key]; busy {
				cp := c
				blocker = &cp
				blockedLock = l
				break
			}
		}

		if blocker != nil {
			waitCode := blockedLock.WaitCode
			if waitCode == "" {
				waitCode = "resource_busy"
			}
			waitDetail := blockedLock.WaitDetail
			if waitDetail == "" {
				waitDetail = fmt.Sprintf("Waiting for %s", blocker.label)
			}
			bid := blocker.jobID
			queueWait(row, &JobWait{
				Code:          waitCode,
				Detail:        waitDetail,
				BlockingJobID: &bid,
			})
			// Fair FIFO reservation: reserve this waiting job's locks so a later
			// job competing for any of them cannot starve this one, while still
			// allowing jobs with completely disjoint locks to run in parallel.
			for _, l := range locks {
				if l.Key != "" {
					if _, exists := claimed[l.Key]; !exists {
						claimed[l.Key] = lockClaim{jobID: row.ID, label: jobLabel(row)}
					}
				}
			}
			continue
		}

		// Check wait-for-jobs deferral (used by Live Extension updates and
		// deferred power actions). Never wait on self, held scheduled jobs, or
		// later WaitForJobs jobs.
		if waitForJobsRows[row.ID] != nil {
			var firstBlocker lockClaim
			blockerCount := len(endedRuns)
			if blockerCount > 0 {
				firstBlocker = endedRuns[0]
			}
			for _, other := range rows {
				if other.ID == row.ID || pendingFinishIDs[other.ID] {
					continue
				}
				switch JobState(other.State) {
				case StateRunning:
					if blockerCount == 0 {
						firstBlocker = lockClaim{jobID: other.ID, label: jobLabel(other)}
					}
					blockerCount++
				case StateQueued:
					if heldSchedIDs[other.ID] {
						continue
					}
					if waitForJobsRows[other.ID] != nil && other.ID > row.ID {
						continue
					}
					if blockerCount == 0 {
						firstBlocker = lockClaim{jobID: other.ID, label: jobLabel(other)}
					}
					blockerCount++
				}
			}
			if blockerCount > 0 {
				detail := fmt.Sprintf("Waiting for %s to finish.", firstBlocker.label)
				if blockerCount > 1 {
					detail = fmt.Sprintf("Waiting for %d active jobs to finish.", blockerCount)
				}
				bid := firstBlocker.jobID
				queueWait(row, &JobWait{
					Code:          "jobs_running",
					Detail:        detail,
					BlockingJobID: &bid,
				})
				continue
			}
		}

		h, ok := s.handlerFor(row.Action)
		if !ok || h.Run == nil {
			// Unregistered action: leave waiting if daemon is still registering,
			// with an explicit wait reason.
			queueWait(row, &JobWait{
				Code:   "handler_unavailable",
				Detail: "Waiting for feature handler to register.",
			})
			continue
		}

		// Reserve locks immediately and launch handoff + execution.
		for _, l := range locks {
			if l.Key != "" {
				claimed[l.Key] = lockClaim{jobID: row.ID, label: jobLabel(row)}
			}
		}

		handoffCtx, handoffCancel := context.WithCancel(ctx)
		ar := &activeRun{
			jobID:         row.ID,
			label:         jobLabel(row),
			locks:         locks,
			waitForJobs:   waitForJobsRows[row.ID] != nil,
			starting:      true,
			cancellable:   row.CancellableWhileRunning,
			handoffCancel: handoffCancel,
			done:          make(chan struct{}),
		}
		s.qMu.Lock()
		if s.activeRuns[row.ID] != nil {
			s.qMu.Unlock()
			handoffCancel()
			continue
		}
		s.activeRuns[row.ID] = ar
		s.runWG.Add(1)
		s.qMu.Unlock()

		go s.executeQueued(handoffCtx, row, h, ar)
	}

	if len(waitUpdates) > 0 {
		if err := s.updateWaitsBatch(ctx, waitUpdates); err != nil {
			s.log.Warn("failed to update job wait reasons", "count", len(waitUpdates), "error", err)
		}
	}
}

func waitChanged(row store.Job, want *JobWait) bool {
	if want == nil {
		return false
	}
	code := strings.TrimSpace(want.Code)
	detail := truncate(RedactText(strings.TrimSpace(want.Detail)), maxDetailBytes)
	sameID := (row.WaitJobID == nil && want.BlockingJobID == nil) ||
		(row.WaitJobID != nil && want.BlockingJobID != nil && *row.WaitJobID == *want.BlockingJobID)
	return row.WaitCode != code || row.WaitDetail != detail || !sameID
}

func (s *Service) syncWait(ctx context.Context, row store.Job, want *JobWait) {
	if !waitChanged(row, want) {
		return
	}
	if _, err := s.UpdateWait(ctx, row.ID, want); err != nil && !errors.Is(err, ErrNotFound) {
		s.log.Warn("failed to update job wait reason", "job_id", row.ID, "error", err)
	}
}

func (s *Service) executeQueued(handoffCtx context.Context, row store.Job, h ActionHandler, ar *activeRun) {
	skipImmediateDispatch := false
	defer s.runWG.Done()
	defer close(ar.done)
	defer func() {
		s.closeProgress(row.ID)
		s.qMu.Lock()
		delete(s.activeRuns, row.ID)
		s.qMu.Unlock()
		if ar.handoffCancel != nil {
			ar.handoffCancel()
		}
		if skipImmediateDispatch {
			s.scheduleRetry()
		} else {
			s.notifyDispatch()
		}
	}()

	payload, perr := decodePayload(row.PayloadJson)
	if perr != nil {
		skipImmediateDispatch = !s.finishHandoffFailure(row.ID, ar, &ValidationError{
			Code:    "corrupt_job_metadata",
			Message: perr.Error(),
		}, nil)
		return
	}
	jobSnap, snapErr := s.hydrateOne(context.WithoutCancel(handoffCtx), row)
	if snapErr != nil {
		s.recordPersistFailure("handoff_read", row.ID, snapErr)
		skipImmediateDispatch = true
		return
	}
	req := EnqueueRequest{
		JobID:      row.ID,
		Feature:    row.Feature,
		Action:     row.Action,
		Target:     JobTarget{Kind: row.TargetKind, ID: row.TargetID, Label: row.TargetLabel},
		Initiator:  JobInitiator{Kind: JobInitiatorKind(row.InitiatorKind), Name: row.InitiatorName},
		Steps:      decodeStrings(row.StepsJson),
		Links:      JobLinks{FeatureRecordKind: row.FeatureRecordKind, FeatureRecordID: row.FeatureRecordID, FeaturePath: row.FeaturePath, LogUnit: row.LogUnit, LogPath: row.LogPath},
		DedupeKey:  row.DedupeKey,
		ProblemKey: row.ProblemKey,
		Locks:      ar.locks,
		Payload:    payload,
		Items:      itemSpecsFromJobItems(jobSnap.Items),
	}

	var secrets []string
	if h.SecretValues != nil {
		secrets = h.SecretValues(context.WithoutCancel(handoffCtx), req.Target, payload)
	}

	// Recheck live grant, current required scope, handler authorization, and
	// prerequisites immediately before starting.
	startCtx := handoffCtx
	if req.Initiator.Kind == InitiatorStack && req.Initiator.Name != "" {
		startCtx = httpx.WithCallerStack(startCtx, req.Initiator.Name)
	}
	if err := s.checkAuthorization(startCtx, h.RequiredScope, h, true, AuthRequest{
		Op:      AuthOpStart,
		Action:  req.Action,
		Target:  req.Target,
		Payload: payload,
		Job:     &jobSnap,
	}); err != nil {
		skipImmediateDispatch = !s.finishHandoffFailure(row.ID, ar, err, secrets)
		return
	}
	if h.Validate != nil {
		if err := h.Validate(startCtx, req); err != nil {
			skipImmediateDispatch = !s.finishHandoffFailure(row.ID, ar, err, secrets)
			return
		}
	}

	// Recompute dynamic locks immediately before starting so a queued job whose
	// target configuration changed while waiting (for example, a backup moved
	// from destination A to B) cannot execute alongside work holding the new lock.
	if h.Locks != nil {
		freshLocks, lerr := h.Locks(startCtx, req)
		if lerr != nil {
			skipImmediateDispatch = !s.finishHandoffFailure(row.ID, ar, lerr, secrets)
			return
		}
		if !sameLockKeys(ar.locks, freshLocks) {
			locksJSON, eerr := encodeLocks(freshLocks)
			if eerr != nil {
				skipImmediateDispatch = !s.finishHandoffFailure(row.ID, ar, eerr, secrets)
				return
			}
			s.qMu.Lock()
			if ar.canceledInHandoff {
				s.qMu.Unlock()
				skipImmediateDispatch = !s.finishCanceledInHandoff(row.ID, ar)
				return
			}
			if s.bgCtx == nil || s.bgCtx.Err() != nil {
				s.qMu.Unlock()
				return
			}
			_, uerr := s.st.Queries().UpdateJobLocksIfQueued(context.Background(), store.UpdateJobLocksIfQueuedParams{
				LocksJson: locksJSON,
				UpdatedAt: s.now().UnixMilli(),
				ID:        row.ID,
			})
			s.qMu.Unlock()
			if uerr != nil {
				s.recordPersistFailure("update_locks", row.ID, uerr)
				skipImmediateDispatch = true
			}
			return
		}
	}

	// Atomic handoff commit: serialize against Cancel() and daemon shutdown.
	s.qMu.Lock()
	if ar.canceledInHandoff {
		s.qMu.Unlock()
		skipImmediateDispatch = !s.finishCanceledInHandoff(row.ID, ar)
		return
	}
	if s.bgCtx == nil || s.bgCtx.Err() != nil {
		// Daemon is shutting down before execution began: leave the job queued
		// in SQLite so the next startup picks it up.
		s.qMu.Unlock()
		return
	}
	// Recheck scheduled-work hold installed during validation (Finding 11).
	if hold := s.scheduledHoldForLocked(row.ID, JobInitiatorKind(row.InitiatorKind)); hold != nil {
		s.qMu.Unlock()
		s.syncWait(context.WithoutCancel(handoffCtx), row, hold)
		return
	}
	// Recheck active work immediately before starting a WaitForJobs action.
	if ar.waitForJobs {
		for otherID := range s.activeRuns {
			if otherID != row.ID {
				s.qMu.Unlock()
				return
			}
		}
		if s.hasOtherActiveBlockerLocked(context.WithoutCancel(handoffCtx), row.ID) {
			s.qMu.Unlock()
			return
		}
	}
	nowMS := s.now().UnixMilli()
	var started int64
	var err error
	if s.testFault != nil {
		err = s.testFault("start_job")
	}
	if err == nil {
		started, err = s.st.Queries().StartJobIfQueued(context.Background(), store.StartJobIfQueuedParams{
			BootID:    s.bootID,
			StartedAt: &nowMS,
			UpdatedAt: nowMS,
			ID:        row.ID,
		})
	}
	if err != nil {
		s.qMu.Unlock()
		s.recordPersistFailure("start_job", row.ID, err)
		skipImmediateDispatch = true
		return
	}
	if started == 0 {
		// Already canceled or started elsewhere: prevent duplicate dispatch.
		s.qMu.Unlock()
		return
	}
	execCtx, execCancel := context.WithCancel(s.bgCtx)
	ar.starting = false
	ar.cancel = execCancel
	s.qMu.Unlock()
	defer execCancel()

	var runningJob Job
	err = s.injectFault("start_read")
	if err == nil {
		runningJob, err = s.Get(context.Background(), row.ID)
	}
	if err != nil {
		// StartJobIfQueued already committed Running; do not abandon the job or
		// leak its locks on a post-start read failure.
		s.log.Warn("failed to read started job; continuing with in-memory snapshot", "job_id", row.ID, "error", err)
		runningJob = runningSnapshotFromRow(row, s.bootID, nowMS)
	}
	s.publish(runningJob)

	rc := &RunContext{
		svc:     s,
		ar:      ar,
		jobID:   row.ID,
		secrets: secrets,
		Job:     runningJob,
		Payload: payload,
	}
	res := h.Run(execCtx, rc)
	skipImmediateDispatch = !s.finishAfterRun(row.ID, ar, res, secrets)
}

func (s *Service) runAdopted(execCtx context.Context, row store.Job, job Job, payload map[string]any, secrets []string, ar *activeRun, attach func(context.Context, *RunContext) RunResult) {
	skipImmediateDispatch := false
	defer s.runWG.Done()
	defer close(ar.done)
	defer func() {
		s.closeProgress(row.ID)
		if ar.cancel != nil {
			ar.cancel()
		}
		s.qMu.Lock()
		delete(s.activeRuns, row.ID)
		s.qMu.Unlock()
		if skipImmediateDispatch {
			s.scheduleRetry()
		} else {
			s.notifyDispatch()
		}
	}()

	rc := &RunContext{
		svc:     s,
		ar:      ar,
		jobID:   row.ID,
		secrets: secrets,
		Job:     job,
		Payload: payload,
	}
	res := attach(execCtx, rc)
	skipImmediateDispatch = !s.finishAfterRun(row.ID, ar, res, secrets)
}

func (s *Service) finishHandoffFailure(id int64, ar *activeRun, err error, secrets []string) bool {
	s.qMu.Lock()
	canceled := ar.canceledInHandoff
	shuttingDown := s.bgCtx == nil || s.bgCtx.Err() != nil
	s.qMu.Unlock()

	if canceled {
		return s.finishCanceledInHandoff(id, ar)
	}
	if shuttingDown && errors.Is(err, context.Canceled) {
		// Daemon shutdown canceled validation: leave queued for next startup.
		return true
	}

	code, msg := classifyError(err, "prerequisite_failed")
	msg = RedactKnown(msg, secrets...)
	if ferr := s.finishOrQueue(context.Background(), id, FinishRequest{
		State:       StateFailed,
		OutcomeCode: code,
		Error:       &JobError{Code: code, Message: msg},
	}); ferr != nil {
		s.recordPersistFailure("finish_handoff", id, ferr)
		return false
	}
	return true
}

func (s *Service) finishCanceledInHandoff(id int64, ar *activeRun) bool {
	nowMS := s.now().UnixMilli()
	err := s.injectFault("cancel_handoff")
	var n int64
	if err == nil {
		n, err = s.st.Queries().CancelJobIfQueued(context.Background(), store.CancelJobIfQueuedParams{
			ErrorCode:    "canceled",
			ErrorMessage: "Canceled before start.",
			UpdatedAt:    nowMS,
			FinishedAt:   &nowMS,
			ID:           id,
		})
	}
	if err != nil {
		s.qMu.Lock()
		if ar != nil {
			ar.cancelErr = err
		}
		s.pendingFinishes[id] = FinishRequest{
			State:       StateCanceled,
			OutcomeCode: "canceled",
			Error:       &JobError{Code: "canceled", Message: "Canceled before start."},
		}
		s.qMu.Unlock()
		s.recordPersistFailure("cancel_handoff", id, err)
		return false
	}
	if n > 0 {
		if j, gerr := s.Get(context.Background(), id); gerr == nil {
			s.publish(j)
		}
	}
	return true
}

func (s *Service) finishAfterRun(id int64, ar *activeRun, res RunResult, secrets []string) bool {
	s.qMu.Lock()
	ar.cancellable = false
	ar.finished = true
	canceled := ar.cancelRequested
	shuttingDown := s.bgCtx != nil && s.bgCtx.Err() != nil
	s.qMu.Unlock()

	// Daemon shutdown without explicit user cancellation: leave the job Running
	// in SQLite so the next startup's Reconcile decides whether to adopt or mark
	// Interrupted. Never falsely mark it Canceled or Completed on shutdown.
	if shuttingDown && !canceled {
		return true
	}

	// Only report Canceled when the feature explicitly confirms it stopped via
	// RunResult{State: StateCanceled}. A late cancel request must never turn a
	// completed empty result into Canceled.
	state := res.State
	if state == "" {
		if res.Error != "" || res.ErrorCode != "" {
			state = StateFailed
		} else {
			state = StateCompleted
		}
	}
	if !state.IsTerminal() {
		state = StateUnknown
	}

	outcome := res.OutcomeCode
	if outcome == "" {
		outcome = string(state)
	}
	allSecrets := append(append([]string(nil), secrets...), res.Secrets...)
	var jerr *JobError
	if res.Error != "" || res.ErrorCode != "" {
		jerr = &JobError{Code: res.ErrorCode, Message: RedactKnown(res.Error, allSecrets...)}
	} else if state == StateCanceled {
		jerr = &JobError{Code: "canceled", Message: "Canceled by request."}
	}

	req := FinishRequest{
		State:       state,
		Severity:    res.Severity,
		OutcomeCode: outcome,
		Step:        res.Step,
		Progress:    sanitizeProgressForFinish(s.log, id, res.Progress),
		Error:       jerr,
		Links:       res.Links,
		ProblemKey:  res.ProblemKey,
		Record:      res.Record,
	}
	if err := s.finishOrQueue(context.Background(), id, req); err != nil {
		s.recordPersistFailure("finish_job", id, err)
		return false
	}
	return true
}

// Cancel cancels a queued job immediately, or cancels a running job when the
// owning feature marked it safe to stop. Uses the same authorization as the
// underlying action.
func (s *Service) Cancel(ctx context.Context, id int64) (Job, error) {
	row, err := s.st.Queries().GetJob(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	job, err := s.hydrateOne(ctx, row)
	if err != nil {
		return Job{}, err
	}
	payload, err := decodePayload(row.PayloadJson)
	if err != nil {
		return Job{}, err
	}
	h, ok := s.handlerFor(row.Action)
	if err := s.checkAuthorization(ctx, effectiveRequiredScope(h, ok), h, ok, AuthRequest{
		Op:      AuthOpCancel,
		Action:  row.Action,
		Target:  job.Target,
		Payload: payload,
		Job:     &job,
	}); err != nil {
		return Job{}, err
	}
	if job.State.IsTerminal() {
		return Job{}, ErrAlreadyFinished
	}

	for {
		s.qMu.Lock()
		ar := s.activeRuns[id]
		if ar == nil {
			// Not running in memory: try atomic queued cancellation first.
			nowMS := s.now().UnixMilli()
			n, cerr := s.st.Queries().CancelJobIfQueued(ctx, store.CancelJobIfQueuedParams{
				ErrorCode:    "canceled",
				ErrorMessage: "Canceled before start.",
				UpdatedAt:    nowMS,
				FinishedAt:   &nowMS,
				ID:           id,
			})
			s.qMu.Unlock()
			if cerr != nil {
				return Job{}, cerr
			}
			if n > 0 {
				s.qMu.Lock()
				delete(s.pendingFinishes, id)
				s.qMu.Unlock()
				updated, gerr := s.Get(ctx, id)
				if gerr != nil {
					return Job{}, gerr
				}
				s.publish(updated)
				s.notifyDispatch()
				return updated, nil
			}
			// Re-check current DB state (it may have finished or entered running).
			cur, gerr := s.Get(ctx, id)
			if gerr != nil {
				return Job{}, gerr
			}
			if cur.State.IsTerminal() {
				return Job{}, ErrAlreadyFinished
			}
			if cur.State == StateRunning && !cur.CanCancel {
				return Job{}, ErrNotCancellable
			}
			if cur.State == StateRunning {
				// Running without an active in-memory runner (e.g. unattached).
				return Job{}, ErrNotCancellable
			}
			continue
		}

		// Mid-handoff (still validating before Run starts): intercept safely!
		if ar.starting {
			ar.canceledInHandoff = true
			ar.cancelRequested = true
			hCancel := ar.handoffCancel
			done := ar.done
			if hCancel != nil {
				hCancel()
			}
			s.qMu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				return Job{}, ctx.Err()
			}
			s.qMu.Lock()
			cerr := ar.cancelErr
			s.qMu.Unlock()
			if cerr != nil {
				return Job{}, cerr
			}
			return s.Get(ctx, id)
		}

		// Already finished its handler and persisting its terminal state.
		if ar.finished {
			done := ar.done
			s.qMu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				return Job{}, ctx.Err()
			}
			return Job{}, ErrAlreadyFinished
		}

		// Running: only allow cancellation when marked safe.
		if !ar.cancellable {
			s.qMu.Unlock()
			return Job{}, ErrNotCancellable
		}
		ar.cancelRequested = true
		cancelFn := ar.cancel
		done := ar.done
		if cancelFn != nil {
			cancelFn()
		}
		s.qMu.Unlock()

		// Give fast-canceling runs a brief moment to settle so the HTTP/CLI
		// response already reflects the Canceled state when possible.
		t := time.NewTimer(250 * time.Millisecond)
		select {
		case <-done:
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return Job{}, ctx.Err()
		}
		t.Stop()
		return s.Get(ctx, id)
	}
}

// Retry creates a new queued attempt linked to a finished job after rechecking
// authorization, target existence, approvals, and prerequisites.
func (s *Service) Retry(ctx context.Context, id int64) (Job, error) {
	row, err := s.st.Queries().GetJob(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	orig, err := s.hydrateOne(ctx, row)
	if err != nil {
		return Job{}, err
	}
	payload, err := decodePayload(row.PayloadJson)
	if err != nil {
		return Job{}, err
	}
	h, ok := s.handlerFor(row.Action)
	if err := s.checkAuthorization(ctx, effectiveRequiredScope(h, ok), h, ok, AuthRequest{
		Op:      AuthOpRetry,
		Action:  row.Action,
		Target:  orig.Target,
		Payload: payload,
		Job:     &orig,
	}); err != nil {
		return Job{}, err
	}
	if orig.State.IsActive() {
		return Job{}, ErrJobActive
	}
	if !ok || !h.Retryable || !row.Retryable {
		return Job{}, ErrNotRetryable
	}

	storedLocks, err := decodeLocks(row.LocksJson)
	if err != nil {
		return Job{}, err
	}
	// When the handler computes dynamic locks via h.Locks, do not carry stale
	// stored locks into resolveLocks (unless PrepareRetry sets explicit locks).
	initialLocks := storedLocks
	if h.Locks != nil {
		initialLocks = nil
	}
	initiator := initiatorFromContext(ctx)
	req := EnqueueRequest{
		Feature:    row.Feature,
		Action:     row.Action,
		Target:     orig.Target,
		Initiator:  initiator,
		Steps:      decodeStrings(row.StepsJson),
		Links:      JobLinks{FeaturePath: row.FeaturePath, LogUnit: row.LogUnit},
		DedupeKey:  row.DedupeKey,
		ProblemKey: row.ProblemKey,
		Locks:      initialLocks,
		Payload:    payload,
		Items:      itemSpecsForRetry(orig.Items),
	}
	if h.PrepareRetry != nil {
		rebuilt, err := h.PrepareRetry(ctx, orig, req)
		if err != nil {
			return Job{}, err
		}
		if strings.TrimSpace(rebuilt.Feature) == "" {
			rebuilt.Feature = row.Feature
		}
		rebuilt.Action = row.Action
		rebuilt.Initiator = initiator
		req = rebuilt
	}
	if h.Validate != nil {
		if err := h.Validate(ctx, req); err != nil {
			return Job{}, err
		}
	}
	locks, err := resolveLocks(ctx, h, req)
	if err != nil {
		return Job{}, err
	}
	var secrets []string
	if h.SecretValues != nil {
		secrets = h.SecretValues(ctx, req.Target, req.Payload)
	}

	prevID := orig.ID
	created, err := s.Create(ctx, CreateRequest{
		Feature:                 req.Feature,
		Action:                  req.Action,
		Target:                  req.Target,
		Initiator:               initiator,
		RequiredScope:           h.RequiredScope,
		State:                   StateQueued,
		Steps:                   req.Steps,
		Links:                   req.Links,
		RetryOf:                 &prevID,
		Attempt:                 orig.Attempt + 1,
		DedupeKey:               req.DedupeKey,
		ProblemKey:              req.ProblemKey,
		CancellableWhileRunning: h.CancellableWhileRunning,
		Retryable:               h.Retryable,
		ReconcilePolicy:         h.ReconcilePolicy,
		Locks:                   locks,
		Payload:                 req.Payload,
		AllowedPayloadKeys:      h.AllowedPayloadKeys,
		Secrets:                 secrets,
		Items:                   req.Items,
	})
	if err != nil {
		return Job{}, err
	}
	return created, nil
}

func itemSpecsFromJobItems(items []JobItem) []ItemSpec {
	if len(items) == 0 {
		return nil
	}
	out := make([]ItemSpec, len(items))
	for i, it := range items {
		out[i] = ItemSpec{
			Key:               it.Key,
			Label:             it.Label,
			Position:          i,
			State:             it.State,
			Step:              it.Step,
			Wait:              it.Wait,
			Error:             it.Error,
			FeatureRecordKind: it.FeatureRecordKind,
			FeatureRecordID:   it.FeatureRecordID,
			StartedAt:         it.StartedAt,
			FinishedAt:        it.FinishedAt,
		}
	}
	return out
}

func itemSpecsForRetry(items []JobItem) []ItemSpec {
	if len(items) == 0 {
		return nil
	}
	out := make([]ItemSpec, len(items))
	for i, it := range items {
		out[i] = ItemSpec{
			Key:      it.Key,
			Label:    it.Label,
			Position: i,
			State:    ItemQueued,
		}
	}
	return out
}

func effectiveRequiredScope(h ActionHandler, registered bool) httpx.Scope {
	if !registered || h.RequiredScope == "" {
		return httpx.ScopeOperator
	}
	return h.RequiredScope
}

func (s *Service) checkAuthorization(ctx context.Context, required httpx.Scope, h ActionHandler, registered bool, req AuthRequest) error {
	if !registered || required == "" {
		required = httpx.ScopeOperator
	}
	if stack, isStack := httpx.CallerStack(ctx); isStack {
		// Stack callers never satisfy operator-only actions and must hold a
		// live approved grant for the action's current required scope.
		if required == httpx.ScopeOperator {
			return ErrForbidden
		}
		s.qMu.Lock()
		checker := s.stackScopeCheck
		s.qMu.Unlock()
		if checker != nil {
			allowed, err := checker(ctx, stack, required)
			if err != nil {
				return err
			}
			if !allowed {
				return ErrForbidden
			}
		}
	}
	if h.Authorize != nil {
		if err := h.Authorize(ctx, req); err != nil {
			// Do not disclose action names or internal job details in 403
			// responses to stack callers.
			if _, isStack := httpx.CallerStack(ctx); isStack {
				var p *httpx.Problem
				if errors.As(err, &p) && p.Status == http.StatusForbidden {
					return ErrForbidden
				}
				if errors.Is(err, ErrForbidden) {
					return ErrForbidden
				}
			}
			return err
		}
	}
	return nil
}

func initiatorFromContext(ctx context.Context) JobInitiator {
	if stack, ok := httpx.CallerStack(ctx); ok {
		return JobInitiator{Kind: InitiatorStack, Name: stack}
	}
	return JobInitiator{Kind: InitiatorOperator}
}

func resolveLocks(ctx context.Context, h ActionHandler, req EnqueueRequest) ([]Lock, error) {
	var out []Lock
	if h.Locks != nil {
		computed, err := h.Locks(ctx, req)
		if err != nil {
			return nil, err
		}
		out = append(out, computed...)
	}
	out = append(out, req.Locks...)
	return out, nil
}

func sameLockKeys(a, b []Lock) bool {
	ka := sortedLockKeys(a)
	kb := sortedLockKeys(b)
	return slices.Equal(ka, kb)
}

func sortedLockKeys(locks []Lock) []string {
	if len(locks) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(locks))
	out := make([]string, 0, len(locks))
	for _, l := range locks {
		k := strings.TrimSpace(l.Key)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func decodePayload(raw string) (map[string]any, error) {
	if raw == "" || raw == "{}" {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("%w: malformed payload_json: %v", ErrInvalid, err)
	}
	if out == nil {
		return nil, fmt.Errorf("%w: malformed payload_json: null", ErrInvalid)
	}
	return out, nil
}

func jobLabel(row store.Job) string {
	if row.TargetLabel != "" {
		return fmt.Sprintf("%s (%s)", row.Action, row.TargetLabel)
	}
	return fmt.Sprintf("%s #%d", row.Action, row.ID)
}

func classifyError(err error, fallbackCode string) (code, msg string) {
	var ve *ValidationError
	if errors.As(err, &ve) {
		code = ve.Code
		if code == "" {
			code = fallbackCode
		}
		return code, ve.Error()
	}
	var p *httpx.Problem
	if errors.As(err, &p) {
		code = p.Code
		if code == "" {
			code = fallbackCode
		}
		if p.Detail != "" {
			return code, p.Detail
		}
		return code, p.Title
	}
	if errors.Is(err, ErrForbidden) {
		return "forbidden", err.Error()
	}
	return fallbackCode, err.Error()
}

package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
	OutcomeCode string
	Step        *string
	Progress    *JobProgress
	ErrorCode   string
	Error       string
	Links       *JobLinks
	ProblemKey  *string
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
	Job     Job
	Payload map[string]any
}

// SetStep updates the job's current step.
func (rc *RunContext) SetStep(ctx context.Context, step string) error {
	j, err := rc.svc.UpdateProgress(ctx, rc.Job.ID, ProgressUpdate{Step: &step})
	if err == nil {
		rc.Job = j
	}
	return err
}

// SetProgress updates the job's measured progress.
func (rc *RunContext) SetProgress(ctx context.Context, p *JobProgress) error {
	upd := ProgressUpdate{Progress: p}
	if p == nil {
		upd.ClearProgress = true
	}
	j, err := rc.svc.UpdateProgress(ctx, rc.Job.ID, upd)
	if err == nil {
		rc.Job = j
	}
	return err
}

// SetLinks attaches or updates feature record and safe log links.
func (rc *RunContext) SetLinks(ctx context.Context, links JobLinks) error {
	j, err := rc.svc.UpdateProgress(ctx, rc.Job.ID, ProgressUpdate{Links: &links})
	if err == nil {
		rc.Job = j
	}
	return err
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

// UpsertItems updates grouped item states for this job.
func (rc *RunContext) UpsertItems(ctx context.Context, items []ItemSpec) error {
	j, err := rc.svc.UpsertItems(ctx, rc.Job.ID, items)
	if err == nil {
		rc.Job = j
	}
	return err
}

// SetCancellable updates whether this running job can currently be canceled
// safely (for example, turning off cancellation once a disk wipe or final swap
// point is reached).
func (rc *RunContext) SetCancellable(ctx context.Context, ok bool) error {
	rc.svc.qMu.Lock()
	if rc.ar != nil {
		rc.ar.cancellable = ok
	}
	rc.svc.qMu.Unlock()
	j, err := rc.svc.UpdateProgress(ctx, rc.Job.ID, ProgressUpdate{CancellableWhileRunning: &ok})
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

	// Authorize checks whether the caller in ctx may enqueue, start, cancel, or
	// retry this job. Called in addition to RequiredScope enforcement.
	Authorize func(ctx context.Context, req AuthRequest) error
	// Validate checks target existence, approvals, and prerequisites. Called on
	// Enqueue, immediately before starting a queued job, and on Retry.
	Validate func(ctx context.Context, req EnqueueRequest) error
	// Locks computes the resource locks required by this job. Disjoint lock sets
	// run in parallel; intersecting lock sets serialize in FIFO request order.
	Locks func(ctx context.Context, req EnqueueRequest) ([]Lock, error)
	// Run executes the job after Validate succeeds and all Locks are acquired.
	Run func(ctx context.Context, rc *RunContext) RunResult
	// Reconcile inspects a job that was StateRunning when the daemon stopped or
	// rebooted, before any queued work is dispatched. Must never blindly replay
	// a write. When nil, interrupted running jobs are marked StateInterrupted.
	Reconcile func(ctx context.Context, job Job, payload map[string]any, rebooted bool) ReconcileDecision
}

type activeRun struct {
	jobID             int64
	label             string
	locks             []Lock
	starting          bool
	cancellable       bool
	cancelRequested   bool
	canceledInHandoff bool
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

// ReleaseScheduledHold releases any scheduled-job hold and wakes the queue.
func (s *Service) ReleaseScheduledHold() {
	s.qMu.Lock()
	s.holdSched = nil
	s.qMu.Unlock()
	s.notifyDispatch()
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
	if err := s.checkAuthorization(ctx, h.RequiredScope, h, AuthRequest{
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
		Items:                   req.Items,
	})
	if err != nil {
		return Job{}, err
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
		s.qMu.Lock()
		s.started = false
		s.bgCtx = nil
		s.qMu.Unlock()
	}()

	if err := s.reconcileOnStart(ctx); err != nil {
		return err
	}
	s.dispatchPass(ctx)

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.dispatchCh:
			s.dispatchPass(ctx)
		}
	}
}

// reconcileOnStart inspects every job that was StateRunning before this daemon
// started, BEFORE any queued job is dispatched.
func (s *Service) reconcileOnStart(ctx context.Context) error {
	rows, err := s.st.Queries().ListActiveJobs(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if JobState(row.State) != StateRunning {
			continue
		}
		if err := s.reconcileRunningRow(ctx, row); err != nil {
			s.log.Warn("job reconciliation failed", "job_id", row.ID, "action", row.Action, "error", err)
		}
	}
	return nil
}

func (s *Service) reconcileRunningRow(ctx context.Context, row store.Job) error {
	rebooted := row.BootID != "" && s.bootID != "" && row.BootID != s.bootID
	interruptMsg := "Interrupted by daemon restart."
	if rebooted {
		interruptMsg = "Interrupted by host reboot."
	}

	h, ok := s.handlerFor(row.Action)
	if !ok || h.Reconcile == nil {
		_, err := s.Finish(ctx, row.ID, FinishRequest{
			State:       StateInterrupted,
			OutcomeCode: "interrupted",
			Error:       &JobError{Code: "interrupted", Message: interruptMsg},
		})
		return err
	}

	job, err := s.hydrateOne(ctx, row)
	if err != nil {
		return err
	}
	payload := decodePayload(row.PayloadJson)
	decision := h.Reconcile(ctx, job, payload, rebooted)

	switch decision.Action {
	case ReconcileActionAdopt:
		if decision.Attach == nil {
			_, err := s.Finish(ctx, row.ID, FinishRequest{
				State:       StateInterrupted,
				OutcomeCode: "interrupted",
				Error:       &JobError{Code: "interrupted", Message: interruptMsg},
			})
			return err
		}
		locks := decodeLocks(row.LocksJson)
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

		go s.runAdopted(execCtx, row, job, payload, ar, decision.Attach)
		return nil

	case ReconcileActionFinish:
		st := decision.Result.State
		if !st.IsTerminal() {
			st = StateUnknown
		}
		var jerr *JobError
		if decision.Result.Error != "" || decision.Result.ErrorCode != "" {
			jerr = &JobError{Code: decision.Result.ErrorCode, Message: decision.Result.Error}
		}
		_, err := s.Finish(ctx, row.ID, FinishRequest{
			State:       st,
			OutcomeCode: decision.Result.OutcomeCode,
			Step:        decision.Result.Step,
			Progress:    decision.Result.Progress,
			Error:       jerr,
			Links:       decision.Result.Links,
			ProblemKey:  decision.Result.ProblemKey,
		})
		return err

	case ReconcileActionRequeue:
		// Safety invariant: only jobs explicitly marked ReconcileRequeueSafe
		// may ever re-enter the queue after being interrupted mid-run.
		if ReconcilePolicy(row.ReconcilePolicy) != ReconcileRequeueSafe {
			_, err := s.Finish(ctx, row.ID, FinishRequest{
				State:       StateInterrupted,
				OutcomeCode: "interrupted",
				Error: &JobError{
					Code:    "interrupted",
					Message: interruptMsg + " Automatic replay is disabled for this action.",
				},
			})
			return err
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
		_, err := s.Finish(ctx, row.ID, FinishRequest{
			State:       StateInterrupted,
			OutcomeCode: "interrupted",
			Error:       &JobError{Code: code, Message: msg},
		})
		return err
	}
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
	rows, err := s.st.Queries().ListActiveJobs(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("queue could not list active jobs", "error", err)
		}
		return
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
	holdSched := s.holdSched
	s.qMu.Unlock()

	// Also respect locks of any DB-running rows not tracked in activeRuns.
	for _, row := range rows {
		if JobState(row.State) != StateRunning {
			continue
		}
		for _, l := range decodeLocks(row.LocksJson) {
			if l.Key != "" {
				if _, exists := claimed[l.Key]; !exists {
					claimed[l.Key] = lockClaim{jobID: row.ID, label: jobLabel(row)}
				}
			}
		}
	}

	for _, row := range rows {
		if JobState(row.State) != StateQueued {
			continue
		}
		// Skip if already in handoff.
		s.qMu.Lock()
		_, inFlight := s.activeRuns[row.ID]
		s.qMu.Unlock()
		if inFlight {
			continue
		}

		locks := decodeLocks(row.LocksJson)

		// Check scheduled-work hold (used by power actions and deferred updates).
		if holdSched != nil && JobInitiatorKind(row.InitiatorKind) == InitiatorSchedule {
			s.syncWait(ctx, row, holdSched)
			// Reserve this job's locks in FIFO order so later conflicting work
			// does not jump ahead of it.
			for _, l := range locks {
				if l.Key != "" {
					if _, exists := claimed[l.Key]; !exists {
						claimed[l.Key] = lockClaim{jobID: row.ID, label: jobLabel(row)}
					}
				}
			}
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
			s.syncWait(ctx, row, &JobWait{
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

		h, ok := s.handlerFor(row.Action)
		if !ok || h.Run == nil {
			// Unregistered action: leave waiting if daemon is still registering,
			// with an explicit wait reason.
			s.syncWait(ctx, row, &JobWait{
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
}

func (s *Service) syncWait(ctx context.Context, row store.Job, want *JobWait) {
	if want == nil {
		return
	}
	sameID := (row.WaitJobID == nil && want.BlockingJobID == nil) ||
		(row.WaitJobID != nil && want.BlockingJobID != nil && *row.WaitJobID == *want.BlockingJobID)
	if row.WaitCode == want.Code && row.WaitDetail == want.Detail && sameID {
		return
	}
	if _, err := s.UpdateWait(ctx, row.ID, want); err != nil && !errors.Is(err, ErrNotFound) {
		s.log.Warn("failed to update job wait reason", "job_id", row.ID, "error", err)
	}
}

func (s *Service) executeQueued(handoffCtx context.Context, row store.Job, h ActionHandler, ar *activeRun) {
	defer s.runWG.Done()
	defer close(ar.done)
	defer func() {
		s.qMu.Lock()
		delete(s.activeRuns, row.ID)
		s.qMu.Unlock()
		if ar.handoffCancel != nil {
			ar.handoffCancel()
		}
		s.notifyDispatch()
	}()

	payload := decodePayload(row.PayloadJson)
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
	}

	// Recheck authorization (using recorded initiator identity) and prerequisites
	// immediately before starting!
	startCtx := handoffCtx
	if req.Initiator.Kind == InitiatorStack && req.Initiator.Name != "" {
		startCtx = httpx.WithCallerStack(startCtx, req.Initiator.Name)
	}
	if h.Authorize != nil {
		jobSnap, _ := s.hydrateOne(context.WithoutCancel(startCtx), row)
		if err := h.Authorize(startCtx, AuthRequest{
			Op:      AuthOpStart,
			Action:  req.Action,
			Target:  req.Target,
			Payload: payload,
			Job:     &jobSnap,
		}); err != nil {
			s.finishHandoffFailure(row.ID, ar, err)
			return
		}
	}
	if h.Validate != nil {
		if err := h.Validate(startCtx, req); err != nil {
			s.finishHandoffFailure(row.ID, ar, err)
			return
		}
	}

	// Atomic handoff commit: serialize against Cancel() and daemon shutdown.
	s.qMu.Lock()
	if ar.canceledInHandoff {
		s.qMu.Unlock()
		s.finishCanceledInHandoff(row.ID)
		return
	}
	if s.bgCtx == nil || s.bgCtx.Err() != nil {
		// Daemon is shutting down before execution began: leave the job queued
		// in SQLite so the next startup picks it up.
		s.qMu.Unlock()
		return
	}
	nowMS := s.now().UnixMilli()
	started, err := s.st.Queries().StartJobIfQueued(context.Background(), store.StartJobIfQueuedParams{
		BootID:    s.bootID,
		StartedAt: &nowMS,
		UpdatedAt: nowMS,
		ID:        row.ID,
	})
	if err != nil {
		s.qMu.Unlock()
		s.log.Warn("failed to transition queued job to running", "job_id", row.ID, "error", err)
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

	runningJob, err := s.Get(context.Background(), row.ID)
	if err != nil {
		return
	}
	s.publish(runningJob)

	rc := &RunContext{
		svc:     s,
		ar:      ar,
		Job:     runningJob,
		Payload: payload,
	}
	res := h.Run(execCtx, rc)
	s.finishAfterRun(row.ID, ar, res)
}

func (s *Service) runAdopted(execCtx context.Context, row store.Job, job Job, payload map[string]any, ar *activeRun, attach func(context.Context, *RunContext) RunResult) {
	defer s.runWG.Done()
	defer close(ar.done)
	defer func() {
		if ar.cancel != nil {
			ar.cancel()
		}
		s.qMu.Lock()
		delete(s.activeRuns, row.ID)
		s.qMu.Unlock()
		s.notifyDispatch()
	}()

	rc := &RunContext{
		svc:     s,
		ar:      ar,
		Job:     job,
		Payload: payload,
	}
	res := attach(execCtx, rc)
	s.finishAfterRun(row.ID, ar, res)
}

func (s *Service) finishHandoffFailure(id int64, ar *activeRun, err error) {
	s.qMu.Lock()
	canceled := ar.canceledInHandoff
	shuttingDown := s.bgCtx == nil || s.bgCtx.Err() != nil
	s.qMu.Unlock()

	if canceled {
		s.finishCanceledInHandoff(id)
		return
	}
	if shuttingDown && errors.Is(err, context.Canceled) {
		// Daemon shutdown canceled validation: leave queued for next startup.
		return
	}

	code, msg := classifyError(err, "prerequisite_failed")
	if _, ferr := s.Finish(context.Background(), id, FinishRequest{
		State:       StateFailed,
		OutcomeCode: code,
		Error:       &JobError{Code: code, Message: msg},
	}); ferr != nil && !errors.Is(ferr, ErrAlreadyFinished) {
		s.log.Warn("failed to record handoff validation failure", "job_id", id, "error", ferr)
	}
}

func (s *Service) finishCanceledInHandoff(id int64) {
	nowMS := s.now().UnixMilli()
	n, err := s.st.Queries().CancelJobIfQueued(context.Background(), store.CancelJobIfQueuedParams{
		ErrorCode:    "canceled",
		ErrorMessage: "Canceled before start.",
		UpdatedAt:    nowMS,
		FinishedAt:   &nowMS,
		ID:           id,
	})
	if err != nil {
		s.log.Warn("failed to cancel job during handoff", "job_id", id, "error", err)
		return
	}
	if n > 0 {
		if j, gerr := s.Get(context.Background(), id); gerr == nil {
			s.publish(j)
		}
	}
}

func (s *Service) finishAfterRun(id int64, ar *activeRun, res RunResult) {
	s.qMu.Lock()
	canceled := ar.cancelRequested
	shuttingDown := s.bgCtx != nil && s.bgCtx.Err() != nil
	s.qMu.Unlock()

	// Daemon shutdown without explicit user cancellation: leave the job Running
	// in SQLite so the next startup's Reconcile decides whether to adopt or mark
	// Interrupted. Never falsely mark it Canceled or Completed on shutdown.
	if shuttingDown && !canceled {
		return
	}

	state := res.State
	if state == "" {
		switch {
		case canceled:
			state = StateCanceled
		case res.Error != "" || res.ErrorCode != "":
			state = StateFailed
		default:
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
	var jerr *JobError
	if res.Error != "" || res.ErrorCode != "" {
		jerr = &JobError{Code: res.ErrorCode, Message: res.Error}
	} else if state == StateCanceled {
		jerr = &JobError{Code: "canceled", Message: "Canceled by request."}
	}

	if _, err := s.Finish(context.Background(), id, FinishRequest{
		State:       state,
		OutcomeCode: outcome,
		Step:        res.Step,
		Progress:    res.Progress,
		Error:       jerr,
		Links:       res.Links,
		ProblemKey:  res.ProblemKey,
	}); err != nil && !errors.Is(err, ErrAlreadyFinished) {
		s.log.Warn("failed to finish job", "job_id", id, "error", err)
	}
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
	h, _ := s.handlerFor(row.Action)
	if err := s.checkAuthorization(ctx, httpx.Scope(row.RequiredScope), h, AuthRequest{
		Op:      AuthOpCancel,
		Action:  row.Action,
		Target:  job.Target,
		Payload: decodePayload(row.PayloadJson),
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
			s.qMu.Unlock()
			if hCancel != nil {
				hCancel()
			}
			select {
			case <-done:
			case <-ctx.Done():
				return Job{}, ctx.Err()
			}
			return s.Get(ctx, id)
		}

		// Running: only allow cancellation when marked safe.
		if !ar.cancellable {
			s.qMu.Unlock()
			return Job{}, ErrNotCancellable
		}
		ar.cancelRequested = true
		cancelFn := ar.cancel
		done := ar.done
		s.qMu.Unlock()

		if cancelFn != nil {
			cancelFn()
		}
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
	if orig.State.IsActive() {
		return Job{}, ErrJobActive
	}
	h, ok := s.handlerFor(row.Action)
	if err := s.checkAuthorization(ctx, httpx.Scope(row.RequiredScope), h, AuthRequest{
		Op:      AuthOpRetry,
		Action:  row.Action,
		Target:  orig.Target,
		Payload: decodePayload(row.PayloadJson),
		Job:     &orig,
	}); err != nil {
		return Job{}, err
	}
	if !row.Retryable || !ok {
		return Job{}, ErrNotRetryable
	}

	payload := decodePayload(row.PayloadJson)
	initiator := initiatorFromContext(ctx)
	req := EnqueueRequest{
		Feature:    row.Feature,
		Action:     row.Action,
		Target:     orig.Target,
		Initiator:  initiator,
		Steps:      decodeStrings(row.StepsJson),
		Links:      JobLinks{FeaturePath: row.FeaturePath, LogUnit: row.LogUnit},
		ProblemKey: row.ProblemKey,
		Locks:      decodeLocks(row.LocksJson),
		Payload:    payload,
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
		ProblemKey:              req.ProblemKey,
		CancellableWhileRunning: h.CancellableWhileRunning,
		Retryable:               h.Retryable,
		ReconcilePolicy:         h.ReconcilePolicy,
		Locks:                   locks,
		Payload:                 payload,
	})
	if err != nil {
		return Job{}, err
	}
	s.notifyDispatch()
	return created, nil
}

func (s *Service) checkAuthorization(ctx context.Context, required httpx.Scope, h ActionHandler, req AuthRequest) error {
	if required == "" {
		required = httpx.ScopeOperator
	}
	if stack, isStack := httpx.CallerStack(ctx); isStack {
		// Stack callers never satisfy operator-only actions.
		if required == httpx.ScopeOperator {
			return fmt.Errorf("%w: stack %q is not allowed to %s %s", ErrForbidden, stack, req.Op, req.Action)
		}
	}
	if h.Authorize != nil {
		return h.Authorize(ctx, req)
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

func decodePayload(raw string) map[string]any {
	if raw == "" || raw == "{}" {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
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

package stacks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
)

// Job actions registered by the stacks feature.
const (
	JobActionInstall  = "stack.install"
	JobActionUpdate   = "stack.update"
	JobActionRollback = "stack.rollback"
)

// UseJobs connects the stacks service to the durable Jobs queue and registers
// its action handlers (install, update, rollback). Ordinary single-stack start,
// stop, restart, freeze, thaw, remove, fetch, and health monitoring stay out of
// Jobs.
func (s *Service) UseJobs(j *jobs.Service) {
	s.mu.Lock()
	s.jobs = j
	s.mu.Unlock()
	if j == nil {
		return
	}
	s.registerJobHandlers(j)
}

func (s *Service) jobsService() *jobs.Service {
	s.mu.Lock()
	j := s.jobs
	s.mu.Unlock()
	return j
}

func (s *Service) registerJobHandlers(j *jobs.Service) {
	lockFor := func(name string) []jobs.Lock {
		return []jobs.Lock{{
			Key:        "stack:" + name,
			WaitCode:   "stack_busy",
			WaitDetail: fmt.Sprintf("Waiting for another operation on stack %s.", name),
		}}
	}

	// A retry inherits the previous attempt's links, which can still
	// point to the container unit until the new attempt finishes.
	prepareRetry := func(_ context.Context, _ jobs.Job, req jobs.EnqueueRequest) (jobs.EnqueueRequest, error) {
		req.Links.LogUnit = EventLogID(payloadString(req.Payload, "stack", req.Target.ID))
		return req, nil
	}

	// stack.install: first start that builds the stack (Generation == 0).
	// Same ScopeControl authorization as POST /stacks/{name}/start.
	j.RegisterAction(JobActionInstall, jobs.ActionHandler{
		Feature:                 "stacks",
		RequiredScope:           httpx.ScopeControl,
		ReconcilePolicy:         jobs.ReconcileInterrupt,
		CancellableWhileRunning: true,
		Retryable:               true,
		PrepareRetry:            prepareRetry,
		DefaultSteps:            []string{string(StackStepFetch), string(StackStepBuild), string(StackStepStart), string(StackStepHealth)},
		AllowedPayloadKeys:      []string{"stack"},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			name := payloadString(req.Payload, "stack", req.Target.ID)
			if name == "" {
				return &jobs.ValidationError{Code: "invalid_stack", Message: "stack name is required", Status: 400}
			}
			r, err := s.row(ctx, name)
			if err != nil {
				return err
			}
			if r.Generation != 0 {
				return httpx.Conflict("already_installed", "stack %q is already installed", name)
			}
			return s.startCheck(ctx, name)(r)
		},
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			name := payloadString(req.Payload, "stack", req.Target.ID)
			return lockFor(name), nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			name := payloadString(rc.Payload, "stack", rc.Job.Target.ID)
			return s.runStackJob(ctx, rc, name, opStart, false, 0)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			name := payloadString(payload, "stack", job.Target.ID)
			return s.reconcileStackJob(ctx, job, name, rebooted)
		},
	})

	// stack.update: manual and scheduled quiet updates.
	// Same ScopeOperator authorization as POST /stacks/{name}/update.
	j.RegisterAction(JobActionUpdate, jobs.ActionHandler{
		Feature:                 "stacks",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileInterrupt,
		CancellableWhileRunning: true,
		Retryable:               true,
		PrepareRetry:            prepareRetry,
		DefaultSteps:            []string{string(StackStepFetch), string(StackStepBuild), string(StackStepSwitch), string(StackStepHealth)},
		AllowedPayloadKeys:      []string{"stack", "quiet"},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			name := payloadString(req.Payload, "stack", req.Target.ID)
			if name == "" {
				return &jobs.ValidationError{Code: "invalid_stack", Message: "stack name is required", Status: 400}
			}
			r, err := s.row(ctx, name)
			if err != nil {
				return err
			}
			return s.updateCheck(ctx, name)(r)
		},
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			name := payloadString(req.Payload, "stack", req.Target.ID)
			return lockFor(name), nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			name := payloadString(rc.Payload, "stack", rc.Job.Target.ID)
			quiet := payloadBool(rc.Payload, "quiet")
			return s.runStackJob(ctx, rc, name, opUpdate, quiet, 0)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			name := payloadString(payload, "stack", job.Target.ID)
			return s.reconcileStackJob(ctx, job, name, rebooted)
		},
	})

	// stack.rollback: rollback to a target or previous generation.
	// Same ScopeOperator authorization as POST /stacks/{name}/rollback.
	j.RegisterAction(JobActionRollback, jobs.ActionHandler{
		Feature:                 "stacks",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileInterrupt,
		CancellableWhileRunning: false,
		Retryable:               true,
		PrepareRetry:            prepareRetry,
		DefaultSteps:            []string{string(StackStepSwitch), string(StackStepHealth)},
		AllowedPayloadKeys:      []string{"stack", "generation"},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			name := payloadString(req.Payload, "stack", req.Target.ID)
			if name == "" {
				return &jobs.ValidationError{Code: "invalid_stack", Message: "stack name is required", Status: 400}
			}
			r, err := s.row(ctx, name)
			if err != nil {
				return err
			}
			to := payloadInt64(req.Payload, "generation")
			return s.rollbackCheck(ctx, name, to)(r)
		},
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			name := payloadString(req.Payload, "stack", req.Target.ID)
			return lockFor(name), nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			name := payloadString(rc.Payload, "stack", rc.Job.Target.ID)
			to := payloadInt64(rc.Payload, "generation")
			return s.runStackJob(ctx, rc, name, opRollback, false, to)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			name := payloadString(payload, "stack", job.Target.ID)
			return s.reconcileStackJob(ctx, job, name, rebooted)
		},
	})

	s.registerBootJobHandler(j)
	s.registerBulkJobHandlers(j)
}

func (s *Service) enqueueStackJob(ctx context.Context, action, name string, quiet bool, to int64, initiator jobs.JobInitiator) (Stack, jobs.Job, error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, jobs.Job{}, err
	}
	payload := map[string]any{"stack": name}
	switch action {
	case JobActionUpdate:
		if quiet {
			payload["quiet"] = true
		}
	case JobActionRollback:
		if to != 0 {
			payload["generation"] = to
		}
	}
	req := jobs.EnqueueRequest{
		Feature:   "stacks",
		Action:    action,
		Target:    jobs.JobTarget{Kind: "stack", ID: name, Label: title(r)},
		Initiator: initiator,
		Links: jobs.JobLinks{
			FeaturePath: "/stacks/" + name,
			LogUnit:     EventLogID(name),
		},
		DedupeKey:  action + ":" + name,
		ProblemKey: problemKey(name),
		Payload:    payload,
	}
	j := s.jobsService()
	job, err := j.Enqueue(ctx, req)
	if err != nil {
		if errors.Is(err, jobs.ErrDuplicateActive) {
			return Stack{}, jobs.Job{}, httpx.Conflict("busy", "stack %q already has an active %s job", name, action)
		}
		return Stack{}, jobs.Job{}, err
	}
	s.waitJobActiveOrQueued(ctx, j, job.ID, name)
	st, gerr := s.Get(ctx, name)
	return st, job, gerr
}

// waitJobActiveOrQueued gives an uncontended queued job a brief moment to
// claim s.ops[name] so synchronous callers like `homelab stacks update` observe
// Stack.Operation immediately, while contended jobs return without blocking.
func (s *Service) waitJobActiveOrQueued(ctx context.Context, j *jobs.Service, jobID int64, name string) {
	if s.hasJobOp(name, jobID) {
		return
	}
	cur, ch, cancel, err := j.SubscribeJob(ctx, jobID)
	if err != nil {
		return
	}
	defer cancel()
	check := func(jb jobs.Job) bool {
		if s.hasJobOp(name, jobID) {
			return true
		}
		if jb.State.IsTerminal() {
			return true
		}
		if jb.State == jobs.StateQueued && jb.Wait != nil && jb.Wait.Code != "" {
			return true
		}
		return false
	}
	if check(cur) {
		return
	}
	deadline := time.NewTimer(250 * time.Millisecond)
	defer deadline.Stop()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-poll.C:
			if s.hasJobOp(name, jobID) {
				return
			}
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Job.ID == jobID && check(ev.Job) {
				return
			}
		}
	}
}

func (s *Service) hasJobOp(name string, jobID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.ops[name]
	return o != nil && o.jobID == jobID
}

// acquireOpForJob claims the stack's operation slot, waiting briefly if a
// monitor health check or previous non-job operation is finishing.
func (s *Service) acquireOpForJob(ctx context.Context, name, kind string) (*operation, error) {
	for {
		o, err := s.begin(name, kind)
		if err == nil {
			return o, nil
		}
		if !problemIs(err, "busy") {
			return nil, err
		}
		if werr := s.waitOp(ctx, name); werr != nil {
			return nil, werr
		}
	}
}

func (s *Service) runStackJob(ctx context.Context, rc *jobs.RunContext, name, kind string, quiet bool, to int64) jobs.RunResult {
	o, err := s.acquireOpForJob(ctx, name, kind)
	if err != nil {
		if ctx.Err() != nil && !rc.CancelRequested() {
			return jobs.RunResult{}
		}
		if s.hostStopping() {
			return jobs.RunResult{State: jobs.StateInterrupted, OutcomeCode: "interrupted", ErrorCode: "interrupted", Error: "Interrupted by host shutdown."}
		}
		if ctx.Err() != nil {
			return jobs.RunResult{State: jobs.StateCanceled, OutcomeCode: "canceled"}
		}
		code, msg := stackErrorCode(err)
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: code, ErrorCode: code, Error: msg}
	}

	pushProgress := func(steps []StackStep, step StackStep, build *StackBuildProgress, _ bool) {
		strSteps := make([]string, len(steps))
		for i, st := range steps {
			strSteps[i] = string(st)
		}
		stepStr := string(step)

		var prog *jobs.JobProgress
		if build != nil && (build.ToBuild > 0 || build.Built > 0) {
			var total *int64
			if build.ToBuild > 0 {
				t := int64(build.ToBuild)
				total = &t
			}
			prog = &jobs.JobProgress{
				Kind:    jobs.ProgressItems,
				Current: int64(build.Built),
				Total:   total,
			}
		} else if len(strSteps) > 0 {
			idx := slices.Index(strSteps, stepStr)
			if idx >= 0 {
				t := int64(len(strSteps))
				prog = &jobs.JobProgress{
					Kind:    jobs.ProgressSteps,
					Current: int64(idx + 1),
					Total:   &t,
				}
			}
		}

		upd := jobs.ProgressUpdate{Progress: prog}
		if stepStr != "" {
			upd.Step = &stepStr
		}
		if len(strSteps) > 0 {
			upd.Steps = strSteps
		}
		rc.ReportProgress(upd)
	}

	s.mu.Lock()
	o.jobID = rc.Job.ID
	o.quiet = quiet
	o.onAttempt = func(attemptID int64) {
		_ = rc.BindFeatureRecord(context.Background(), "stack_update", strconv.FormatInt(attemptID, 10))
	}
	o.beforeCommit = func(cctx context.Context) error {
		return rc.SetCancellable(context.Background(), false)
	}
	o.onProgress = pushProgress
	s.mu.Unlock()

	var runErr error
	switch kind {
	case opStart:
		runErr = s.start(ctx, o, name)
	case opUpdate:
		runErr = s.update(ctx, o, name)
	case opRollback:
		runErr = s.rollback(ctx, o, name, to)
	}

	// On daemon shutdown, leave the stack_updates row running and op_kind in
	// place so StartWanted and Jobs reconcile on the next startup.
	if ctx.Err() != nil && !rc.CancelRequested() {
		s.finish(name, o, runErr)
		return jobs.RunResult{}
	}

	s.finish(name, o, runErr)

	s.mu.Lock()
	resKind := o.result
	attemptID := o.attempt
	finalStep := string(o.step)
	finalSteps := slices.Clone(o.steps)
	s.mu.Unlock()

	links := &jobs.JobLinks{
		FeaturePath: "/stacks/" + name,
		LogUnit:     EventLogID(name),
	}
	if attemptID != 0 {
		links.FeatureRecordKind = "stack_update"
		links.FeatureRecordID = strconv.FormatInt(attemptID, 10)
	}

	var finalProg *jobs.JobProgress
	if len(finalSteps) > 0 {
		t := int64(len(finalSteps))
		cur := int64(len(finalSteps))
		if runErr != nil {
			if idx := slices.Index(finalSteps, StackStep(finalStep)); idx >= 0 {
				cur = int64(idx + 1)
			}
		}
		finalProg = &jobs.JobProgress{Kind: jobs.ProgressSteps, Current: cur, Total: &t}
	}

	var stepPtr *string
	if finalStep != "" {
		stepPtr = &finalStep
	}

	if runErr == nil {
		return jobs.RunResult{
			State:       jobs.StateCompleted,
			OutcomeCode: resultHealthy,
			Step:        stepPtr,
			Progress:    finalProg,
			Links:       links,
		}
	}
	if errors.Is(runErr, jobs.ErrCancelRequested) || (ctx.Err() != nil && resKind != resultRolledBack) {
		return jobs.RunResult{
			State:       jobs.StateCanceled,
			OutcomeCode: "canceled",
			Step:        stepPtr,
			Progress:    finalProg,
			ErrorCode:   "canceled",
			Error:       "Canceled before switching generation.",
			Links:       links,
		}
	}
	if resKind == resultRolledBack {
		return jobs.RunResult{
			State:       jobs.StateRolledBack,
			OutcomeCode: resultRolledBack,
			Step:        stepPtr,
			Progress:    finalProg,
			ErrorCode:   resultRolledBack,
			Error:       runErr.Error(),
			Links:       links,
		}
	}
	if resKind == resultBuildFailed {
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: resultBuildFailed,
			Step:        stepPtr,
			Progress:    finalProg,
			ErrorCode:   resultBuildFailed,
			Error:       runErr.Error(),
			Links:       links,
		}
	}
	if s.hostStopping() {
		return jobs.RunResult{
			State:       jobs.StateInterrupted,
			OutcomeCode: "interrupted",
			Step:        stepPtr,
			Progress:    finalProg,
			ErrorCode:   "interrupted",
			Error:       "Interrupted by host shutdown.",
			Links:       links,
		}
	}
	code, msg := stackErrorCode(runErr)
	return jobs.RunResult{
		State:       jobs.StateFailed,
		OutcomeCode: code,
		Step:        stepPtr,
		Progress:    finalProg,
		ErrorCode:   code,
		Error:       msg,
		Links:       links,
	}
}

// reconcileStackJob inspects the stack_updates feature record and any operation
// StartWanted resumed during startup recovery. Never replays a build or switch.
func (s *Service) reconcileStackJob(ctx context.Context, job jobs.Job, name string, rebooted bool) jobs.ReconcileDecision {
	// 1. Check the linked stack_updates record if it already reached a final outcome.
	if job.Links.FeatureRecordKind == "stack_update" && job.Links.FeatureRecordID != "" {
		if id, err := strconv.ParseInt(job.Links.FeatureRecordID, 10, 64); err == nil && id > 0 {
			if rec, err := s.st.Queries().GetStackUpdate(ctx, id); err == nil {
				switch rec.Result {
				case resultHealthy:
					return jobs.ReconcileDecision{
						Action: jobs.ReconcileActionFinish,
						Result: jobs.RunResult{
							State:       jobs.StateCompleted,
							OutcomeCode: resultHealthy,
						},
					}
				case resultRolledBack:
					return jobs.ReconcileDecision{
						Action: jobs.ReconcileActionFinish,
						Result: jobs.RunResult{
							State:       jobs.StateRolledBack,
							OutcomeCode: resultRolledBack,
							ErrorCode:   resultRolledBack,
							Error:       rec.Reason,
						},
					}
				case resultBuildFailed:
					return jobs.ReconcileDecision{
						Action: jobs.ReconcileActionFinish,
						Result: jobs.RunResult{
							State:       jobs.StateFailed,
							OutcomeCode: resultBuildFailed,
							ErrorCode:   resultBuildFailed,
							Error:       rec.Reason,
						},
					}
				case resultFailed:
					return jobs.ReconcileDecision{
						Action: jobs.ReconcileActionFinish,
						Result: jobs.RunResult{
							State:       jobs.StateFailed,
							OutcomeCode: resultFailed,
							ErrorCode:   resultFailed,
							Error:       rec.Reason,
						},
					}
				}
			}
		}
	}

	// 2. Check whether StartWanted resumed an in-flight activation for this stack.
	s.mu.Lock()
	o := s.ops[name]
	var resumed bool
	var resumedStep, resKind, errMsg string
	var finished bool
	if o != nil && o.resumed {
		resumed = true
		resumedStep = o.resumedStep
		resKind = o.result
		errMsg = o.err
		finished = !o.finished.IsZero()
	}
	s.mu.Unlock()

	if resumed && finished && resumedStep == stepActivating {
		switch {
		case resKind == resultRolledBack:
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: jobs.RunResult{
					State:       jobs.StateRolledBack,
					OutcomeCode: resultRolledBack,
					ErrorCode:   resultRolledBack,
					Error:       errMsg,
				},
			}
		case errMsg != "":
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: jobs.RunResult{
					State:       jobs.StateFailed,
					OutcomeCode: resultFailed,
					ErrorCode:   resultFailed,
					Error:       errMsg,
				},
			}
		default:
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: jobs.RunResult{
					State:       jobs.StateCompleted,
					OutcomeCode: resultHealthy,
				},
			}
		}
	}

	// 3. Otherwise the operation was interrupted before activation completed
	// (or on a host reboot). Mark interrupted and never replay automatically.
	msg := "Interrupted by daemon restart."
	if rebooted {
		msg = "Interrupted by host reboot."
	}
	return jobs.ReconcileDecision{
		Action:    jobs.ReconcileActionInterrupt,
		ErrorCode: "interrupted",
		Error:     msg,
	}
}

func (s *Service) waitJobDone(ctx context.Context, j *jobs.Service, id int64) {
	cur, ch, cancel, err := j.SubscribeJob(ctx, id)
	if err != nil || cur.State.IsTerminal() {
		if cancel != nil {
			cancel()
		}
		return
	}
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Job.ID == id && ev.Job.State.IsTerminal() {
				return
			}
		}
	}
}

func (s *Service) hostStopping() bool {
	s.mu.Lock()
	down := s.goingDown
	s.mu.Unlock()
	return down
}

func (s *Service) daemonStopping() bool {
	s.mu.Lock()
	bg := s.ctx
	down := s.goingDown
	s.mu.Unlock()
	return down || (bg != nil && bg.Err() != nil)
}

func stackErrorCode(err error) (string, string) {
	var p *httpx.Problem
	if errors.As(err, &p) {
		code := p.Code
		if code == "" {
			code = resultFailed
		}
		if p.Detail != "" {
			return code, p.Detail
		}
		return code, p.Title
	}
	return resultFailed, err.Error()
}

func payloadString(p map[string]any, key, fallback string) string {
	if p != nil {
		if v, ok := p[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return strings.TrimSpace(fallback)
}

func payloadBool(p map[string]any, key string) bool {
	if p == nil {
		return false
	}
	v, _ := p[key].(bool)
	return v
}

func payloadInt64(p map[string]any, key string) int64 {
	if p == nil {
		return 0
	}
	switch v := p[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	default:
		return 0
	}
}

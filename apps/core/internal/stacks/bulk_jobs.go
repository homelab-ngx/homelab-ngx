package stacks

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
)

// Bulk stack job actions registered by the stacks feature.
const (
	JobActionBulkStart   = "stack.bulk_start"
	JobActionBulkStop    = "stack.bulk_stop"
	JobActionBulkRestart = "stack.bulk_restart"
	JobActionBulkUpdate  = "stack.bulk_update"
)

func (s *Service) registerBulkJobHandlers(j *jobs.Service) {
	register := func(action string, scope httpx.Scope, defaultSteps []string) {
		j.RegisterAction(action, jobs.ActionHandler{
			Feature:                 "stacks",
			RequiredScope:           scope,
			ReconcilePolicy:         jobs.ReconcileInterrupt,
			CancellableWhileRunning: true,
			Retryable:               true,
			DefaultSteps:            defaultSteps,
			AllowedPayloadKeys:      []string{"stacks"},
			Validate: func(_ context.Context, req jobs.EnqueueRequest) error {
				names := normalizeStackNames(payloadStringSlice(req.Payload, "stacks"))
				if len(names) == 0 {
					return &jobs.ValidationError{Code: "invalid_stacks", Message: "At least one stack name is required.", Status: 400}
				}
				return nil
			},
			Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
				names := normalizeStackNames(payloadStringSlice(req.Payload, "stacks"))
				locks := make([]jobs.Lock, 0, len(names))
				for _, name := range names {
					locks = append(locks, jobs.Lock{
						Key:        "stack:" + name,
						WaitCode:   "stack_busy",
						WaitDetail: fmt.Sprintf("Waiting for another operation on stack %s.", name),
					})
				}
				return locks, nil
			},
			Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
				return s.runBulkStackJob(ctx, rc, action)
			},
			Reconcile: func(ctx context.Context, job jobs.Job, _ map[string]any, rebooted bool) jobs.ReconcileDecision {
				return s.reconcileBulkStackJob(ctx, job, rebooted)
			},
		})
	}

	register(JobActionBulkStart, httpx.ScopeControl, []string{string(StackStepStart), string(StackStepHealth)})
	register(JobActionBulkStop, httpx.ScopeControl, []string{"stop"})
	register(JobActionBulkRestart, httpx.ScopeControl, []string{"restart", string(StackStepHealth)})
	register(JobActionBulkUpdate, httpx.ScopeOperator, []string{string(StackStepFetch), string(StackStepBuild), string(StackStepSwitch), string(StackStepHealth)})
}

// BulkStart starts multiple stacks as one grouped job. A single already-built
// stack delegates to Start and creates no job; a single unbuilt stack creates
// an install job.
func (s *Service) BulkStart(ctx context.Context, names []string) (StackBulkResult, error) {
	return s.bulkControl(ctx, JobActionBulkStart, names)
}

// BulkStop stops multiple stacks as one grouped job. A single stack delegates
// to Stop and creates no job.
func (s *Service) BulkStop(ctx context.Context, names []string) (StackBulkResult, error) {
	return s.bulkControl(ctx, JobActionBulkStop, names)
}

// BulkRestart restarts multiple stacks as one grouped job. A single stack
// delegates to Restart and creates no job.
func (s *Service) BulkRestart(ctx context.Context, names []string) (StackBulkResult, error) {
	return s.bulkControl(ctx, JobActionBulkRestart, names)
}

func (s *Service) bulkControl(ctx context.Context, action string, raw []string) (StackBulkResult, error) {
	names := normalizeStackNames(raw)
	if len(names) == 0 {
		return StackBulkResult{}, httpx.Unprocessable("invalid_stacks", "at least one stack name is required")
	}
	if len(names) == 1 {
		var st Stack
		var err error
		switch action {
		case JobActionBulkStart:
			st, err = s.Start(ctx, names[0])
		case JobActionBulkStop:
			st, err = s.Stop(ctx, names[0])
		case JobActionBulkRestart:
			st, err = s.Restart(ctx, names[0])
		}
		if err != nil {
			return StackBulkResult{}, err
		}
		res := StackBulkResult{Stacks: names}
		if st.Operation != nil && st.Operation.JobId != nil {
			id := *st.Operation.JobId
			res.JobId = &id
		}
		return res, nil
	}

	j := s.jobsService()
	if j == nil {
		// Fallback when Jobs is not wired (unit tests without Jobs).
		s.mu.Lock()
		bg := s.ctx
		s.mu.Unlock()
		go func() {
			for _, name := range names {
				if bg.Err() != nil {
					return
				}
				switch action {
				case JobActionBulkStart:
					_, _ = s.Start(bg, name)
				case JobActionBulkStop:
					_, _ = s.Stop(bg, name)
				case JobActionBulkRestart:
					_, _ = s.Restart(bg, name)
				}
				_ = s.waitOp(bg, name)
			}
		}()
		return StackBulkResult{Stacks: names}, nil
	}

	job, err := s.enqueueBulkStackJob(ctx, action, names, jobs.JobInitiator{})
	if err != nil {
		return StackBulkResult{}, err
	}
	id := job.ID
	return StackBulkResult{Stacks: names, JobId: &id}, nil
}

// UpdateAllWithJob updates every ready stack (or the explicitly requested
// stacks when names is non-empty), grouping multi-stack updates into one
// stack.bulk_update job.
func (s *Service) UpdateAllWithJob(ctx context.Context, names []string) (StackUpdateAll, error) {
	var queued []string
	if len(names) > 0 {
		queued = normalizeStackNames(names)
		if len(queued) == 0 {
			return StackUpdateAll{}, httpx.Unprocessable("invalid_stacks", "at least one stack name is required")
		}
	} else {
		rows, err := s.st.Queries().ListStacks(ctx)
		if err != nil {
			return StackUpdateAll{}, err
		}
		queued = []string{}
		for _, r := range rows {
			if r.ApprovedRev == "" || r.Generation == 0 {
				continue
			}
			g, err := s.generation(ctx, r)
			if err != nil || g == nil || !pending(r, *g) {
				continue
			}
			if s.invalid(ctx, r) != nil || s.variablesGate(r) != nil || s.disabledGate(r) != nil || s.frozen(ctx, r.Name) || s.resolveState(ctx, r.Name).Status != stateOK {
				continue
			}
			queued = append(queued, r.Name)
		}
	}
	if len(queued) == 0 {
		return StackUpdateAll{Queued: []string{}}, nil
	}

	if j := s.jobsService(); j != nil {
		if len(queued) == 1 {
			_, job, err := s.enqueueStackJob(ctx, JobActionUpdate, queued[0], false, 0, jobs.JobInitiator{})
			if err != nil {
				return StackUpdateAll{}, err
			}
			id := job.ID
			return StackUpdateAll{Queued: queued, JobId: &id}, nil
		}
		job, err := s.enqueueBulkStackJob(ctx, JobActionBulkUpdate, queued, jobs.JobInitiator{})
		if err != nil {
			return StackUpdateAll{}, err
		}
		id := job.ID
		return StackUpdateAll{Queued: queued, JobId: &id}, nil
	}

	s.mu.Lock()
	bg := s.ctx
	s.mu.Unlock()
	go func() {
		for _, name := range queued {
			if bg.Err() != nil {
				return
			}
			s.updateAndWait(bg, name, false)
		}
	}()
	return StackUpdateAll{Queued: queued}, nil
}

func (s *Service) enqueueBulkStackJob(ctx context.Context, action string, names []string, initiator jobs.JobInitiator) (jobs.Job, error) {
	items := s.buildBulkItems(ctx, names)
	return s.jobsService().Enqueue(ctx, jobs.EnqueueRequest{
		Feature:   "stacks",
		Action:    action,
		Target:    jobs.JobTarget{Kind: "stacks", ID: strings.Join(names, ","), Label: stackCountLabel(len(names))},
		Initiator: initiator,
		Links: jobs.JobLinks{
			FeaturePath: "/stacks",
		},
		Payload: map[string]any{"stacks": names},
		Items:   items,
	})
}

func (s *Service) buildBulkItems(ctx context.Context, names []string) []jobs.ItemSpec {
	items := make([]jobs.ItemSpec, len(names))
	for i, name := range names {
		label := name
		if r, err := s.row(ctx, name); err == nil {
			label = title(r)
		}
		items[i] = jobs.ItemSpec{
			Key:               name,
			Label:             label,
			Position:          i,
			State:             jobs.ItemQueued,
			Step:              "queued",
			FeatureRecordKind: "stack",
			FeatureRecordID:   name,
		}
	}
	return items
}

func bulkInitialStep(action string) string {
	switch action {
	case JobActionBulkStop:
		return "stop"
	case JobActionBulkRestart:
		return "restart"
	case JobActionBulkUpdate:
		return string(StackStepFetch)
	default:
		return string(StackStepStart)
	}
}

func (s *Service) runBulkStackJob(ctx context.Context, rc *jobs.RunContext, action string) jobs.RunResult {
	names := normalizeStackNames(payloadStringSlice(rc.Payload, "stacks"))
	if len(names) == 0 {
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: "invalid_stacks",
			ErrorCode:   "invalid_stacks",
			Error:       "At least one stack name is required.",
		}
	}

	items := s.buildBulkItems(ctx, names)
	_ = rc.UpsertItems(context.Background(), items)

	total := int64(len(names))
	var completed, failed int
	initialStep := bulkInitialStep(action)

	markRemainingCanceled := func(from int) jobs.RunResult {
		now := s.now()
		for k := from; k < len(items); k++ {
			if isTerminalItemState(items[k].State) {
				continue
			}
			items[k].State = jobs.ItemCanceled
			items[k].Wait = nil
			items[k].Error = &jobs.JobError{Code: "canceled", Message: "Canceled before starting."}
			items[k].FinishedAt = &now
		}
		_ = rc.UpsertItems(context.Background(), items[from:])
		return jobs.RunResult{
			State:       jobs.StateCanceled,
			OutcomeCode: "canceled",
			Progress:    &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(completed), Total: &total},
			ErrorCode:   "canceled",
			Error:       "Canceled by request.",
		}
	}

	markRemainingInterrupted := func(from int, baseMsg string) jobs.RunResult {
		now := s.now()
		remaining := 0
		for k := from; k < len(items); k++ {
			if isTerminalItemState(items[k].State) {
				continue
			}
			remaining++
			items[k].State = jobs.ItemInterrupted
			items[k].Wait = nil
			items[k].Error = &jobs.JobError{Code: "interrupted", Message: baseMsg}
			items[k].FinishedAt = &now
		}
		if from < len(items) {
			_ = rc.UpsertItems(context.Background(), items[from:])
		}
		return jobs.RunResult{
			State:       jobs.StateInterrupted,
			OutcomeCode: "interrupted",
			Progress:    &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(completed), Total: &total},
			ErrorCode:   "interrupted",
			Error:       formatInterruptedMessage(baseMsg, remaining),
		}
	}

	for i, name := range names {
		if ctx.Err() != nil && !rc.CancelRequested() {
			return jobs.RunResult{}
		}
		if s.hostStopping() {
			return markRemainingInterrupted(i, "Interrupted by host shutdown.")
		}
		if rc.CancelRequested() {
			return markRemainingCanceled(i)
		}

		startAt := s.now()
		items[i].State = jobs.ItemRunning
		items[i].Step = initialStep
		items[i].Wait = nil
		items[i].Error = nil
		items[i].StartedAt = &startAt
		items[i].FinishedAt = nil
		_ = rc.UpdateProgress(context.Background(), jobs.ProgressUpdate{
			Step:     &initialStep,
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(completed), Total: &total},
			Items:    []jobs.ItemSpec{items[i]},
		})

		resKind, attemptID, err := s.runBulkStackItem(ctx, rc, action, name, func(step StackStep) {
			if step == "" {
				return
			}
			stepStr := string(step)
			if items[i].Step == stepStr {
				return
			}
			items[i].Step = stepStr
			rc.ReportProgress(jobs.ProgressUpdate{
				Step:     &stepStr,
				Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(completed), Total: &total},
				Items:    []jobs.ItemSpec{items[i]},
			})
		}, func(id int64) {
			if id == 0 {
				return
			}
			items[i].FeatureRecordKind = "stack_update"
			items[i].FeatureRecordID = strconv.FormatInt(id, 10)
			_ = rc.UpsertItems(context.Background(), []jobs.ItemSpec{items[i]})
		})

		doneAt := s.now()
		if attemptID != 0 {
			items[i].FeatureRecordKind = "stack_update"
			items[i].FeatureRecordID = strconv.FormatInt(attemptID, 10)
		}

		if err == nil {
			completed++
			items[i].State = jobs.ItemCompleted
			items[i].Step = "done"
			items[i].Error = nil
			items[i].FinishedAt = &doneAt
			_ = rc.UpdateProgress(context.Background(), jobs.ProgressUpdate{
				Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(completed), Total: &total},
				Items:    []jobs.ItemSpec{items[i]},
			})
			if i+1 < len(names) {
				if ctx.Err() != nil && !rc.CancelRequested() {
					return jobs.RunResult{}
				}
				if s.hostStopping() {
					return markRemainingInterrupted(i+1, "Interrupted by host shutdown.")
				}
			}
			continue
		}
		if ctx.Err() != nil && !rc.CancelRequested() {
			return jobs.RunResult{}
		}
		if resKind != resultRolledBack && resKind != resultBuildFailed && s.hostStopping() {
			return markRemainingInterrupted(i, "Interrupted by host shutdown.")
		}
		if errors.Is(err, jobs.ErrCancelRequested) || (ctx.Err() != nil && resKind != resultRolledBack) {
			items[i].State = jobs.ItemCanceled
			items[i].Error = &jobs.JobError{Code: "canceled", Message: "Canceled by request."}
			items[i].FinishedAt = &doneAt
			return markRemainingCanceled(i)
		}
		failed++
		code, msg := stackErrorCode(err)
		if resKind == resultRolledBack {
			code = resultRolledBack
			msg = err.Error()
		} else if resKind == resultBuildFailed {
			code = resultBuildFailed
			msg = err.Error()
		}
		items[i].State = jobs.ItemFailed
		items[i].Error = &jobs.JobError{Code: code, Message: msg}
		items[i].FinishedAt = &doneAt
		_ = rc.UpdateProgress(context.Background(), jobs.ProgressUpdate{
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(completed), Total: &total},
			Items:    []jobs.ItemSpec{items[i]},
		})
		if i+1 < len(names) && s.hostStopping() {
			return markRemainingInterrupted(i+1, "Interrupted by host shutdown.")
		}
	}

	doneStep := "done"
	prog := &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(completed), Total: &total}
	switch {
	case failed == 0:
		outcome := "completed"
		if action != JobActionBulkStop {
			outcome = resultHealthy
		}
		return jobs.RunResult{
			State:       jobs.StateCompleted,
			OutcomeCode: outcome,
			Step:        &doneStep,
			Progress:    prog,
		}
	case completed > 0:
		return jobs.RunResult{
			State:       jobs.StatePartiallyCompleted,
			OutcomeCode: "partial",
			Step:        &doneStep,
			Progress:    prog,
			ErrorCode:   "partial",
			Error:       fmt.Sprintf("%d of %d stacks failed.", failed, len(names)),
		}
	default:
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: resultFailed,
			Step:        &doneStep,
			Progress:    prog,
			ErrorCode:   resultFailed,
			Error:       fmt.Sprintf("%d of %d stacks failed.", failed, len(names)),
		}
	}
}

func (s *Service) runBulkStackItem(ctx context.Context, rc *jobs.RunContext, action, name string, onStep func(StackStep), onAttempt func(int64)) (resKind string, attemptID int64, runErr error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return "", 0, err
	}

	var kind string
	switch action {
	case JobActionBulkStart:
		if err := s.startCheck(ctx, name)(r); err != nil {
			return "", 0, err
		}
		kind = opStart
	case JobActionBulkStop:
		if err := s.cancelHealthWaitForStop(ctx, name); err != nil {
			return "", 0, err
		}
		kind = opStop
	case JobActionBulkRestart:
		if err := s.startCheck(ctx, name)(r); err != nil {
			return "", 0, err
		}
		kind = opRestart
	case JobActionBulkUpdate:
		if err := s.updateCheck(ctx, name)(r); err != nil {
			return "", 0, err
		}
		kind = opUpdate
	default:
		return "", 0, fmt.Errorf("unknown bulk action %q", action)
	}

	o, err := s.acquireOpForJob(ctx, name, kind)
	if err != nil {
		return "", 0, err
	}

	s.mu.Lock()
	o.jobID = rc.Job.ID
	if onAttempt != nil {
		o.onAttempt = onAttempt
	}
	if onStep != nil {
		o.onProgress = func(_ []StackStep, step StackStep, _ *StackBuildProgress, _ bool) {
			onStep(step)
		}
	}
	if action == JobActionBulkUpdate {
		o.beforeCommit = func(_ context.Context) error {
			if rc.CancelRequested() {
				return jobs.ErrCancelRequested
			}
			return nil
		}
	}
	s.mu.Unlock()

	switch action {
	case JobActionBulkStart:
		runErr = s.start(ctx, o, name)
	case JobActionBulkStop:
		runErr = s.stop(ctx, o, name)
	case JobActionBulkRestart:
		runErr = s.restart(ctx, o, name)
	case JobActionBulkUpdate:
		runErr = s.update(ctx, o, name)
	}

	s.finish(name, o, runErr)

	s.mu.Lock()
	resKind = o.result
	attemptID = o.attempt
	s.mu.Unlock()
	return resKind, attemptID, runErr
}

// cancelHealthWaitForStop cancels an in-flight start/restart health wait on
// name before Stop acquires the operation slot, matching Stop's behavior.
func (s *Service) cancelHealthWaitForStop(ctx context.Context, name string) error {
	for {
		s.mu.Lock()
		if s.goingDown {
			s.mu.Unlock()
			return shuttingDown()
		}
		o := s.ops[name]
		if o == nil || !o.finished.IsZero() {
			s.mu.Unlock()
			return nil
		}
		if (o.kind != opStart && o.kind != opRestart) || o.cancelWait == nil {
			s.mu.Unlock()
			return nil
		}
		cancel, done := o.cancelWait, o.done
		o.cancelWait = nil
		s.mu.Unlock()
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Service) reconcileBulkStackJob(ctx context.Context, job jobs.Job, rebooted bool) jobs.ReconcileDecision {
	baseMsg := "Interrupted by daemon restart."
	if rebooted {
		baseMsg = "Interrupted by host reboot."
	}
	if len(job.Items) == 0 {
		return jobs.ReconcileDecision{
			Action:    jobs.ReconcileActionInterrupt,
			ErrorCode: "interrupted",
			Error:     baseMsg,
		}
	}

	now := s.now()
	var updated []jobs.ItemSpec
	var completed, failed, remaining int
	for i, it := range job.Items {
		spec := jobs.ItemSpec{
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
		changed := false
		if !isTerminalItemState(it.State) {
			if it.State == jobs.ItemRunning && it.FeatureRecordKind == "stack_update" && it.FeatureRecordID != "" {
				if id, err := strconv.ParseInt(it.FeatureRecordID, 10, 64); err == nil && id > 0 {
					if rec, err := s.st.Queries().GetStackUpdate(ctx, id); err == nil {
						switch rec.Result {
						case resultHealthy:
							spec.State = jobs.ItemCompleted
							spec.Step = "done"
							spec.Wait = nil
							spec.Error = nil
							spec.FinishedAt = &now
							changed = true
						case resultRolledBack, resultBuildFailed, resultFailed:
							spec.State = jobs.ItemFailed
							spec.Wait = nil
							spec.Error = &jobs.JobError{Code: rec.Result, Message: rec.Reason}
							spec.FinishedAt = &now
							changed = true
						}
					}
				}
			}
			if !changed {
				spec.State = jobs.ItemInterrupted
				spec.Wait = nil
				spec.Error = &jobs.JobError{Code: "interrupted", Message: baseMsg}
				spec.FinishedAt = &now
				changed = true
			}
		}
		if changed {
			updated = append(updated, spec)
		}
		switch spec.State {
		case jobs.ItemCompleted:
			completed++
		case jobs.ItemFailed:
			failed++
		case jobs.ItemInterrupted, jobs.ItemQueued, jobs.ItemRunning:
			remaining++
		}
	}
	if len(updated) > 0 {
		if j := s.jobsService(); j != nil {
			_, _ = j.UpsertItems(ctx, job.ID, updated)
		}
	}

	total := int64(len(job.Items))
	prog := &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(completed), Total: &total}
	if remaining == 0 {
		doneStep := "done"
		switch {
		case failed == 0:
			outcome := "completed"
			if job.Action != JobActionBulkStop {
				outcome = resultHealthy
			}
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: jobs.RunResult{
					State:       jobs.StateCompleted,
					OutcomeCode: outcome,
					Step:        &doneStep,
					Progress:    prog,
				},
			}
		case completed > 0:
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: jobs.RunResult{
					State:       jobs.StatePartiallyCompleted,
					OutcomeCode: "partial",
					Step:        &doneStep,
					Progress:    prog,
					ErrorCode:   "partial",
					Error:       fmt.Sprintf("%d of %d stacks failed.", failed, total),
				},
			}
		default:
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: jobs.RunResult{
					State:       jobs.StateFailed,
					OutcomeCode: resultFailed,
					Step:        &doneStep,
					Progress:    prog,
					ErrorCode:   resultFailed,
					Error:       fmt.Sprintf("%d of %d stacks failed.", failed, total),
				},
			}
		}
	}

	return jobs.ReconcileDecision{
		Action: jobs.ReconcileActionFinish,
		Result: jobs.RunResult{
			State:       jobs.StateInterrupted,
			OutcomeCode: "interrupted",
			Progress:    prog,
			ErrorCode:   "interrupted",
			Error:       formatInterruptedMessage(baseMsg, remaining),
		},
	}
}

func formatInterruptedMessage(base string, remaining int) string {
	switch {
	case remaining <= 0:
		return base
	case remaining == 1:
		return base + " 1 stack remaining."
	default:
		return fmt.Sprintf("%s %d stacks remaining.", base, remaining)
	}
}

func normalizeStackNames(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, n := range raw {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	return out
}

func payloadStringSlice(p map[string]any, key string) []string {
	if p == nil {
		return nil
	}
	switch v := p[key].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

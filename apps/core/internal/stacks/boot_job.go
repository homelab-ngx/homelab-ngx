package stacks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
)

// JobActionBootStacks is the system job action for starting autostart stacks
// after a host boot.
const JobActionBootStacks = "system.boot_stacks"

type bootJobTracker struct {
	id          int64
	bootID      string
	order       []string
	items       map[string]jobs.ItemSpec
	finished    bool
	done        chan struct{}
	finalResult jobs.RunResult
}

func bootJobDedupeKey(boot string) string {
	return JobActionBootStacks + ":" + boot
}

func stackCountLabel(n int) string {
	if n == 1 {
		return "1 stack"
	}
	return fmt.Sprintf("%d stacks", n)
}

func isTerminalItemState(st jobs.JobItemState) bool {
	switch st {
	case jobs.ItemCompleted, jobs.ItemFailed, jobs.ItemCanceled, jobs.ItemInterrupted, jobs.ItemSkipped:
		return true
	default:
		return false
	}
}

func (s *Service) registerBootJobHandler(j *jobs.Service) {
	j.RegisterAction(JobActionBootStacks, jobs.ActionHandler{
		Feature:                 "stacks",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileReconnect,
		CancellableWhileRunning: false,
		Retryable:               false,
		DefaultSteps:            []string{string(StackStepStart), string(StackStepHealth)},
		AllowedPayloadKeys:      []string{"boot_id", "stacks"},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			return s.reconcileBootStacksJob(ctx, job, payload, rebooted)
		},
	})
}

// initBootJob creates one system job per host boot when autostart stacks exist,
// or reconnects to an active boot job after a daemon restart within the same
// boot. When a boot job already finished for this boot, or no stacks have
// automatic startup enabled, no job is created.
func (s *Service) initBootJob(ctx context.Context, boot string, newBoot bool, rows []store.Stack) {
	j := s.jobsService()
	if j == nil || boot == "" {
		return
	}

	dedupeKey := bootJobDedupeKey(boot)
	existing, err := j.ByDedupeKey(ctx, dedupeKey)
	if err == nil {
		if !existing.State.IsActive() {
			// Boot startup already finished in this boot; a daemon restart must
			// not create another boot job.
			return
		}
		// Daemon restarted mid-boot in the same boot: reconnect to the active job.
		tracker := &bootJobTracker{
			id:     existing.ID,
			bootID: boot,
			order:  make([]string, 0, len(existing.Items)),
			items:  make(map[string]jobs.ItemSpec, len(existing.Items)),
			done:   make(chan struct{}),
		}
		for i, it := range existing.Items {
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
			tracker.order = append(tracker.order, it.Key)
			tracker.items[it.Key] = spec
		}
		s.bootJobMu.Lock()
		s.bootJob = tracker
		s.bootJobMu.Unlock()
		return
	}
	if !errors.Is(err, jobs.ErrNotFound) {
		s.log.Warn("cannot look up boot stacks job", "boot", boot, "error", err)
		return
	}
	if !newBoot {
		// Same boot, and no boot job was created on the first start (for
		// example, no stacks had autostart enabled).
		return
	}
	s.resolvePriorBootProblems(ctx, boot)

	var eligible []store.Stack
	for _, r := range rows {
		if r.Autostart != 0 && r.ApprovedRev != "" {
			eligible = append(eligible, r)
		}
	}
	if len(eligible) == 0 {
		return
	}

	items := make([]jobs.ItemSpec, len(eligible))
	names := make([]string, len(eligible))
	for i, r := range eligible {
		names[i] = r.Name
		items[i] = jobs.ItemSpec{
			Key:               r.Name,
			Label:             title(r),
			Position:          i,
			State:             jobs.ItemQueued,
			Step:              "queued",
			FeatureRecordKind: "stack",
			FeatureRecordID:   r.Name,
		}
	}
	total := int64(len(eligible))
	created, err := j.Create(ctx, jobs.CreateRequest{
		Feature:                 "stacks",
		Action:                  JobActionBootStacks,
		Target:                  jobs.JobTarget{Kind: "stacks", ID: "autostart", Label: stackCountLabel(len(eligible))},
		Initiator:               jobs.JobInitiator{Kind: jobs.InitiatorSystem, Name: "boot"},
		RequiredScope:           httpx.ScopeOperator,
		State:                   jobs.StateRunning,
		Steps:                   []string{string(StackStepStart), string(StackStepHealth)},
		Step:                    string(StackStepStart),
		Progress:                &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 0, Total: &total},
		Links:                   jobs.JobLinks{FeaturePath: "/stacks"},
		DedupeKey:               dedupeKey,
		ReconcilePolicy:         jobs.ReconcileReconnect,
		CancellableWhileRunning: false,
		Retryable:               false,
		Payload:                 map[string]any{"boot_id": boot, "stacks": names},
		AllowedPayloadKeys:      []string{"boot_id", "stacks"},
		Items:                   items,
	})
	if err != nil {
		s.log.Warn("cannot create boot stacks job", "boot", boot, "error", err)
		return
	}

	tracker := &bootJobTracker{
		id:     created.ID,
		bootID: boot,
		order:  names,
		items:  make(map[string]jobs.ItemSpec, len(items)),
		done:   make(chan struct{}),
	}
	for _, it := range items {
		tracker.items[it.Key] = it
	}
	s.bootJobMu.Lock()
	s.bootJob = tracker
	s.bootJobMu.Unlock()
}

func (s *Service) bootJobTracks(name string) bool {
	if s.jobsService() == nil {
		return false
	}
	s.bootJobMu.Lock()
	defer s.bootJobMu.Unlock()
	if s.bootJob == nil {
		return false
	}
	_, ok := s.bootJob.items[name]
	return ok
}

func (s *Service) bootJobItemTerminal(name string) (jobs.JobItemState, bool) {
	s.bootJobMu.Lock()
	defer s.bootJobMu.Unlock()
	if s.bootJob == nil || s.bootJob.finished {
		return "", false
	}
	it, ok := s.bootJob.items[name]
	if !ok {
		return "", false
	}
	return it.State, isTerminalItemState(it.State)
}

func (s *Service) bootJobUpdateItem(name string, lazy bool, mutate func(*jobs.ItemSpec) bool) {
	j := s.jobsService()
	if j == nil {
		return
	}
	s.bootJobMu.Lock()
	bt := s.bootJob
	if bt == nil || bt.finished {
		s.bootJobMu.Unlock()
		return
	}
	it, ok := bt.items[name]
	if !ok {
		s.bootJobMu.Unlock()
		return
	}
	if !mutate(&it) {
		s.bootJobMu.Unlock()
		return
	}
	bt.items[name] = it
	id := bt.id
	total := int64(len(bt.order))
	var ready int64
	var curStep string
	for _, k := range bt.order {
		cur := bt.items[k]
		if cur.State == jobs.ItemCompleted {
			ready++
		}
		if cur.State == jobs.ItemRunning && cur.Step != "" {
			curStep = cur.Step
		}
	}
	s.bootJobMu.Unlock()

	upd := jobs.ProgressUpdate{
		Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: ready, Total: &total},
		Items:    []jobs.ItemSpec{it},
	}
	if curStep != "" {
		upd.Step = &curStep
	}
	if lazy {
		j.ReportProgress(id, upd)
		return
	}
	_, _ = j.UpdateProgress(context.Background(), id, upd)
}

func (s *Service) bootJobSetWaiting(name, code, detail string) {
	s.bootJobUpdateItem(name, false, func(it *jobs.ItemSpec) bool {
		it.State = jobs.ItemQueued
		it.Step = "queued"
		it.Wait = &jobs.JobWait{Code: code, Detail: detail}
		it.Error = nil
		return true
	})
}

func (s *Service) bootJobSetStarting(name string) {
	now := s.now()
	s.bootJobUpdateItem(name, false, func(it *jobs.ItemSpec) bool {
		it.State = jobs.ItemRunning
		it.Step = string(StackStepStart)
		it.Wait = nil
		it.Error = nil
		if it.StartedAt == nil {
			it.StartedAt = &now
		}
		it.FinishedAt = nil
		return true
	})
}

func (s *Service) bootJobSetStep(name string, step StackStep) {
	if step == "" {
		return
	}
	stepStr := string(step)
	s.bootJobUpdateItem(name, true, func(it *jobs.ItemSpec) bool {
		if it.State != jobs.ItemRunning || it.Step == stepStr {
			return false
		}
		it.Step = stepStr
		return true
	})
}

func (s *Service) bootJobSetReady(name string, attemptID int64) {
	now := s.now()
	s.bootJobUpdateItem(name, false, func(it *jobs.ItemSpec) bool {
		it.State = jobs.ItemCompleted
		it.Step = "done"
		it.Wait = nil
		it.Error = nil
		if it.StartedAt == nil {
			it.StartedAt = &now
		}
		it.FinishedAt = &now
		if attemptID != 0 {
			it.FeatureRecordKind = "stack_update"
			it.FeatureRecordID = strconv.FormatInt(attemptID, 10)
		}
		return true
	})
}

func (s *Service) bootJobSetFailed(name, code, msg string, attemptID int64) {
	now := s.now()
	if code == "" {
		code = resultFailed
	}
	s.bootJobUpdateItem(name, false, func(it *jobs.ItemSpec) bool {
		it.State = jobs.ItemFailed
		it.Wait = nil
		it.Error = &jobs.JobError{Code: code, Message: msg}
		if it.StartedAt == nil {
			it.StartedAt = &now
		}
		it.FinishedAt = &now
		if attemptID != 0 {
			it.FeatureRecordKind = "stack_update"
			it.FeatureRecordID = strconv.FormatInt(attemptID, 10)
		}
		return true
	})
}

func (s *Service) bootJobSetSkipped(name string) {
	now := s.now()
	s.bootJobUpdateItem(name, false, func(it *jobs.ItemSpec) bool {
		it.State = jobs.ItemSkipped
		it.Step = "done"
		it.Wait = nil
		it.Error = nil
		it.FinishedAt = &now
		return true
	})
}

// bootJobAttachProgress hooks an operation's step changes into the active boot
// job so the item transitions from Starting to Health check before becoming
// ready.
func (s *Service) bootJobAttachProgress(o *operation, name string) {
	s.bootJobMu.Lock()
	tracked := s.bootJob != nil && !s.bootJob.finished
	if tracked {
		_, tracked = s.bootJob.items[name]
	}
	s.bootJobMu.Unlock()
	if !tracked {
		return
	}
	s.mu.Lock()
	prev := o.onProgress
	o.onProgress = func(steps []StackStep, step StackStep, build *StackBuildProgress, force bool) {
		if prev != nil {
			prev(steps, step, build, force)
		}
		s.bootJobSetStep(name, step)
	}
	s.mu.Unlock()
}

// bootJobMaybeFinish finishes the active boot job once every autostart stack
// has reached a terminal state (ready, failed, or skipped). While any stack is
// still waiting for delayed storage or starting, the boot job remains Running.
func (s *Service) bootJobMaybeFinish() {
	if s.daemonStopping() {
		return
	}
	j := s.jobsService()
	if j == nil {
		return
	}
	s.bootJobMu.Lock()
	bt := s.bootJob
	if bt == nil || bt.finished {
		s.bootJobMu.Unlock()
		return
	}
	var ready, failed, active int
	for _, k := range bt.order {
		cur := bt.items[k]
		switch cur.State {
		case jobs.ItemCompleted:
			ready++
		case jobs.ItemFailed, jobs.ItemInterrupted, jobs.ItemUnknown:
			failed++
		case jobs.ItemRunning, jobs.ItemQueued:
			active++
		}
	}
	id := bt.id
	total := int64(len(bt.order))
	if active > 0 {
		s.bootJobMu.Unlock()
		return
	}

	doneStep := "done"
	prog := &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(ready), Total: &total}
	var req jobs.FinishRequest
	var res jobs.RunResult
	switch {
	case failed == 0:
		req = jobs.FinishRequest{
			State:       jobs.StateCompleted,
			OutcomeCode: resultHealthy,
			Step:        &doneStep,
			Progress:    prog,
		}
		res = jobs.RunResult{
			State:       jobs.StateCompleted,
			OutcomeCode: resultHealthy,
			Step:        &doneStep,
			Progress:    prog,
		}
	case ready > 0:
		msg := fmt.Sprintf("%d of %d stacks failed to start.", failed, len(bt.order))
		req = jobs.FinishRequest{
			State:       jobs.StatePartiallyCompleted,
			OutcomeCode: "partial",
			Step:        &doneStep,
			Progress:    prog,
			Error:       &jobs.JobError{Code: "partial", Message: msg},
		}
		res = jobs.RunResult{
			State:       jobs.StatePartiallyCompleted,
			OutcomeCode: "partial",
			Step:        &doneStep,
			Progress:    prog,
			ErrorCode:   "partial",
			Error:       msg,
		}
	default:
		msg := fmt.Sprintf("%d of %d stacks failed to start.", failed, len(bt.order))
		req = jobs.FinishRequest{
			State:       jobs.StateFailed,
			OutcomeCode: resultFailed,
			Step:        &doneStep,
			Progress:    prog,
			Error:       &jobs.JobError{Code: resultFailed, Message: msg},
		}
		res = jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: resultFailed,
			Step:        &doneStep,
			Progress:    prog,
			ErrorCode:   resultFailed,
			Error:       msg,
		}
	}
	bt.finished = true
	bt.finalResult = res
	doneCh := bt.done
	s.bootJobMu.Unlock()

	_, _ = j.Finish(context.Background(), id, req)
	close(doneCh)
}

func (s *Service) reconcileBootStacksJob(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
	payloadBoot := payloadString(payload, "boot_id", "")
	curBoot := s.bootID()
	isReboot := rebooted || (payloadBoot != "" && curBoot != "" && payloadBoot != curBoot)
	if isReboot {
		remaining := s.interruptUnfinishedItems(ctx, job, "Interrupted by host reboot.")
		return jobs.ReconcileDecision{
			Action:    jobs.ReconcileActionInterrupt,
			ErrorCode: "interrupted",
			Error:     formatInterruptedMessage("Interrupted by host reboot.", remaining),
		}
	}

	s.bootJobMu.Lock()
	bt := s.bootJob
	if bt != nil && bt.id == job.ID {
		if bt.finished {
			res := bt.finalResult
			s.bootJobMu.Unlock()
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: res,
			}
		}
		doneCh := bt.done
		s.bootJobMu.Unlock()
		return jobs.ReconcileDecision{
			Action: jobs.ReconcileActionAdopt,
			Attach: func(attachCtx context.Context, _ *jobs.RunContext) jobs.RunResult {
				select {
				case <-doneCh:
					s.bootJobMu.Lock()
					res := bt.finalResult
					s.bootJobMu.Unlock()
					return res
				case <-attachCtx.Done():
					return jobs.RunResult{}
				}
			},
		}
	}
	s.bootJobMu.Unlock()

	remaining := s.interruptUnfinishedItems(ctx, job, "Interrupted by daemon restart.")
	return jobs.ReconcileDecision{
		Action:    jobs.ReconcileActionInterrupt,
		ErrorCode: "interrupted",
		Error:     formatInterruptedMessage("Interrupted by daemon restart.", remaining),
	}
}

func (s *Service) interruptUnfinishedItems(ctx context.Context, job jobs.Job, msg string) int {
	j := s.jobsService()
	if len(job.Items) == 0 {
		return 0
	}
	now := s.now()
	var updated []jobs.ItemSpec
	remaining := 0
	for i, it := range job.Items {
		if it.State == jobs.ItemInterrupted {
			remaining++
			continue
		}
		if isTerminalItemState(it.State) {
			continue
		}
		remaining++
		updated = append(updated, jobs.ItemSpec{
			Key:               it.Key,
			Label:             it.Label,
			Position:          i,
			State:             jobs.ItemInterrupted,
			Step:              it.Step,
			Wait:              nil,
			Error:             &jobs.JobError{Code: "interrupted", Message: msg},
			FeatureRecordKind: it.FeatureRecordKind,
			FeatureRecordID:   it.FeatureRecordID,
			StartedAt:         it.StartedAt,
			FinishedAt:        &now,
		})
	}
	if j != nil && len(updated) > 0 {
		_, _ = j.UpsertItems(ctx, job.ID, updated)
	}
	return remaining
}

func (s *Service) resolvePriorBootProblems(ctx context.Context, currentBoot string) {
	if s.notifier == nil {
		return
	}
	open, err := s.notifier.OpenProblems(ctx)
	if err != nil {
		return
	}
	curKey := "boot-stacks:" + currentBoot
	for _, p := range open {
		if strings.HasPrefix(p.Key, "boot-stacks:") && p.Key != curKey {
			_, _ = s.notifier.Resolve(ctx, p.Key)
		}
	}
}

// resolveBootProblemIfRecovered closes the current boot's boot-stacks problem
// once every stack that failed during boot startup is either running cleanly or
// no longer an autostart stack.
func (s *Service) resolveBootProblemIfRecovered(ctx context.Context, justStarted string) {
	j := s.jobsService()
	if j == nil || s.notifier == nil {
		return
	}
	boot := s.bootID()
	if boot == "" {
		return
	}
	jb, err := j.ByDedupeKey(ctx, bootJobDedupeKey(boot))
	if err != nil || !jb.State.IsFailure() || jb.ProblemKey == "" {
		return
	}
	if !jb.ProblemOpen {
		return
	}
	for _, it := range jb.Items {
		switch it.State {
		case jobs.ItemFailed, jobs.ItemInterrupted, jobs.ItemUnknown:
		default:
			continue
		}
		if it.Key == justStarted {
			continue
		}
		row, err := s.st.Queries().GetStack(ctx, it.Key)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return
		}
		if row.Autostart == 0 {
			continue
		}
		if !s.isRunning(ctx, it.Key) {
			return
		}
	}
	if _, err := s.notifier.Resolve(ctx, jb.ProblemKey); err != nil {
		s.log.Warn("boot stacks problem not resolved after recovery", "key", jb.ProblemKey, "error", err)
	}
}

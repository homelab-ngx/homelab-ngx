package audit

import (
	"context"
	"errors"
	"strconv"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/llm"
)

// JobActionRun is the Jobs action registered for security audits.
const JobActionRun = "audit.run"

const (
	auditLockKey = "security:audit"
	auditPath    = "/settings/security"
)

// UseJobs connects security audits to the Jobs queue.
func (s *Service) UseJobs(j *jobs.Service) {
	s.mu.Lock()
	s.jobs = j
	s.mu.Unlock()
	if j == nil {
		return
	}
	j.RegisterAction(JobActionRun, jobs.ActionHandler{
		Feature:                 "audit",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileReconnect,
		CancellableWhileRunning: true,
		Retryable:               true,
		DefaultSteps:            []string{string(AreaExposure), string(AreaAccess), string(AreaStacks), string(AreaSecrets), string(AreaUpdates), string(areaSummary)},
		AllowedPayloadKeys:      []string{},
		Validate: func(ctx context.Context, _ jobs.EnqueueRequest) error {
			if s == nil || s.assistant == nil {
				return errOff
			}
			_, _, err := s.assistant.AuditProvider(ctx)
			if errors.Is(err, llm.ErrOff) {
				return errOff
			}
			return err
		},
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{
				Key:        auditLockKey,
				WaitCode:   "audit_busy",
				WaitDetail: "Waiting for the current security audit to finish.",
			}}, nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			return s.runAuditJob(ctx, rc)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, _ map[string]any, rebooted bool) jobs.ReconcileDecision {
			return s.reconcileAuditJob(ctx, job, rebooted)
		},
	})
}

func (s *Service) jobsService() *jobs.Service {
	s.mu.Lock()
	j := s.jobs
	s.mu.Unlock()
	return j
}

func (s *Service) attachJobID(ctx context.Context, item *SecurityAuditItem) {
	if item == nil || item.ID == 0 {
		return
	}
	s.mu.Lock()
	if s.activeID == item.ID && s.activeJobID != 0 {
		id := s.activeJobID
		s.mu.Unlock()
		item.JobId = &id
		return
	}
	j := s.jobs
	s.mu.Unlock()
	if j == nil {
		return
	}
	if rec, err := j.ByFeatureRecord(ctx, "security_audit", strconv.FormatInt(item.ID, 10)); err == nil && rec.ID != 0 {
		id := rec.ID
		item.JobId = &id
	}
}

func (s *Service) enqueueAuditJob(ctx context.Context) (SecurityAudit, error) {
	j := s.jobsService()
	job, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature: "audit",
		Action:  JobActionRun,
		Target:  jobs.JobTarget{Kind: "audit", ID: "security", Label: "Security audit"},
		Links: jobs.JobLinks{
			FeaturePath: auditPath,
		},
		DedupeKey: auditLockKey,
	})
	if err != nil {
		if errors.Is(err, jobs.ErrDuplicateActive) {
			return SecurityAudit{}, httpx.Conflict("audit_running", "an audit is already running")
		}
		return SecurityAudit{}, err
	}
	auditID := s.waitAuditCreatedOrTerminal(ctx, j, job.ID)
	if auditID > 0 {
		out, gerr := s.Get(ctx, auditID)
		if gerr == nil {
			jid := job.ID
			out.JobId = &jid
			return out, nil
		}
	}
	jid := job.ID
	return SecurityAudit{
		SecurityAuditItem: SecurityAuditItem{
			JobId:     &jid,
			StartedAt: job.CreatedAt,
			Result:    ResultRunning,
		},
		Chunks: []AuditChunk{},
	}, nil
}

func (s *Service) waitAuditCreatedOrTerminal(ctx context.Context, j *jobs.Service, jobID int64) int64 {
	activeForJob := func() int64 {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.activeJobID == jobID && s.activeID > 0 {
			return s.activeID
		}
		return 0
	}
	if id := activeForJob(); id > 0 {
		return id
	}
	cur, ch, cancel, err := j.SubscribeJob(ctx, jobID)
	if err != nil {
		return activeForJob()
	}
	defer cancel()
	if cur.Links.FeatureRecordKind == "security_audit" && cur.Links.FeatureRecordID != "" {
		if id, err := strconv.ParseInt(cur.Links.FeatureRecordID, 10, 64); err == nil && id > 0 {
			return id
		}
	}
	if cur.State.IsTerminal() {
		return 0
	}
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		if id := activeForJob(); id > 0 {
			return id
		}
		select {
		case <-ctx.Done():
			return activeForJob()
		case <-deadline.C:
			return activeForJob()
		case <-poll.C:
		case ev, ok := <-ch:
			if !ok {
				return activeForJob()
			}
			if ev.Job.Links.FeatureRecordKind == "security_audit" && ev.Job.Links.FeatureRecordID != "" {
				if id, err := strconv.ParseInt(ev.Job.Links.FeatureRecordID, 10, 64); err == nil && id > 0 {
					return id
				}
			}
			if ev.Job.State.IsTerminal() {
				return activeForJob()
			}
		}
	}
}

func (s *Service) runAuditJob(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
	_, model, err := s.assistant.AuditProvider(ctx)
	if errors.Is(err, llm.ErrOff) {
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "assistant_off", ErrorCode: "assistant_off", Error: errOff.Error()}
	}
	if err != nil {
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "failed", Error: err.Error()}
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "audit_running", ErrorCode: "audit_running", Error: "an audit is already running"}
	}
	s.running = true
	s.activeCanceled = false
	done := make(chan struct{})
	s.activeDone = done
	s.activeJobID = rc.Job.ID
	s.mu.Unlock()

	id, err := s.create(ctx, model)
	if err != nil {
		s.mu.Lock()
		s.running = false
		s.activeDone = nil
		s.activeJobID = 0
		s.mu.Unlock()
		close(done)
		if rc.CancelRequested() {
			return jobs.RunResult{State: jobs.StateCanceled, OutcomeCode: "canceled", ErrorCode: "canceled", Error: "Canceled by request."}
		}
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "failed", Error: err.Error()}
	}

	idStr := strconv.FormatInt(id, 10)
	_ = rc.BindFeatureRecord(context.Background(), "security_audit", idStr)
	_ = rc.SetLinks(context.Background(), jobs.JobLinks{
		FeatureRecordKind: "security_audit",
		FeatureRecordID:   idStr,
		FeaturePath:       auditPath,
	})
	tot := int64(len(areas) + 1)
	_ = rc.SetStep(context.Background(), string(AreaExposure))
	_ = rc.SetProgress(context.Background(), &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 0, Total: &tot})

	s.mu.Lock()
	s.activeID = id
	s.attachStepHookLocked(rc)
	s.mu.Unlock()

	s.log.Info("security audit started", "audit", id, "model", model)
	go s.run(id, done)

	return s.observeAudit(ctx, rc, id, done)
}

func (s *Service) attachStepHookLocked(rc *jobs.RunContext) {
	s.onStep = func(area Area, done, total int) {
		_ = rc.SetStep(context.Background(), string(area))
		if total > 0 {
			tot := int64(total)
			_ = rc.SetProgress(context.Background(), &jobs.JobProgress{
				Kind:    jobs.ProgressItems,
				Current: int64(done),
				Total:   &tot,
			})
		}
	}
}

func (s *Service) observeAudit(ctx context.Context, rc *jobs.RunContext, id int64, done chan struct{}) jobs.RunResult {
	for {
		select {
		case <-done:
			return s.auditJobResult(context.Background(), id)
		case <-ctx.Done():
			if !rc.CancelRequested() {
				// Daemon stopping: leave the audit row running and the job
				// Running so the restarted daemon resumes remaining chunks.
				return jobs.RunResult{}
			}
			s.mu.Lock()
			s.activeCanceled = true
			stop := s.activeStop
			s.mu.Unlock()
			if stop != nil {
				stop()
			}
			<-done
			return jobs.RunResult{
				State:       jobs.StateCanceled,
				OutcomeCode: "canceled",
				ErrorCode:   "canceled",
				Error:       "Canceled by request.",
				Links: &jobs.JobLinks{
					FeatureRecordKind: "security_audit",
					FeatureRecordID:   strconv.FormatInt(id, 10),
					FeaturePath:       auditPath,
				},
			}
		}
	}
}

func (s *Service) auditJobResult(ctx context.Context, id int64) jobs.RunResult {
	links := &jobs.JobLinks{
		FeatureRecordKind: "security_audit",
		FeatureRecordID:   strconv.FormatInt(id, 10),
		FeaturePath:       auditPath,
	}
	a, err := s.Get(ctx, id)
	if err != nil {
		return jobs.RunResult{
			State:       jobs.StateUnknown,
			OutcomeCode: "unknown",
			ErrorCode:   "unknown",
			Error:       "security audit record is no longer present",
			Links:       links,
		}
	}
	var prog *jobs.JobProgress
	if a.Progress.Total > 0 {
		tot := int64(a.Progress.Total)
		prog = &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(a.Progress.Done), Total: &tot}
	}
	var step *string
	if a.Progress.Current != "" {
		st := a.Progress.Current
		step = &st
	}
	switch a.Result {
	case ResultDone:
		st := string(areaSummary)
		return jobs.RunResult{
			State:       jobs.StateCompleted,
			OutcomeCode: string(ResultDone),
			Step:        &st,
			Progress:    prog,
			Links:       links,
		}
	case ResultPartial:
		st := string(areaSummary)
		return jobs.RunResult{
			State:       jobs.StatePartiallyCompleted,
			OutcomeCode: string(ResultPartial),
			Step:        &st,
			Progress:    prog,
			ErrorCode:   string(ResultPartial),
			Error:       "Some areas could not be audited.",
			Links:       links,
		}
	case ResultFailed:
		msg := a.Error
		if msg == "" {
			msg = "security audit failed"
		}
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: string(ResultFailed),
			Step:        step,
			Progress:    prog,
			ErrorCode:   string(ResultFailed),
			Error:       msg,
			Links:       links,
		}
	default:
		// Still running (daemon stopped before completion).
		return jobs.RunResult{}
	}
}

func (s *Service) reconcileAuditJob(ctx context.Context, job jobs.Job, rebooted bool) jobs.ReconcileDecision {
	var auditID int64
	if job.Links.FeatureRecordKind == "security_audit" && job.Links.FeatureRecordID != "" {
		auditID, _ = strconv.ParseInt(job.Links.FeatureRecordID, 10, 64)
	}
	// If audit.Resume already picked up this audit on startup, adopt it as the
	// single owner without starting a duplicate audit.
	s.mu.Lock()
	activeID := s.activeID
	activeDone := s.activeDone
	s.mu.Unlock()

	if auditID > 0 && activeID == auditID && activeDone != nil {
		return jobs.ReconcileDecision{
			Action: jobs.ReconcileActionAdopt,
			Attach: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
				s.mu.Lock()
				if s.activeID == auditID {
					s.activeJobID = rc.Job.ID
					s.attachStepHookLocked(rc)
				}
				s.mu.Unlock()
				return s.observeAudit(ctx, rc, auditID, activeDone)
			},
		}
	}
	// If the audit row already reached a terminal state, finish the job from it.
	if auditID > 0 {
		if a, err := s.Get(ctx, auditID); err == nil && a.Result != ResultRunning {
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: s.auditJobResult(ctx, auditID),
			}
		}
	}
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

package power

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
)

// Job actions registered by the power package for deferred host power actions.
const (
	JobActionReboot   = "power.reboot"
	JobActionPowerOff = "power.poweroff"

	powerDedupeKey = "host:power"
)

// UseJobs connects deferred power actions and affected-job inspection to the
// durable Jobs queue.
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
	register := func(action string, pa PowerAction, holdDetail string) {
		j.RegisterAction(action, jobs.ActionHandler{
			Feature:                 "system",
			RequiredScope:           httpx.ScopeOperator,
			ReconcilePolicy:         jobs.ReconcileReconnect,
			CancellableWhileRunning: false,
			Retryable:               false,
			AllowedPayloadKeys:      []string{"action", "thaw", "boot_id"},
			WaitForJobs: func(_ jobs.JobInitiator, _ map[string]any) *jobs.JobWait {
				return &jobs.JobWait{
					Code:   "power_hold",
					Detail: holdDetail,
				}
			},
			Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
				return s.validateDeferredPower(ctx, pa, req.Payload)
			},
			Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
				return s.runDeferredPower(ctx, rc, pa)
			},
			Reconcile: func(_ context.Context, _ jobs.Job, _ map[string]any, rebooted bool) jobs.ReconcileDecision {
				if rebooted {
					return jobs.ReconcileDecision{
						Action: jobs.ReconcileActionFinish,
						Result: jobs.RunResult{
							State:       jobs.StateCompleted,
							OutcomeCode: string(pa),
						},
					}
				}
				return jobs.ReconcileDecision{
					Action:    jobs.ReconcileActionInterrupt,
					ErrorCode: "interrupted",
					Error:     "Interrupted by daemon restart.",
				}
			},
		})
	}

	register(JobActionReboot, Reboot, "Held while waiting for active jobs before reboot.")
	register(JobActionPowerOff, PowerOff, "Held while waiting for active jobs before shutdown.")
}

func (s *Service) validateDeferredPower(ctx context.Context, a PowerAction, payload map[string]any) error {
	if a != Reboot && a != PowerOff {
		return &jobs.ValidationError{Code: "invalid_action", Message: "action must be reboot or poweroff", Status: 400}
	}
	// If the host already rebooted into a new boot_id, let Run complete cleanly
	// as already_rebooted rather than failing or rebooting a second time.
	if bootID, _ := payload["boot_id"].(string); bootID != "" && bootID != s.bootID {
		return nil
	}
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	if running {
		return &jobs.ValidationError{Code: "shutting_down", Message: "the host is already shutting down", Status: 409}
	}
	thaw, _ := payload["thaw"].(bool)
	if !thaw {
		if frozen := s.stacks.Frozen(ctx); len(frozen) > 0 {
			return &jobs.ValidationError{
				Code:    "stacks_frozen",
				Message: fmt.Sprintf("frozen stacks lose what they hold: %s; thaw them first, or force to %s without thawing", strings.Join(frozen, ", "), a),
				Status:  409,
			}
		}
	}
	return nil
}

func (s *Service) runDeferredPower(ctx context.Context, rc *jobs.RunContext, a PowerAction) jobs.RunResult {
	if bootID, _ := rc.Payload["boot_id"].(string); bootID != "" && bootID != s.bootID {
		return jobs.RunResult{
			State:       jobs.StateCompleted,
			OutcomeCode: "already_rebooted",
		}
	}
	thaw, _ := rc.Payload["thaw"].(bool)
	if !thaw {
		if frozen := s.stacks.Frozen(ctx); len(frozen) > 0 {
			return jobs.RunResult{
				State:       jobs.StateFailed,
				OutcomeCode: "stacks_frozen",
				ErrorCode:   "stacks_frozen",
				Error:       fmt.Sprintf("frozen stacks lose what they hold: %s; thaw them first, or force to %s without thawing", strings.Join(frozen, ", "), a),
			}
		}
	}
	done, err := s.startPowerSequence(a, false, thaw)
	if err != nil {
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: "power_failed",
			ErrorCode:   "power_failed",
			Error:       err.Error(),
		}
	}
	select {
	case <-ctx.Done():
		// Daemon shutting down as part of the power action: leave the job
		// Running so the next boot's Reconcile marks it Completed.
		return jobs.RunResult{}
	case <-done:
		s.mu.Lock()
		phase, errMsg := s.st.Phase, s.st.Error
		s.mu.Unlock()
		if phase == PhaseFailed {
			return jobs.RunResult{
				State:       jobs.StateFailed,
				OutcomeCode: "power_failed",
				ErrorCode:   "power_failed",
				Error:       errMsg,
			}
		}
		// Sequence handed off to logind/systemctl; return Completed so the job
		// does not stay Running if logind is mocked in tests.
		return jobs.RunResult{
			State:       jobs.StateCompleted,
			OutcomeCode: string(a),
		}
	}
}

func isPowerJobAction(action string) bool {
	return action == JobActionReboot || action == JobActionPowerOff
}

func isHeldScheduledJob(j jobs.Job) bool {
	if j.State != jobs.StateQueued || j.Initiator.Kind != jobs.InitiatorSchedule || j.Wait == nil {
		return false
	}
	return j.Wait.Code == "power_hold" || j.Wait.Code == "update_hold"
}

func classifyJobImpact(feature, action string) (PowerImpact, PowerJobSeverity) {
	switch {
	case feature == "restore" || strings.HasPrefix(action, "restore."):
		return ImpactRestore, SeverityCritical
	case feature == "storage" || strings.HasPrefix(action, "storage."):
		return ImpactDiskOperation, SeverityCritical
	case feature == "backups" || strings.HasPrefix(action, "backup."):
		return ImpactBackup, SeverityWarning
	case feature == "updates" || strings.HasPrefix(action, "update."):
		return ImpactHostUpdate, SeverityWarning
	case feature == "stacks" || feature == "drafts" || strings.HasPrefix(action, "stack.") || strings.HasPrefix(action, "draft."):
		return ImpactStackOperation, SeverityWarning
	default:
		return ImpactOther, SeverityWarning
	}
}

func (s *Service) affectedJobs(ctx context.Context) []PowerAffectedJob {
	j := s.jobsService()
	if j == nil {
		return []PowerAffectedJob{}
	}
	resp, err := j.List(ctx, jobs.ListOptions{Filter: jobs.FilterActive, Limit: 100})
	if err != nil {
		return []PowerAffectedJob{}
	}
	out := []PowerAffectedJob{}
	for _, jb := range resp.Jobs {
		if isPowerJobAction(jb.Action) || isHeldScheduledJob(jb) {
			continue
		}
		impact, sev := classifyJobImpact(jb.Feature, jb.Action)
		label := jb.Target.Label
		if label == "" {
			label = jb.Target.ID
		}
		out = append(out, PowerAffectedJob{
			ID:          jb.ID,
			Feature:     jb.Feature,
			Action:      jb.Action,
			TargetLabel: label,
			State:       jb.State,
			Impact:      impact,
			Severity:    sev,
			CanCancel:   jb.CanCancel,
		})
	}
	return out
}

func (s *Service) deferredJob(ctx context.Context) *jobs.Job {
	j := s.jobsService()
	if j == nil {
		return nil
	}
	resp, err := j.List(ctx, jobs.ListOptions{Filter: jobs.FilterActive, Feature: "system", Limit: 20})
	if err != nil {
		return nil
	}
	for _, jb := range resp.Jobs {
		if jb.State == jobs.StateQueued && isPowerJobAction(jb.Action) {
			cp := jb
			return &cp
		}
	}
	return nil
}

func (s *Service) deferredStatus(ctx context.Context) *PowerDeferred {
	jb := s.deferredJob(ctx)
	if jb == nil {
		return nil
	}
	action := Reboot
	if jb.Action == JobActionPowerOff {
		action = PowerOff
	}
	return &PowerDeferred{
		Action:    action,
		JobID:     jb.ID,
		CreatedAt: jb.CreatedAt,
		Wait:      jb.Wait,
	}
}

// CancelDeferred cancels a reboot or poweroff that is waiting for active jobs
// to finish and releases its scheduled-job hold.
func (s *Service) CancelDeferred(ctx context.Context) error {
	j := s.jobsService()
	if j == nil {
		return httpx.NotFound("not_deferred", "no reboot or poweroff is waiting for active jobs")
	}
	jb := s.deferredJob(ctx)
	if jb == nil {
		return httpx.NotFound("not_deferred", "no reboot or poweroff is waiting for active jobs")
	}
	if _, err := j.Cancel(ctx, jb.ID); err != nil {
		if errors.Is(err, jobs.ErrAlreadyFinished) {
			return httpx.NotFound("not_deferred", "no reboot or poweroff is waiting for active jobs")
		}
		return err
	}
	return nil
}

// RequestWithOptions starts a reboot or poweroff immediately, or queues it to
// run once active jobs finish when waitForJobs is true.
func (s *Service) RequestWithOptions(ctx context.Context, a PowerAction, force, thaw, waitForJobs bool) error {
	if a != Reboot && a != PowerOff {
		return httpx.BadRequest("invalid_action", "action must be reboot or poweroff")
	}
	if force && waitForJobs {
		return httpx.BadRequest("invalid_request", "cannot combine force and wait_for_jobs")
	}
	if !waitForJobs {
		if force {
			// Operator chose an immediate forced action: cancel any waiting
			// deferred power action so it cannot fire later.
			_ = s.CancelDeferred(ctx)
		}
		return s.Request(ctx, a, force, thaw)
	}

	// Deferred path: keep existing safety checks for running shutdown & frozen stacks.
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	if running {
		return httpx.Conflict("shutting_down", "the host is already shutting down")
	}
	if !thaw {
		if frozen := s.stacks.Frozen(ctx); len(frozen) > 0 {
			return httpx.Conflict("stacks_frozen", "frozen stacks lose what they hold: %s; thaw them first, or force to %s without thawing", strings.Join(frozen, ", "), a)
		}
	}

	// If nothing is active right now, start immediately instead of deferring.
	affected := s.affectedJobs(ctx)
	busy := s.Busy(ctx)
	if len(affected) == 0 && len(busy) == 0 {
		return s.Request(ctx, a, false, thaw)
	}

	j := s.jobsService()
	if j == nil {
		return httpx.Conflict("busy", "%s would be interrupted; force to %s anyway", strings.Join(busy, ", "), a)
	}

	action := JobActionReboot
	if a == PowerOff {
		action = JobActionPowerOff
	}
	_, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature:   "system",
		Action:    action,
		Target:    jobs.JobTarget{Kind: "host", ID: "host", Label: "Host"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		Links: jobs.JobLinks{
			FeaturePath: "/settings/system",
		},
		DedupeKey: powerDedupeKey,
		Payload: map[string]any{
			"action":  string(a),
			"thaw":    thaw,
			"boot_id": s.bootID,
		},
	})
	if err != nil {
		if errors.Is(err, jobs.ErrDuplicateActive) {
			return httpx.Conflict("power_deferred", "a reboot or poweroff is already waiting for active jobs")
		}
		var ve *jobs.ValidationError
		if errors.As(err, &ve) {
			if ve.Status == 400 {
				return httpx.BadRequest(ve.Code, "%s", ve.Message)
			}
			return httpx.Conflict(ve.Code, "%s", ve.Message)
		}
		return err
	}
	return nil
}

package backups

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
)

// Job actions registered by the backups and restore features.
const (
	JobActionRun             = "backup.run"
	JobActionPreview         = "backup.preview"
	JobActionCheck           = "backup.check"
	JobActionRestoreStacks   = "restore.stacks"
	JobActionRestoreSettings = "restore.settings"
)

// UseJobs connects backups and restores to the durable Jobs queue and registers
// their action handlers. Destination probes, tests, browsing, and restore
// planning stay out of Jobs.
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

type pendingRestorePlan struct {
	op       *restoreOp
	destRow  store.BackupDestination
	prepared []preparedRestoreStack
}

type pendingSettingsRestore struct {
	req  ServerSettingsRestoreRequest
	done chan settingsRestoreOutcome
}

type settingsRestoreOutcome struct {
	res ServerSettingsRestore
	err error
}

func (s *Service) registerJobHandlers(j *jobs.Service) {
	// ── backup.run ────────────────────────────────────────────────────────
	j.RegisterAction(JobActionRun, jobs.ActionHandler{
		Feature:                 "backups",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileReconnect,
		CancellableWhileRunning: true,
		Retryable:               true,
		DefaultSteps:            []string{"prepare", "snapshots", "copy", "cleanup"},
		AllowedPayloadKeys:      []string{"backup_id", "trigger"},
		SecretValues: func(ctx context.Context, target jobs.JobTarget, payload map[string]any) []string {
			id := payloadInt64(payload, "backup_id", target.ID)
			return s.backupSecretValues(ctx, id)
		},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			id := payloadInt64(req.Payload, "backup_id", req.Target.ID)
			if id <= 0 {
				return &jobs.ValidationError{Code: "invalid_backup", Message: "backup_id is required", Status: 400}
			}
			b, err := s.backupRow(ctx, id)
			if err != nil {
				return mapBackupValidationError(err)
			}
			if _, err := s.buildPlan(ctx, b); err != nil {
				return mapBackupValidationError(err)
			}
			s.mu.Lock()
			down := s.goingDown
			s.mu.Unlock()
			if down {
				return mapBackupValidationError(ErrShuttingDown)
			}
			return nil
		},
		Locks: func(ctx context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			id := payloadInt64(req.Payload, "backup_id", req.Target.ID)
			return s.backupRunLocks(ctx, id, true)
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			id := payloadInt64(rc.Payload, "backup_id", rc.Job.Target.ID)
			trigger := payloadString(rc.Payload, "trigger", TriggerManual)
			if rc.Job.Initiator.Kind == jobs.InitiatorSchedule {
				trigger = TriggerCron
			} else if rc.Job.RetryOf != nil {
				trigger = TriggerManual
			}
			return s.runBackupJob(ctx, rc, id, trigger)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			id := payloadInt64(payload, "backup_id", job.Target.ID)
			return s.reconcileBackupRunJob(ctx, job, id, rebooted)
		},
	})

	// ── backup.preview ────────────────────────────────────────────────────
	j.RegisterAction(JobActionPreview, jobs.ActionHandler{
		Feature:                 "backups",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileReconnect,
		CancellableWhileRunning: true,
		Retryable:               true,
		DefaultSteps:            []string{"prepare", "compare"},
		AllowedPayloadKeys:      []string{"backup_id"},
		SecretValues: func(ctx context.Context, target jobs.JobTarget, payload map[string]any) []string {
			id := payloadInt64(payload, "backup_id", target.ID)
			return s.backupSecretValues(ctx, id)
		},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			id := payloadInt64(req.Payload, "backup_id", req.Target.ID)
			if id <= 0 {
				return &jobs.ValidationError{Code: "invalid_backup", Message: "backup_id is required", Status: 400}
			}
			b, err := s.backupRow(ctx, id)
			if err != nil {
				return mapBackupValidationError(err)
			}
			if _, err := s.previewPlan(ctx, b); err != nil {
				return mapBackupValidationError(err)
			}
			s.mu.Lock()
			down := s.goingDown
			s.mu.Unlock()
			if down {
				return mapBackupValidationError(ErrShuttingDown)
			}
			return nil
		},
		Locks: func(ctx context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			id := payloadInt64(req.Payload, "backup_id", req.Target.ID)
			return s.backupRunLocks(ctx, id, false)
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			id := payloadInt64(rc.Payload, "backup_id", rc.Job.Target.ID)
			return s.runBackupPreviewJob(ctx, rc, id)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			id := payloadInt64(payload, "backup_id", job.Target.ID)
			return s.reconcileBackupPreviewJob(ctx, job, id, rebooted)
		},
	})

	// ── backup.check ──────────────────────────────────────────────────────
	j.RegisterAction(JobActionCheck, jobs.ActionHandler{
		Feature:                 "backups",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileReconnect,
		CancellableWhileRunning: true,
		Retryable:               true,
		DefaultSteps:            []string{"check"},
		AllowedPayloadKeys:      []string{"destination_id"},
		SecretValues: func(ctx context.Context, target jobs.JobTarget, payload map[string]any) []string {
			destID := payloadInt64(payload, "destination_id", target.ID)
			return s.destinationSecretValues(ctx, []int64{destID})
		},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			destID := payloadInt64(req.Payload, "destination_id", req.Target.ID)
			if destID <= 0 {
				return &jobs.ValidationError{Code: "invalid_destination", Message: "destination_id is required", Status: 400}
			}
			row, err := s.destination(ctx, destID)
			if err != nil {
				return mapBackupValidationError(err)
			}
			if row.Kind != string(KindRestic) {
				return mapBackupValidationError(invalid("invalid_destination", "only a restic destination can be checked"))
			}
			if !destinationReady(row) {
				return mapBackupValidationError(fmt.Errorf("%w: confirm that the password of %s is saved first", ErrNotReady, row.Name))
			}
			s.mu.Lock()
			down := s.goingDown
			s.mu.Unlock()
			if down {
				return mapBackupValidationError(ErrShuttingDown)
			}
			return nil
		},
		Locks: func(ctx context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			destID := payloadInt64(req.Payload, "destination_id", req.Target.ID)
			name := req.Target.Label
			if row, err := s.destination(ctx, destID); err == nil {
				name = row.Name
			}
			return []jobs.Lock{{
				Key:        fmt.Sprintf("backup-destination:%d", destID),
				WaitCode:   "backup_destination_busy",
				WaitDetail: fmt.Sprintf("Waiting for backup destination %s.", name),
			}}, nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			destID := payloadInt64(rc.Payload, "destination_id", rc.Job.Target.ID)
			return s.runCheckDestinationJob(ctx, rc, destID)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			destID := payloadInt64(payload, "destination_id", job.Target.ID)
			return s.reconcileCheckDestinationJob(ctx, job, destID, rebooted)
		},
	})

	// ── restore.stacks ────────────────────────────────────────────────────
	// Never replayed after restart or reboot; Retryable is false so manual
	// review of per-stack outcomes is always required before starting a new restore.
	j.RegisterAction(JobActionRestoreStacks, jobs.ActionHandler{
		Feature:                 "restore",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileInterrupt,
		CancellableWhileRunning: true,
		Retryable:               false,
		DefaultSteps:            []string{"preparing", "restoring_data", "installing", "starting", "running_hook"},
		AllowedPayloadKeys:      []string{"destination_id", "server_id", "restore_op_id", "stacks"},
		SecretValues: func(ctx context.Context, target jobs.JobTarget, payload map[string]any) []string {
			destID := payloadInt64(payload, "destination_id", target.ID)
			return s.destinationSecretValues(ctx, []int64{destID})
		},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			destID := payloadInt64(req.Payload, "destination_id", req.Target.ID)
			if destID <= 0 {
				return &jobs.ValidationError{Code: "invalid_destination", Message: "destination_id is required", Status: 400}
			}
			row, err := s.destination(ctx, destID)
			if err != nil {
				return mapBackupValidationError(err)
			}
			if row.Kind != string(KindRestic) {
				return mapBackupValidationError(invalid("invalid_destination", "only a restic destination can be restored"))
			}
			opID := payloadInt64(req.Payload, "restore_op_id", "")
			if opID > 0 {
				s.mu.Lock()
				_, ok := s.pendingRestores[opID]
				s.mu.Unlock()
				if !ok {
					return &jobs.ValidationError{
						Code:    "restore_review_required",
						Message: "Interrupted restore requires manual review before starting a new restore.",
						Status:  409,
					}
				}
			}
			return nil
		},
		Locks: func(ctx context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			destID := payloadInt64(req.Payload, "destination_id", req.Target.ID)
			name := req.Target.Label
			if row, err := s.destination(ctx, destID); err == nil {
				name = row.Name
			}
			locks := []jobs.Lock{
				{
					Key:        "backup:restore",
					WaitCode:   "restore_busy",
					WaitDetail: "Waiting for another restore operation to finish.",
				},
				{
					Key:        fmt.Sprintf("backup-destination:%d", destID),
					WaitCode:   "backup_destination_busy",
					WaitDetail: fmt.Sprintf("Waiting for backup destination %s.", name),
				},
			}
			for _, st := range payloadStringSlice(req.Payload, "stacks") {
				if st != "" {
					locks = append(locks, jobs.Lock{
						Key:        "stack:" + st,
						WaitCode:   "stack_busy",
						WaitDetail: fmt.Sprintf("Waiting for stack %s.", st),
					})
				}
			}
			return locks, nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			return s.runRestoreStacksJob(ctx, rc)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			return s.reconcileRestoreStacksJob(ctx, job, payload, rebooted)
		},
	})

	// ── restore.settings ──────────────────────────────────────────────────
	// Never replayed after restart or reboot; manual review required before retry.
	j.RegisterAction(JobActionRestoreSettings, jobs.ActionHandler{
		Feature:                 "restore",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileInterrupt,
		CancellableWhileRunning: false,
		Retryable:               false,
		DefaultSteps:            []string{"read_snapshot", "apply_sections"},
		AllowedPayloadKeys:      []string{"destination_id", "snapshot", "sections", "pending_id"},
		SecretValues: func(ctx context.Context, target jobs.JobTarget, payload map[string]any) []string {
			destID := payloadInt64(payload, "destination_id", target.ID)
			return s.destinationSecretValues(ctx, []int64{destID})
		},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			destID := payloadInt64(req.Payload, "destination_id", req.Target.ID)
			if destID <= 0 {
				return &jobs.ValidationError{Code: "invalid_destination", Message: "destination_id is required", Status: 400}
			}
			row, err := s.destination(ctx, destID)
			if err != nil {
				return mapBackupValidationError(err)
			}
			if row.Kind != string(KindRestic) {
				return mapBackupValidationError(invalid("invalid_destination", "only a restic destination can be restored"))
			}
			pid := payloadInt64(req.Payload, "pending_id", "")
			if pid > 0 {
				s.mu.Lock()
				_, ok := s.pendingSettings[pid]
				s.mu.Unlock()
				if !ok {
					return &jobs.ValidationError{
						Code:    "restore_review_required",
						Message: "Interrupted settings restore requires manual review before starting a new restore.",
						Status:  409,
					}
				}
			}
			return nil
		},
		Locks: func(ctx context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			destID := payloadInt64(req.Payload, "destination_id", req.Target.ID)
			name := req.Target.Label
			if row, err := s.destination(ctx, destID); err == nil {
				name = row.Name
			}
			return []jobs.Lock{
				{
					Key:        "backup:restore",
					WaitCode:   "restore_busy",
					WaitDetail: "Waiting for another restore operation to finish.",
				},
				{
					Key:        fmt.Sprintf("backup-destination:%d", destID),
					WaitCode:   "backup_destination_busy",
					WaitDetail: fmt.Sprintf("Waiting for backup destination %s.", name),
				},
			}, nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			return s.runRestoreSettingsJob(ctx, rc)
		},
		Reconcile: func(_ context.Context, _ jobs.Job, _ map[string]any, rebooted bool) jobs.ReconcileDecision {
			msg := "Interrupted by daemon restart. Review restored settings before retrying."
			if rebooted {
				msg = "Interrupted by host reboot. Review restored settings before retrying."
			}
			return jobs.ReconcileDecision{
				Action:    jobs.ReconcileActionInterrupt,
				ErrorCode: "interrupted",
				Error:     msg,
			}
		},
	})
}

func (s *Service) backupRunLocks(ctx context.Context, id int64, includeRestic bool) ([]jobs.Lock, error) {
	b, err := s.backupRow(ctx, id)
	if err != nil {
		return nil, mapBackupValidationError(err)
	}
	locks := []jobs.Lock{{
		Key:        fmt.Sprintf("backup:%d", id),
		WaitCode:   "backup_busy",
		WaitDetail: fmt.Sprintf("Waiting for another run of backup %s.", b.Name),
	}}
	targets, err := s.q.ListBackupTargetsOf(ctx, id)
	if err != nil {
		return nil, err
	}
	destIDs := make([]int64, 0, len(targets))
	for _, t := range targets {
		destIDs = append(destIDs, t.DestinationID)
	}
	for _, destID := range uniqueSorted(destIDs) {
		row, err := s.destination(ctx, destID)
		if err != nil {
			continue
		}
		if !includeRestic && row.Kind == string(KindRestic) {
			continue
		}
		locks = append(locks, jobs.Lock{
			Key:        fmt.Sprintf("backup-destination:%d", destID),
			WaitCode:   "backup_destination_busy",
			WaitDetail: fmt.Sprintf("Waiting for backup destination %s.", row.Name),
		})
	}
	return locks, nil
}

func (s *Service) backupSecretValues(ctx context.Context, backupID int64) []string {
	if backupID <= 0 {
		return nil
	}
	targets, err := s.q.ListBackupTargetsOf(ctx, backupID)
	if err != nil {
		return nil
	}
	ids := make([]int64, 0, len(targets))
	for _, t := range targets {
		ids = append(ids, t.DestinationID)
	}
	return s.destinationSecretValues(ctx, ids)
}

func (s *Service) destinationSecretValues(ctx context.Context, destIDs []int64) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) >= 4 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, id := range uniqueSorted(destIDs) {
		if id <= 0 {
			continue
		}
		row, err := s.destination(ctx, id)
		if err != nil {
			continue
		}
		sec, err := s.open(row)
		if err != nil {
			continue
		}
		add(sec.SecretAccessKey)
		add(sec.Password)
		for _, v := range sec.Env {
			add(v)
		}
	}
	return out
}

// TriggerWithJob starts or queues a backup run and returns both its backup_runs
// ID (0 if still queued behind a busy destination) and durable job ID (nil when
// Jobs is not wired).
func (s *Service) TriggerWithJob(ctx context.Context, id int64, trigger string) (int64, *int64, error) {
	j := s.jobsService()
	if j == nil {
		runID, err := s.Trigger(ctx, id, trigger)
		return runID, nil, err
	}
	b, err := s.backupRow(ctx, id)
	if err != nil {
		return 0, nil, err
	}
	if _, err := s.buildPlan(ctx, b); err != nil {
		return 0, nil, err
	}
	var init jobs.JobInitiator
	if trigger == TriggerCron {
		init = jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: b.Name}
	} else {
		init = jobs.JobInitiator{Kind: jobs.InitiatorOperator}
	}

	job, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature:   "backups",
		Action:    JobActionRun,
		Target:    jobs.JobTarget{Kind: "backup", ID: strconv.FormatInt(id, 10), Label: b.Name},
		Initiator: init,
		Links: jobs.JobLinks{
			FeaturePath: backupPath(id, 0),
			LogUnit:     unitName(id),
		},
		DedupeKey:  fmt.Sprintf("backup:%d", id),
		ProblemKey: problemKey(id),
		Payload: map[string]any{
			"backup_id": id,
			"trigger":   trigger,
		},
	})
	if err != nil {
		if errors.Is(err, jobs.ErrDuplicateActive) {
			return 0, nil, fmt.Errorf("%w: %s", ErrAlreadyRunning, b.Name)
		}
		return 0, nil, unwrapBackupValidationError(err)
	}
	runID := s.waitBackupRunID(ctx, j, job.ID)
	jid := job.ID
	return runID, &jid, nil
}

func (s *Service) waitBackupRunID(ctx context.Context, j *jobs.Service, jobID int64) int64 {
	parseID := func(jb jobs.Job) int64 {
		if jb.Links.FeatureRecordKind == "backup_run" && jb.Links.FeatureRecordID != "" {
			if n, err := strconv.ParseInt(jb.Links.FeatureRecordID, 10, 64); err == nil && n > 0 {
				return n
			}
		}
		return 0
	}
	cur, ch, cancel, err := j.SubscribeJob(ctx, jobID)
	if err != nil {
		return 0
	}
	defer cancel()
	if id := parseID(cur); id > 0 {
		return id
	}
	if cur.State.IsTerminal() || (cur.State == jobs.StateQueued && cur.Wait != nil && cur.Wait.Code != "") {
		return 0
	}
	deadline := time.NewTimer(250 * time.Millisecond)
	defer deadline.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-deadline.C:
			return 0
		case ev, ok := <-ch:
			if !ok {
				return 0
			}
			if ev.Job.ID != jobID {
				continue
			}
			if id := parseID(ev.Job); id > 0 {
				return id
			}
			if ev.Job.State.IsTerminal() || (ev.Job.State == jobs.StateQueued && ev.Job.Wait != nil && ev.Job.Wait.Code != "") {
				return 0
			}
		}
	}
}

func (s *Service) runBackupJob(ctx context.Context, rc *jobs.RunContext, id int64, trigger string) jobs.RunResult {
	b, err := s.backupRow(ctx, id)
	if err != nil {
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "unknown_backup", Error: err.Error()}
	}
	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return jobs.RunResult{State: jobs.StateInterrupted, OutcomeCode: "interrupted", ErrorCode: "interrupted", Error: "Interrupted by host shutdown."}
	}
	if _, busy := s.running[id]; busy {
		s.mu.Unlock()
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "already_running", ErrorCode: "already_running", Error: fmt.Sprintf("%s is already running", b.Name)}
	}
	s.running[id] = 0
	doneCh := make(chan struct{})
	s.runDone[id] = doneCh
	base := s.base
	if base == nil {
		base = context.Background()
	}
	s.mu.Unlock()

	run := store.BackupRun{BackupID: &id, BackupName: b.Name, Trigger: trigger, StartedAt: s.now().UnixMilli(), Result: ResultRunning}
	run.ID, err = s.q.InsertBackupRun(context.Background(), store.InsertBackupRunParams{
		BackupID: &id, BackupName: b.Name, Trigger: trigger, StartedAt: run.StartedAt,
	})
	if err != nil {
		s.release(id)
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "record_failed", Error: err.Error()}
	}
	s.mu.Lock()
	s.running[id] = run.ID
	s.mu.Unlock()

	prepStep := "prepare"
	_ = rc.UpdateProgress(context.Background(), jobs.ProgressUpdate{
		Links: &jobs.JobLinks{
			FeatureRecordKind: "backup_run",
			FeatureRecordID:   strconv.FormatInt(run.ID, 10),
			FeaturePath:       backupPath(id, run.ID),
			LogUnit:           unitName(id),
		},
		Step: &prepStep,
	})

	if err := s.q.DeleteBackupPreview(context.Background(), id); err != nil {
		s.log.Warn("remove the backup's preview", "backup", b.Name, "error", err)
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.release(id)
		unlock, ok := s.start(base, run, b)
		if unlock != nil {
			defer unlock()
		}
		if ok {
			s.watch(base, run)
		}
	}()

	return s.followBackupRun(ctx, rc, id, run.ID, doneCh)
}

func (s *Service) followBackupRun(ctx context.Context, rc *jobs.RunContext, backupID, runID int64, doneCh <-chan struct{}) jobs.RunResult {
	pollEvery := s.pollEvery
	if pollEvery <= 0 || pollEvery > 2*time.Second {
		pollEvery = 2 * time.Second
	}
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()

	var lastStep string
	var lastCur, lastTotal int64
	var lastKind jobs.JobProgressKind

	syncProgress := func() {
		var upd jobs.ProgressUpdate
		steps := s.loadSteps(context.Background(), runID)
		step := activeBackupStep(steps)
		if step != "" && step != lastStep {
			lastStep = step
			st := step
			upd.Step = &st
		}
		if st, err := runfile.ReadState(s.statePath(runID)); err == nil && st.Progress != nil {
			p := backupProgressFromRunfile(st.Progress)
			if p != nil {
				tot := int64(-1)
				if p.Total != nil {
					tot = *p.Total
				}
				if p.Kind != lastKind || p.Current != lastCur || tot != lastTotal {
					lastKind, lastCur, lastTotal = p.Kind, p.Current, tot
					upd.Progress = p
				}
			}
		}
		if upd.Step != nil || upd.Progress != nil {
			rc.ReportProgress(upd)
		}
	}

	cancelForwarded := false
	for {
		select {
		case <-doneCh:
			return s.backupRunResultFromDB(context.Background(), backupID, runID)
		case <-tick.C:
			syncProgress()
		case <-ctx.Done():
			if !rc.CancelRequested() {
				// Daemon shutting down: leave the runner unit and job Running
				// so the next startup adopts them cleanly.
				return jobs.RunResult{}
			}
			if !cancelForwarded {
				cancelForwarded = true
				_ = s.Cancel(context.Background(), backupID)
			}
			select {
			case <-doneCh:
				return s.backupRunResultFromDB(context.Background(), backupID, runID)
			case <-time.After(haltWatchWait):
				return s.backupRunResultFromDB(context.Background(), backupID, runID)
			}
		}
	}
}

func (s *Service) backupRunResultFromDB(ctx context.Context, backupID, runID int64) jobs.RunResult {
	row, err := s.q.GetBackupRun(ctx, runID)
	if err != nil {
		return jobs.RunResult{
			State:       jobs.StateUnknown,
			OutcomeCode: ResultUnknown,
			ErrorCode:   ResultUnknown,
			Error:       "could not read backup run outcome",
		}
	}
	var prog *jobs.JobProgress
	if row.Bytes > 0 {
		t := row.Bytes
		prog = &jobs.JobProgress{Kind: jobs.ProgressBytes, Current: row.Bytes, Total: &t}
	} else if row.Files > 0 {
		t := row.Files
		prog = &jobs.JobProgress{Kind: jobs.ProgressFiles, Current: row.Files, Total: &t}
	}
	links := &jobs.JobLinks{
		FeatureRecordKind: "backup_run",
		FeatureRecordID:   strconv.FormatInt(runID, 10),
		FeaturePath:       backupPath(backupID, runID),
		LogUnit:           unitName(backupID),
	}
	pk := problemKey(backupID)
	step := "cleanup"
	switch row.Result {
	case ResultSuccess:
		return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: ResultSuccess, Step: &step, Progress: prog, Links: links, ProblemKey: &pk}
	case ResultPartial:
		return jobs.RunResult{State: jobs.StatePartiallyCompleted, OutcomeCode: ResultPartial, Step: &step, Progress: prog, ErrorCode: ResultPartial, Error: row.Error, Links: links, ProblemKey: &pk}
	case ResultCancelled:
		return jobs.RunResult{State: jobs.StateCanceled, OutcomeCode: ResultCancelled, Step: &step, Progress: prog, ErrorCode: "canceled", Error: row.Error, Links: links, ProblemKey: &pk}
	case ResultUnknown:
		return jobs.RunResult{State: jobs.StateUnknown, OutcomeCode: ResultUnknown, Step: &step, Progress: prog, ErrorCode: ResultUnknown, Error: row.Error, Links: links, ProblemKey: &pk}
	default:
		msg := row.Error
		if msg == "" {
			msg = "backup run failed"
		}
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: ResultFailure, Step: &step, Progress: prog, ErrorCode: ResultFailure, Error: msg, Links: links, ProblemKey: &pk}
	}
}

func (s *Service) reconcileBackupRunJob(ctx context.Context, job jobs.Job, backupID int64, rebooted bool) jobs.ReconcileDecision {
	var runID int64
	if job.Links.FeatureRecordKind == "backup_run" && job.Links.FeatureRecordID != "" {
		runID, _ = strconv.ParseInt(job.Links.FeatureRecordID, 10, 64)
	}
	if runID > 0 {
		if row, err := s.q.GetBackupRun(ctx, runID); err == nil {
			if row.Result != ResultRunning {
				return jobs.ReconcileDecision{
					Action: jobs.ReconcileActionFinish,
					Result: s.backupRunResultFromDB(ctx, backupID, runID),
				}
			}
			// Single adoption owner: check if backups.adoptRunning adopted this run.
			s.mu.Lock()
			adoptedRunID := s.running[backupID]
			isPreview := s.previewing[backupID]
			doneCh := s.runDone[backupID]
			s.mu.Unlock()
			if !rebooted && !isPreview && adoptedRunID == runID && doneCh != nil {
				return jobs.ReconcileDecision{
					Action: jobs.ReconcileActionAdopt,
					Attach: func(attachCtx context.Context, rc *jobs.RunContext) jobs.RunResult {
						return s.followBackupRun(attachCtx, rc, backupID, runID, doneCh)
					},
				}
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

func (s *Service) enqueuePreviewJob(ctx context.Context, id int64) error {
	b, err := s.backupRow(ctx, id)
	if err != nil {
		return err
	}
	if _, err := s.previewPlan(ctx, b); err != nil {
		return err
	}
	j := s.jobsService()
	_, err = j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature: "backups",
		Action:  JobActionPreview,
		Target:  jobs.JobTarget{Kind: "backup", ID: strconv.FormatInt(id, 10), Label: b.Name},
		Links: jobs.JobLinks{
			FeaturePath: backupPath(id, 0),
			LogUnit:     unitName(id),
		},
		DedupeKey: fmt.Sprintf("backup-preview:%d", id),
		Payload:   map[string]any{"backup_id": id},
	})
	if err != nil {
		if errors.Is(err, jobs.ErrDuplicateActive) {
			return fmt.Errorf("%w: %s", ErrAlreadyRunning, b.Name)
		}
		return unwrapBackupValidationError(err)
	}
	return nil
}

func (s *Service) runBackupPreviewJob(ctx context.Context, rc *jobs.RunContext, id int64) jobs.RunResult {
	b, err := s.backupRow(ctx, id)
	if err != nil {
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "unknown_backup", Error: err.Error()}
	}
	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return jobs.RunResult{State: jobs.StateInterrupted, OutcomeCode: "interrupted", ErrorCode: "interrupted", Error: "Interrupted by host shutdown."}
	}
	if _, busy := s.running[id]; busy {
		s.mu.Unlock()
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "already_running", ErrorCode: "already_running", Error: fmt.Sprintf("%s is already running", b.Name)}
	}
	s.running[id] = 0
	s.previewing[id] = true
	doneCh := make(chan struct{})
	s.runDone[id] = doneCh
	base := s.base
	if base == nil {
		base = context.Background()
	}
	s.mu.Unlock()

	started := s.now()
	if err := s.q.StartBackupPreview(context.Background(), store.StartBackupPreviewParams{BackupID: id, StartedAt: started.UnixMilli()}); err != nil {
		s.release(id)
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "record_failed", Error: err.Error()}
	}
	recID := fmt.Sprintf("%d:%d", id, started.UnixMilli())
	prepStep := "prepare"
	_ = rc.UpdateProgress(context.Background(), jobs.ProgressUpdate{
		Links: &jobs.JobLinks{FeatureRecordKind: "backup_preview", FeatureRecordID: recID},
		Step:  &prepStep,
	})

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.release(id)
		if s.startPreview(base, b) {
			s.watchPreview(base, id, started)
		}
	}()

	return s.followBackupPreview(ctx, rc, id, recID, doneCh)
}

func (s *Service) followBackupPreview(ctx context.Context, rc *jobs.RunContext, backupID int64, recID string, doneCh <-chan struct{}) jobs.RunResult {
	pollEvery := s.pollEvery
	if pollEvery <= 0 || pollEvery > 2*time.Second {
		pollEvery = 2 * time.Second
	}
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	compareStep := "compare"
	rc.ReportProgress(jobs.ProgressUpdate{Step: &compareStep})

	var lastCur, lastTotal int64
	cancelForwarded := false
	for {
		select {
		case <-doneCh:
			return s.backupPreviewResultFromDB(context.Background(), backupID, recID)
		case <-tick.C:
			if st, err := runfile.ReadState(s.previewStatePath(backupID)); err == nil && st.Progress != nil {
				if p := backupProgressFromRunfile(st.Progress); p != nil {
					tot := int64(-1)
					if p.Total != nil {
						tot = *p.Total
					}
					if p.Current != lastCur || tot != lastTotal {
						lastCur, lastTotal = p.Current, tot
						rc.ReportProgress(jobs.ProgressUpdate{Progress: p})
					}
				}
			}
		case <-ctx.Done():
			if !rc.CancelRequested() {
				return jobs.RunResult{}
			}
			if !cancelForwarded {
				cancelForwarded = true
				_ = s.Cancel(context.Background(), backupID)
			}
			select {
			case <-doneCh:
				return s.backupPreviewResultFromDB(context.Background(), backupID, recID)
			case <-time.After(haltWatchWait):
				return s.backupPreviewResultFromDB(context.Background(), backupID, recID)
			}
		}
	}
}

func (s *Service) backupPreviewResultFromDB(ctx context.Context, backupID int64, recID string) jobs.RunResult {
	row, err := s.q.GetBackupPreview(ctx, backupID)
	if err != nil {
		return jobs.RunResult{State: jobs.StateUnknown, OutcomeCode: ResultUnknown, ErrorCode: ResultUnknown, Error: "could not read preview outcome"}
	}
	step := "compare"
	links := &jobs.JobLinks{
		FeatureRecordKind: "backup_preview",
		FeatureRecordID:   recID,
		FeaturePath:       backupPath(backupID, 0),
		LogUnit:           unitName(backupID),
	}
	switch row.Result {
	case ResultSuccess:
		return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: ResultSuccess, Step: &step, Links: links}
	case ResultPartial:
		return jobs.RunResult{State: jobs.StatePartiallyCompleted, OutcomeCode: ResultPartial, Step: &step, ErrorCode: ResultPartial, Error: row.Error, Links: links}
	case ResultCancelled:
		return jobs.RunResult{State: jobs.StateCanceled, OutcomeCode: ResultCancelled, Step: &step, ErrorCode: "canceled", Error: row.Error, Links: links}
	case ResultUnknown:
		return jobs.RunResult{State: jobs.StateUnknown, OutcomeCode: ResultUnknown, Step: &step, ErrorCode: ResultUnknown, Error: row.Error, Links: links}
	default:
		msg := row.Error
		if msg == "" {
			msg = "backup preview failed"
		}
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: ResultFailure, Step: &step, ErrorCode: ResultFailure, Error: msg, Links: links}
	}
}

func (s *Service) reconcileBackupPreviewJob(ctx context.Context, job jobs.Job, backupID int64, rebooted bool) jobs.ReconcileDecision {
	if row, err := s.q.GetBackupPreview(ctx, backupID); err == nil {
		if row.Result != ResultRunning {
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: s.backupPreviewResultFromDB(ctx, backupID, job.Links.FeatureRecordID),
			}
		}
		s.mu.Lock()
		isPreview := s.previewing[backupID]
		doneCh := s.runDone[backupID]
		s.mu.Unlock()
		if !rebooted && isPreview && doneCh != nil {
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionAdopt,
				Attach: func(attachCtx context.Context, rc *jobs.RunContext) jobs.RunResult {
					return s.followBackupPreview(attachCtx, rc, backupID, job.Links.FeatureRecordID, doneCh)
				},
			}
		}
	}
	msg := "Interrupted by daemon restart."
	if rebooted {
		msg = "Interrupted by host reboot."
	}
	return jobs.ReconcileDecision{Action: jobs.ReconcileActionInterrupt, ErrorCode: "interrupted", Error: msg}
}

func (s *Service) enqueueCheckDestinationJob(ctx context.Context, id int64, scheduled bool) (DestinationCheck, error) {
	row, err := s.destination(ctx, id)
	if err != nil {
		return DestinationCheck{}, err
	}
	if row.Kind != string(KindRestic) {
		return DestinationCheck{}, invalid("invalid_destination", "only a restic destination can be checked")
	}
	if !destinationReady(row) {
		return DestinationCheck{}, fmt.Errorf("%w: confirm that the password of %s is saved first", ErrNotReady, row.Name)
	}
	init := jobs.JobInitiator{Kind: jobs.InitiatorOperator}
	if scheduled {
		init = jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "repository-check"}
	}
	j := s.jobsService()
	job, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature:   "backups",
		Action:    JobActionCheck,
		Target:    jobs.JobTarget{Kind: "destination", ID: strconv.FormatInt(id, 10), Label: row.Name},
		Initiator: init,
		Links: jobs.JobLinks{
			FeaturePath: "/backups#destinations",
			LogUnit:     checkUnitName(id),
		},
		DedupeKey:  fmt.Sprintf("backup-check:%d", id),
		ProblemKey: destCheckKey(id),
		Payload:    map[string]any{"destination_id": id},
	})
	if err != nil {
		if errors.Is(err, jobs.ErrDuplicateActive) {
			return DestinationCheck{}, fmt.Errorf("%w: %s", ErrAlreadyRunning, row.Name)
		}
		return DestinationCheck{}, unwrapBackupValidationError(err)
	}
	jid := job.ID
	return DestinationCheck{StartedAt: s.now().UTC(), Result: DestinationCheckRunning, JobId: &jid}, nil
}

func (s *Service) runCheckDestinationJob(ctx context.Context, rc *jobs.RunContext, id int64) jobs.RunResult {
	row, err := s.destination(ctx, id)
	if err != nil {
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "unknown_destination", Error: err.Error()}
	}
	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return jobs.RunResult{State: jobs.StateInterrupted, OutcomeCode: "interrupted", ErrorCode: "interrupted", Error: "Interrupted by host shutdown."}
	}
	if s.checking[id] {
		s.mu.Unlock()
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "already_running", ErrorCode: "already_running", Error: fmt.Sprintf("%s check is already running", row.Name)}
	}
	s.checking[id] = true
	doneCh := make(chan struct{})
	s.checkDone[id] = doneCh
	base := s.base
	if base == nil {
		base = context.Background()
	}
	s.mu.Unlock()

	started := s.now()
	if err := s.q.StartBackupDestinationCheck(context.Background(), store.StartBackupDestinationCheckParams{
		DestinationID: id, StartedAt: started.UnixMilli(),
	}); err != nil {
		s.releaseCheck(id)
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "record_failed", Error: err.Error()}
	}
	recID := fmt.Sprintf("%d:%d", id, started.UnixMilli())
	checkStep := "check"
	_ = rc.UpdateProgress(context.Background(), jobs.ProgressUpdate{
		Links: &jobs.JobLinks{FeatureRecordKind: "backup_destination_check", FeatureRecordID: recID},
		Step:  &checkStep,
	})

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.releaseCheck(id)
		unlock, name, ok := s.startCheck(base, id, row.Name)
		if unlock != nil {
			defer unlock()
		}
		if ok {
			s.watchCheck(base, id, name, started)
		}
	}()

	return s.followCheckDestination(ctx, rc, id, recID, doneCh)
}

func (s *Service) cancelDestinationCheck(ctx context.Context, id int64) {
	s.mu.Lock()
	s.checkStopped[id] = true
	cancel := s.checkCancel[id]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	_ = s.stopUnit(context.WithoutCancel(ctx), checkUnitName(id))
}

func (s *Service) followCheckDestination(ctx context.Context, rc *jobs.RunContext, destID int64, recID string, doneCh <-chan struct{}) jobs.RunResult {
	cancelForwarded := false
	for {
		select {
		case <-doneCh:
			return s.checkDestinationResultFromDB(context.Background(), destID, recID)
		case <-ctx.Done():
			if !rc.CancelRequested() {
				return jobs.RunResult{}
			}
			if !cancelForwarded {
				cancelForwarded = true
				s.cancelDestinationCheck(context.Background(), destID)
			}
			select {
			case <-doneCh:
				return s.checkDestinationResultFromDB(context.Background(), destID, recID)
			case <-time.After(haltWatchWait):
				return s.checkDestinationResultFromDB(context.Background(), destID, recID)
			}
		}
	}
}

func (s *Service) checkDestinationResultFromDB(ctx context.Context, destID int64, recID string) jobs.RunResult {
	row, err := s.q.GetBackupDestinationCheck(ctx, destID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return jobs.RunResult{State: jobs.StateUnknown, OutcomeCode: ResultUnknown, ErrorCode: ResultUnknown, Error: "destination check record not found"}
		}
		return jobs.RunResult{State: jobs.StateUnknown, OutcomeCode: ResultUnknown, ErrorCode: ResultUnknown, Error: err.Error()}
	}
	step := "check"
	pk := destCheckKey(destID)
	links := &jobs.JobLinks{
		FeatureRecordKind: "backup_destination_check",
		FeatureRecordID:   recID,
		FeaturePath:       "/backups#destinations",
		LogUnit:           checkUnitName(destID),
	}
	switch row.Result {
	case ResultSuccess:
		return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: ResultSuccess, Step: &step, Links: links, ProblemKey: &pk}
	case ResultCancelled:
		return jobs.RunResult{State: jobs.StateCanceled, OutcomeCode: ResultCancelled, Step: &step, ErrorCode: "canceled", Error: row.Error, Links: links, ProblemKey: &pk}
	case ResultUnknown:
		return jobs.RunResult{State: jobs.StateUnknown, OutcomeCode: ResultUnknown, Step: &step, ErrorCode: ResultUnknown, Error: row.Error, Links: links, ProblemKey: &pk}
	default:
		msg := row.Error
		if msg == "" {
			msg = "repository check failed"
		}
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: ResultFailure, Step: &step, ErrorCode: ResultFailure, Error: msg, Links: links, ProblemKey: &pk}
	}
}

func (s *Service) reconcileCheckDestinationJob(ctx context.Context, job jobs.Job, destID int64, rebooted bool) jobs.ReconcileDecision {
	if row, err := s.q.GetBackupDestinationCheck(ctx, destID); err == nil {
		if row.Result != ResultRunning {
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: s.checkDestinationResultFromDB(ctx, destID, job.Links.FeatureRecordID),
			}
		}
		s.mu.Lock()
		checking := s.checking[destID]
		doneCh := s.checkDone[destID]
		s.mu.Unlock()
		if !rebooted && checking && doneCh != nil {
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionAdopt,
				Attach: func(attachCtx context.Context, rc *jobs.RunContext) jobs.RunResult {
					return s.followCheckDestination(attachCtx, rc, destID, job.Links.FeatureRecordID, doneCh)
				},
			}
		}
	}
	msg := "Interrupted by daemon restart."
	if rebooted {
		msg = "Interrupted by host reboot."
	}
	return jobs.ReconcileDecision{Action: jobs.ReconcileActionInterrupt, ErrorCode: "interrupted", Error: msg}
}

// ── Restore jobs ──────────────────────────────────────────────────────────

func (s *Service) enqueueRestoreStacksJob(ctx context.Context, op *restoreOp, destRow store.BackupDestination, prepared []preparedRestoreStack) (BackupRestoreOperation, error) {
	j := s.jobsService()
	stackNames := make([]string, len(prepared))
	items := make([]jobs.ItemSpec, len(prepared))
	for i, ps := range prepared {
		stackNames[i] = ps.stack
		items[i] = jobs.ItemSpec{
			Key:      ps.stack,
			Label:    ps.stack,
			Position: i,
			State:    jobs.ItemQueued,
			Step:     string(RestorePhaseNone),
		}
	}
	s.mu.Lock()
	if s.pendingRestores == nil {
		s.pendingRestores = map[int64]*pendingRestorePlan{}
	}
	s.pendingRestores[op.view.Id] = &pendingRestorePlan{
		op:       op,
		destRow:  destRow,
		prepared: prepared,
	}
	s.mu.Unlock()

	job, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature: "restore",
		Action:  JobActionRestoreStacks,
		Target:  jobs.JobTarget{Kind: "destination", ID: strconv.FormatInt(destRow.ID, 10), Label: destRow.Name},
		Links: jobs.JobLinks{
			FeatureRecordKind: "backup_restore",
			FeatureRecordID:   strconv.FormatInt(op.view.Id, 10),
			FeaturePath:       "/backups#restore",
		},
		Payload: map[string]any{
			"destination_id": destRow.ID,
			"server_id":      op.view.ServerId,
			"restore_op_id":  op.view.Id,
			"stacks":         stackNames,
		},
		Items: items,
	})
	if err != nil {
		s.mu.Lock()
		delete(s.pendingRestores, op.view.Id)
		if s.activeRestore == op.view.Id {
			s.activeRestore = 0
		}
		delete(s.restores, op.view.Id)
		s.mu.Unlock()
		return BackupRestoreOperation{}, unwrapBackupValidationError(err)
	}
	jid := job.ID
	s.mu.Lock()
	op.jobID = jid
	op.view.JobId = &jid
	snap := cloneRestoreOp(op.view)
	s.mu.Unlock()
	s.watchPendingJob(j, jid, func(jb jobs.Job) {
		s.finishPendingRestore(op, jb)
	})
	return snap, nil
}

// watchPendingJob subscribes to jobID until it starts running or finishes.
// If the job finishes before its Run handler starts (canceled while queued or
// failed pre-start validation), onTerminal cleans up the pending state.
func (s *Service) watchPendingJob(j *jobs.Service, jobID int64, onTerminal func(jobs.Job)) {
	s.mu.Lock()
	base := s.base
	s.mu.Unlock()
	if base == nil {
		base = context.Background()
	}
	cur, ch, cancel, err := j.SubscribeJob(base, jobID)
	if err != nil {
		return
	}
	if cur.State == jobs.StateRunning {
		cancel()
		return
	}
	if cur.State.IsTerminal() {
		cancel()
		onTerminal(cur)
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		for {
			select {
			case <-base.Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				if ev.Job.ID != jobID {
					continue
				}
				if ev.Job.State == jobs.StateRunning {
					return
				}
				if ev.Job.State.IsTerminal() {
					onTerminal(ev.Job)
					return
				}
			}
		}
	}()
}

func (s *Service) finishPendingRestore(op *restoreOp, job jobs.Job) {
	s.mu.Lock()
	if s.pendingRestores[op.view.Id] == nil {
		s.mu.Unlock()
		return
	}
	delete(s.pendingRestores, op.view.Id)
	now := s.now().UTC()
	res := RestoreResultFailure
	itemRes := RestoreItemFailure
	msg := "restore failed"
	if job.State == jobs.StateCanceled {
		op.cancelled = true
		res = RestoreResultCancelled
		itemRes = RestoreItemCancelled
		msg = "the restore was stopped"
	} else if job.Error != nil && job.Error.Message != "" {
		msg = job.Error.Message
	}
	op.view.Result = res
	op.view.Error = msg
	op.view.FinishedAt = &now
	for i := range op.view.Stacks {
		op.view.Stacks[i].Result = itemRes
		op.view.Stacks[i].Error = msg
	}
	if s.activeRestore == op.view.Id {
		s.activeRestore = 0
	}
	s.mu.Unlock()
	close(op.done)
}

func (s *Service) runRestoreStacksJob(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
	opID := payloadInt64(rc.Payload, "restore_op_id", "")
	s.mu.Lock()
	pending := s.pendingRestores[opID]
	delete(s.pendingRestores, opID)
	s.mu.Unlock()
	if pending == nil {
		return jobs.RunResult{
			State:       jobs.StateInterrupted,
			OutcomeCode: "interrupted",
			ErrorCode:   "restore_review_required",
			Error:       "Interrupted restore requires manual review before starting a new restore.",
		}
	}

	op := pending.op
	_ = rc.BindFeatureRecord(context.Background(), "backup_restore", strconv.FormatInt(op.view.Id, 10))
	s.mu.Lock()
	op.jobRC = rc
	op.jobID = rc.Job.ID
	op.cancel = nil
	s.mu.Unlock()

	opCtx, opCancel := context.WithCancel(ctx)
	s.mu.Lock()
	op.cancel = opCancel
	s.mu.Unlock()
	defer opCancel()

	// Forward Jobs cancellation or daemon shutdown to opCtx.
	s.runRestoreOp(opCtx, op, pending.destRow, pending.prepared)

	if ctx.Err() != nil && !rc.CancelRequested() {
		// Daemon shutdown: leave the job Running so next startup's Reconcile
		// marks remaining items interrupted and requires manual review.
		return jobs.RunResult{}
	}

	s.mu.Lock()
	view := cloneRestoreOp(op.view)
	s.mu.Unlock()

	s.syncRestoreJobItems(rc, view)
	total := int64(len(view.Stacks))
	doneCount := int64(0)
	for _, st := range view.Stacks {
		if st.Result == RestoreItemSuccess || st.Result == RestoreItemFailure || st.Result == RestoreItemCancelled {
			doneCount++
		}
	}
	prog := &jobs.JobProgress{Kind: jobs.ProgressItems, Current: doneCount, Total: &total}
	links := &jobs.JobLinks{
		FeatureRecordKind: "backup_restore",
		FeatureRecordID:   strconv.FormatInt(view.Id, 10),
		FeaturePath:       "/backups#restore",
	}

	switch view.Result {
	case RestoreResultSuccess:
		return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: string(RestoreResultSuccess), Progress: prog, Links: links}
	case RestoreResultPartial:
		return jobs.RunResult{State: jobs.StatePartiallyCompleted, OutcomeCode: string(RestoreResultPartial), Progress: prog, ErrorCode: string(RestoreResultPartial), Error: view.Error, Links: links}
	case RestoreResultCancelled:
		return jobs.RunResult{State: jobs.StateCanceled, OutcomeCode: string(RestoreResultCancelled), Progress: prog, ErrorCode: "canceled", Error: view.Error, Links: links}
	default:
		msg := view.Error
		if msg == "" {
			msg = "restore failed"
		}
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: string(RestoreResultFailure), Progress: prog, ErrorCode: string(RestoreResultFailure), Error: msg, Links: links}
	}
}

func restoreJobItems(view BackupRestoreOperation) []jobs.ItemSpec {
	items := make([]jobs.ItemSpec, len(view.Stacks))
	for i, st := range view.Stacks {
		var state jobs.JobItemState
		switch st.Result {
		case RestoreItemPending:
			state = jobs.ItemQueued
		case RestoreItemRunning:
			state = jobs.ItemRunning
		case RestoreItemSuccess:
			state = jobs.ItemCompleted
		case RestoreItemFailure:
			state = jobs.ItemFailed
		case RestoreItemCancelled:
			state = jobs.ItemCanceled
		default:
			state = jobs.ItemUnknown
		}
		var itemErr *jobs.JobError
		if st.Error != "" {
			itemErr = &jobs.JobError{Code: string(st.Result), Message: st.Error}
		}
		items[i] = jobs.ItemSpec{
			Key:               st.Stack,
			Label:             st.Stack,
			Position:          i,
			State:             state,
			Step:              string(st.Phase),
			Error:             itemErr,
			FeatureRecordKind: "backup_restore_stack",
			FeatureRecordID:   fmt.Sprintf("%d:%s", view.Id, st.Stack),
			StartedAt:         st.StartedAt,
			FinishedAt:        st.FinishedAt,
		}
	}
	return items
}

func (s *Service) syncRestoreJobItems(rc *jobs.RunContext, view BackupRestoreOperation) {
	if rc == nil {
		return
	}
	_ = rc.UpsertItems(context.Background(), restoreJobItems(view))
}

func (s *Service) reconcileRestoreStacksJob(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
	opID := payloadInt64(payload, "restore_op_id", "")
	if !rebooted && opID > 0 {
		// Best-effort stop any stray restore runner unit from the interrupted daemon.
		count := len(job.Items)
		if count == 0 {
			count = len(payloadStringSlice(payload, "stacks"))
		}
		for i := 0; i < count; i++ {
			_ = s.stopUnit(context.Background(), restoreUnitName(opID, i))
		}
	}

	itemMsg := "Interrupted by daemon restart."
	jobMsg := "Interrupted by daemon restart. Review per-stack restore results before retrying."
	if rebooted {
		itemMsg = "Interrupted by host reboot."
		jobMsg = "Interrupted by host reboot. Review per-stack restore results before retrying."
	}

	// Preserve completed/failed/canceled/skipped per-stack outcomes; mark any
	// running or queued items as interrupted so the operator can review them.
	if len(job.Items) > 0 && s.jobsService() != nil {
		now := s.now().UTC()
		updated := make([]jobs.ItemSpec, 0, len(job.Items))
		changed := false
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
			if it.State == jobs.ItemRunning || it.State == jobs.ItemQueued {
				spec.State = jobs.ItemInterrupted
				spec.Error = &jobs.JobError{Code: "interrupted", Message: itemMsg}
				spec.FinishedAt = &now
				changed = true
			}
			updated = append(updated, spec)
		}
		if changed {
			_, _ = s.jobsService().UpsertItems(ctx, job.ID, updated)
		}
	}

	return jobs.ReconcileDecision{
		Action:    jobs.ReconcileActionInterrupt,
		ErrorCode: "interrupted",
		Error:     jobMsg,
	}
}

func (s *Service) enqueueRestoreSettingsJob(ctx context.Context, destID int64, row store.BackupDestination, req ServerSettingsRestoreRequest) (ServerSettingsRestore, error) {
	j := s.jobsService()
	secStrs := make([]string, len(req.Sections))
	items := make([]jobs.ItemSpec, len(req.Sections))
	for i, k := range req.Sections {
		secStrs[i] = string(k)
		items[i] = jobs.ItemSpec{
			Key:      string(k),
			Label:    string(k),
			Position: i,
			State:    jobs.ItemQueued,
		}
	}

	done := make(chan settingsRestoreOutcome, 1)
	s.mu.Lock()
	s.restoreSeq++
	pid := s.restoreSeq
	if s.pendingSettings == nil {
		s.pendingSettings = map[int64]*pendingSettingsRestore{}
	}
	s.pendingSettings[pid] = &pendingSettingsRestore{req: req, done: done}
	s.mu.Unlock()

	job, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature: "restore",
		Action:  JobActionRestoreSettings,
		Target:  jobs.JobTarget{Kind: "destination", ID: strconv.FormatInt(destID, 10), Label: row.Name},
		Links: jobs.JobLinks{
			FeaturePath: "/backups#restore",
		},
		Payload: map[string]any{
			"destination_id": destID,
			"snapshot":       strings.TrimSpace(req.Snapshot),
			"sections":       secStrs,
			"pending_id":     pid,
		},
		Items: items,
	})
	if err != nil {
		s.mu.Lock()
		delete(s.pendingSettings, pid)
		s.mu.Unlock()
		return ServerSettingsRestore{}, unwrapBackupValidationError(err)
	}
	s.watchPendingJob(j, job.ID, func(jb jobs.Job) {
		s.finishPendingSettingsRestore(pid, jb)
	})

	select {
	case out := <-done:
		return out.res, out.err
	case <-ctx.Done():
		// Disconnecting the client leaves the accepted restore running in Jobs.
		return ServerSettingsRestore{}, ctx.Err()
	}
}

func (s *Service) finishPendingSettingsRestore(pid int64, job jobs.Job) {
	s.mu.Lock()
	pending := s.pendingSettings[pid]
	if pending == nil {
		s.mu.Unlock()
		return
	}
	delete(s.pendingSettings, pid)
	s.mu.Unlock()

	err := context.Canceled
	if job.State != jobs.StateCanceled {
		msg := "settings restore failed"
		if job.Error != nil && job.Error.Message != "" {
			msg = job.Error.Message
		}
		err = errors.New(msg)
	} else if job.Error != nil && job.Error.Message != "" {
		err = fmt.Errorf("%s: %w", job.Error.Message, context.Canceled)
	}
	pending.done <- settingsRestoreOutcome{err: err}
}

func (s *Service) runRestoreSettingsJob(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
	destID := payloadInt64(rc.Payload, "destination_id", rc.Job.Target.ID)
	pid := payloadInt64(rc.Payload, "pending_id", "")
	s.mu.Lock()
	pending := s.pendingSettings[pid]
	delete(s.pendingSettings, pid)
	s.mu.Unlock()
	if pending == nil {
		return jobs.RunResult{
			State:       jobs.StateInterrupted,
			OutcomeCode: "interrupted",
			ErrorCode:   "restore_review_required",
			Error:       "Interrupted settings restore requires manual review before starting a new restore.",
		}
	}

	readStep := "read_snapshot"
	_ = rc.UpdateProgress(context.Background(), jobs.ProgressUpdate{
		Links: &jobs.JobLinks{
			FeatureRecordKind: "server_settings_restore",
			FeatureRecordID:   fmt.Sprintf("%d:%s", destID, strings.TrimSpace(pending.req.Snapshot)),
		},
		Step: &readStep,
	})
	res, err := s.restoreServerSettingsDirect(ctx, destID, pending.req)
	pending.done <- settingsRestoreOutcome{res: res, err: err}

	if ctx.Err() != nil && !rc.CancelRequested() {
		return jobs.RunResult{}
	}

	step := "apply_sections"
	if err != nil {
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: "failed",
			Step:        &step,
			ErrorCode:   "failed",
			Error:       err.Error(),
		}
	}

	items := make([]jobs.ItemSpec, len(res.Sections))
	for i, sec := range res.Sections {
		st := jobs.ItemCompleted
		var jerr *jobs.JobError
		switch sec.Result {
		case SettingsFailed, SettingsPartial:
			st = jobs.ItemFailed
			if sec.Error != "" {
				jerr = &jobs.JobError{Code: string(sec.Result), Message: sec.Error}
			}
		case SettingsMissing:
			st = jobs.ItemSkipped
		}
		items[i] = jobs.ItemSpec{
			Key:      string(sec.Kind),
			Label:    string(sec.Kind),
			Position: i,
			State:    st,
			Error:    jerr,
		}
	}
	_ = rc.UpsertItems(context.Background(), items)

	total := int64(len(res.Sections))
	prog := &jobs.JobProgress{Kind: jobs.ProgressItems, Current: total, Total: &total}
	switch res.Result {
	case SettingsRestored:
		return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: string(SettingsRestored), Step: &step, Progress: prog}
	case SettingsPartial:
		return jobs.RunResult{State: jobs.StatePartiallyCompleted, OutcomeCode: string(SettingsPartial), Step: &step, Progress: prog, ErrorCode: string(SettingsPartial), Error: "Some server settings sections could not be restored."}
	default:
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: string(SettingsFailed), Step: &step, Progress: prog, ErrorCode: string(SettingsFailed), Error: "Server settings restore failed."}
	}
}

func activeBackupStep(steps []BackupRunStep) string {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Result == BackupStepRunning {
			switch steps[i].Kind {
			case BackupStepDumps:
				return "prepare"
			case BackupStepSnapshots:
				return "snapshots"
			case BackupStepCopy:
				return "copy"
			case BackupStepCleanup:
				return "cleanup"
			}
		}
	}
	return ""
}

func backupProgressFromRunfile(p *runfile.Progress) *jobs.JobProgress {
	if p == nil {
		return nil
	}
	if p.BytesTotal > 0 || p.BytesDone > 0 {
		var total *int64
		if p.BytesTotal > 0 {
			t := p.BytesTotal
			total = &t
		}
		return &jobs.JobProgress{Kind: jobs.ProgressBytes, Current: p.BytesDone, Total: total}
	}
	if p.FilesTotal > 0 || p.FilesDone > 0 {
		var total *int64
		if p.FilesTotal > 0 {
			t := p.FilesTotal
			total = &t
		}
		return &jobs.JobProgress{Kind: jobs.ProgressFiles, Current: p.FilesDone, Total: total}
	}
	return nil
}

// wrappedBackupError preserves original backup domain errors across jobs.Enqueue
// while carrying HTTP status + code for jobs.Retry.
type wrappedBackupError struct {
	err error
}

func (e wrappedBackupError) Error() string { return e.err.Error() }
func (e wrappedBackupError) Unwrap() error { return e.err }

func mapBackupValidationError(err error) error {
	if err == nil {
		return nil
	}
	if p := problem(err); p != nil {
		var hp *httpx.Problem
		if errors.As(p, &hp) {
			return &jobs.ValidationError{
				Code:    hp.Code,
				Message: hp.Detail,
				Status:  hp.Status,
			}
		}
	}
	return wrappedBackupError{err: err}
}

func unwrapBackupValidationError(err error) error {
	if err == nil {
		return nil
	}
	var ve *jobs.ValidationError
	if errors.As(err, &ve) {
		switch ve.Code {
		case "unknown_backup":
			return ErrUnknownBackup
		case "unknown_destination":
			return ErrUnknownDestination
		case "already_running":
			return ErrAlreadyRunning
		case "not_ready":
			return fmt.Errorf("%w: %s", ErrNotReady, ve.Message)
		case "nothing_to_preview":
			return fmt.Errorf("%w: %s", ErrNothingToPreview, ve.Message)
		case "shutting_down":
			return ErrShuttingDown
		default:
			if ve.Status == 400 {
				return &InvalidError{Code: ve.Code, Msg: ve.Message}
			}
			return httpx.Conflict(ve.Code, "%s", ve.Message)
		}
	}
	return err
}

func payloadInt64(p map[string]any, key, fallback string) int64 {
	if p != nil {
		switch v := p[key].(type) {
		case int64:
			return v
		case int:
			return int64(v)
		case float64:
			return int64(v)
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return n
			}
		}
	}
	if fallback != "" {
		if n, err := strconv.ParseInt(strings.TrimSpace(fallback), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

func payloadString(p map[string]any, key, fallback string) string {
	if p != nil {
		if v, ok := p[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return fallback
}

func payloadStringSlice(p map[string]any, key string) []string {
	if p == nil {
		return nil
	}
	switch v := p[key].(type) {
	case []string:
		return slices.Clone(v)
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

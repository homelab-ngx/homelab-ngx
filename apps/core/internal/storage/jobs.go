package storage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/storage/bcachefs"
)

// JobActionDiskRemove is the Jobs action registered for disk removal.
const JobActionDiskRemove = "storage.disk_remove"

// UseJobs connects disk removals and subvolume deletions to the Jobs queue.
// Quick storage actions (mount, unmount, add disk, browse, SMART
// health polling) stay out of Jobs.
func (s *Service) UseJobs(j *jobs.Service) {
	s.opMu.Lock()
	s.jobs = j
	s.opMu.Unlock()
	if j == nil {
		return
	}
	s.registerSubvolumeDelete(j)
	j.RegisterAction(JobActionDiskRemove, jobs.ActionHandler{
		Feature:                 "storage",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileReconnect,
		CancellableWhileRunning: true,
		// Disk removal is destructive; interrupted or failed attempts always
		// require manual review before starting a fresh removal.
		Retryable:          false,
		DefaultSteps:       []string{"moving", "removing", "erasing"},
		AllowedPayloadKeys: []string{"pool_uuid", "disk", "serial"},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			uuid, disk, _ := removalPayload(req.Payload, req.Target.ID)
			if uuid == "" || disk == "" {
				return fmt.Errorf("%w: pool and disk are required", jobs.ErrInvalid)
			}
			return nil
		},
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			uuid, _, _ := removalPayload(req.Payload, req.Target.ID)
			label := s.storedLabel(uuid)
			if label == "" {
				label = uuid
			}
			return []jobs.Lock{{
				Key:        "storage-pool:" + uuid,
				WaitCode:   "storage_pool_busy",
				WaitDetail: fmt.Sprintf("Waiting for another storage operation on %s.", label),
			}}, nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			uuid, disk, serial := removalPayload(rc.Payload, rc.Job.Target.ID)
			return s.runDiskRemoveJob(ctx, rc, uuid, disk, serial)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			uuid, disk, _ := removalPayload(payload, job.Target.ID)
			return s.reconcileDiskRemoveJob(ctx, job, uuid, disk, rebooted)
		},
	})
}

func (s *Service) jobsService() *jobs.Service {
	s.opMu.Lock()
	j := s.jobs
	s.opMu.Unlock()
	return j
}

func (s *Service) enqueueRemoveDiskJob(ctx context.Context, rec removal) (Pool, error) {
	j := s.jobsService()
	label := rec.Disk
	if rec.Name != "" {
		label = rec.Name
	}
	if poolLabel := s.storedLabel(rec.PoolUUID); poolLabel != "" {
		label = fmt.Sprintf("%s from %s", label, poolLabel)
	}
	job, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature: "storage",
		Action:  JobActionDiskRemove,
		Target:  jobs.JobTarget{Kind: "disk", ID: rec.PoolUUID + ":" + rec.Disk, Label: label},
		Links: jobs.JobLinks{
			FeaturePath: "/storage",
		},
		DedupeKey: "storage.disk_remove:" + rec.PoolUUID,
		Payload: map[string]any{
			"pool_uuid": rec.PoolUUID,
			"disk":      rec.Disk,
			"serial":    rec.Serial,
		},
	})
	if err != nil {
		if errors.Is(err, jobs.ErrDuplicateActive) {
			return Pool{}, ErrBusy
		}
		return Pool{}, err
	}
	s.waitRemovalActiveOrQueued(ctx, j, job.ID, rec.PoolUUID)
	st, err := s.Status(ctx)
	if err != nil {
		return Pool{}, err
	}
	for _, p := range st.Pools {
		if p.Uuid == rec.PoolUUID {
			return p, nil
		}
	}
	return Pool{}, fmt.Errorf("%w: %q", ErrUnknownPool, rec.PoolUUID)
}

func (s *Service) waitRemovalActiveOrQueued(ctx context.Context, j *jobs.Service, jobID int64, uuid string) {
	hasOp := func() bool {
		s.opMu.Lock()
		op := s.ops[uuid]
		s.opMu.Unlock()
		return op != nil && op.jobID == jobID
	}
	if hasOp() {
		return
	}
	cur, ch, cancel, err := j.SubscribeJob(ctx, jobID)
	if err != nil {
		return
	}
	defer cancel()
	if cur.State.IsTerminal() || (cur.State == jobs.StateQueued && cur.Wait != nil) {
		return
	}
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		if hasOp() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-poll.C:
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Job.State.IsTerminal() || (ev.Job.State == jobs.StateQueued && ev.Job.Wait != nil) {
				return
			}
		}
	}
}

func (s *Service) runDiskRemoveJob(ctx context.Context, rc *jobs.RunContext, uuid, disk, serial string) jobs.RunResult {
	s.poolMu.Lock()
	if err := s.checkTools(ctx); err != nil {
		s.poolMu.Unlock()
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "failed", Error: err.Error()}
	}
	pool, _, usage, err := s.mountedPool(ctx, uuid)
	if err != nil {
		s.poolMu.Unlock()
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "failed", Error: err.Error()}
	}
	i := slices.IndexFunc(pool.Disks, func(d bcachefs.Disk) bool {
		if d.Path == disk {
			return true
		}
		return serial != "" && d.Serial == serial
	})
	if i < 0 {
		s.poolMu.Unlock()
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: "unknown_disk",
			ErrorCode:   "unknown_disk",
			Error:       fmt.Sprintf("%v: %s", ErrUnknownDisk, disk),
		}
	}
	member := pool.Disks[i]
	if err := removable(pool, usage, member); err != nil {
		s.poolMu.Unlock()
		return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "failed", ErrorCode: "failed", Error: err.Error()}
	}

	j := s.jobsService()
	bootID := ""
	if j != nil {
		bootID = j.BootID()
	}
	rec := removal{
		PoolUUID:   uuid,
		Mountpoint: pool.Mountdir,
		Disk:       member.Path,
		Name:       member.Name,
		Serial:     member.Serial,
		StartedAt:  s.now(),
		JobID:      rc.Job.ID,
		BootID:     bootID,
	}
	for _, u := range usage {
		if u.Name == member.Name {
			rec.Total = u.Used
		}
	}

	recordID := uuid + ":" + rec.Disk
	movingStep := "moving"
	initUpd := jobs.ProgressUpdate{
		Links: &jobs.JobLinks{
			FeatureRecordKind: "storage_removal",
			FeatureRecordID:   recordID,
			FeaturePath:       "/storage",
		},
		Step: &movingStep,
	}
	if rec.Total > 0 {
		tot := int64(rec.Total)
		initUpd.Progress = &jobs.JobProgress{Kind: jobs.ProgressBytes, Current: 0, Total: &tot}
	}
	_ = rc.UpdateProgress(context.Background(), initUpd)

	op := s.startWithHooks(context.Background(), rec, rc)
	s.poolMu.Unlock()

	return s.observePoolOp(ctx, rc, op)
}

func (s *Service) startWithHooks(ctx context.Context, rec removal, rc *jobs.RunContext) *poolOp {
	run, cancel := context.WithCancel(s.bg)
	id := rec.JobID
	op := &poolOp{
		rec: rec, cancel: cancel, done: make(chan struct{}), jobID: rec.JobID,
		view: PoolOperation{
			Kind: "remove", JobId: &id, Disk: rec.Disk, Phase: "moving", StartedAt: rec.StartedAt,
			TotalBytes: int64(rec.Total), LeftBytes: int64(rec.Total),
		},
	}
	s.attachOpHooks(op, rc)
	s.opMu.Lock()
	s.ops[rec.PoolUUID] = op
	// Once waitRemovalActiveOrQueued sees op, Status must no longer
	// serve a cached pool without the job ID.
	s.invalidate()
	s.opMu.Unlock()
	s.saveRemoval(ctx, rec.PoolUUID, &rec)
	go func() {
		defer cancel()
		defer close(op.done)
		s.remove(run, op)
	}()
	return op
}

func (s *Service) attachOpHooks(op *poolOp, rc *jobs.RunContext) {
	s.opMu.Lock()
	op.jobID = rc.Job.ID
	id := rc.Job.ID
	op.view.JobId = &id
	op.onPhase = func(phase string) {
		p := phase
		rc.ReportProgress(jobs.ProgressUpdate{Step: &p})
	}
	op.onProgress = func(moved, total int64) {
		if total > 0 {
			tot := total
			rc.ReportProgress(jobs.ProgressUpdate{
				Progress: &jobs.JobProgress{
					Kind:    jobs.ProgressBytes,
					Current: moved,
					Total:   &tot,
				},
			})
		}
	}
	op.beforeCommit = func() error {
		return rc.SetCancellable(context.Background(), false)
	}
	s.opMu.Unlock()
}

func (s *Service) observePoolOp(ctx context.Context, rc *jobs.RunContext, op *poolOp) jobs.RunResult {
	for {
		select {
		case <-op.done:
			return s.poolOpResult(op)
		case <-ctx.Done():
			if !rc.CancelRequested() {
				// Daemon shutting down: leave the job Running so the next
				// startup reconciles against the stored removal state.
				return jobs.RunResult{}
			}
			s.opMu.Lock()
			if op.view.Phase == "moving" && op.view.FinishedAt == nil {
				op.stopped = true
				cancel := op.cancel
				s.opMu.Unlock()
				if cancel != nil {
					cancel()
				}
			} else {
				s.opMu.Unlock()
			}
			<-op.done
			return s.poolOpResult(op)
		}
	}
}

func (s *Service) poolOpResult(op *poolOp) jobs.RunResult {
	s.opMu.Lock()
	stopped := op.stopped
	view := op.view
	rec := op.rec
	s.opMu.Unlock()

	links := &jobs.JobLinks{
		FeatureRecordKind: "storage_removal",
		FeatureRecordID:   rec.PoolUUID + ":" + rec.Disk,
		FeaturePath:       "/storage",
	}
	var prog *jobs.JobProgress
	if view.TotalBytes > 0 {
		tot := view.TotalBytes
		done := tot - view.LeftBytes
		if done < 0 {
			done = 0
		}
		if view.Phase == "done" {
			done = tot
		}
		prog = &jobs.JobProgress{Kind: jobs.ProgressBytes, Current: done, Total: &tot}
	}
	if stopped {
		step := "moving"
		return jobs.RunResult{
			State:       jobs.StateCanceled,
			OutcomeCode: "canceled",
			Step:        &step,
			Progress:    prog,
			ErrorCode:   "canceled",
			Error:       "Canceled by request.",
			Links:       links,
		}
	}
	if view.Phase == "done" {
		step := "erasing"
		return jobs.RunResult{
			State:       jobs.StateCompleted,
			OutcomeCode: "removed",
			Step:        &step,
			Progress:    prog,
			Links:       links,
		}
	}
	if view.Error != "" {
		step := view.Phase
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: "failed",
			Step:        &step,
			Progress:    prog,
			ErrorCode:   "failed",
			Error:       view.Error,
			Links:       links,
		}
	}
	// Daemon stopped while evacuation was still in flight.
	return jobs.RunResult{}
}

func (s *Service) reconcileDiskRemoveJob(_ context.Context, job jobs.Job, uuid, disk string, rebooted bool) jobs.ReconcileDecision {
	if rebooted {
		return jobs.ReconcileDecision{
			Action:    jobs.ReconcileActionInterrupt,
			ErrorCode: "interrupted",
			Error:     "Interrupted by host reboot. Review the pool and disk state in Storage before starting another removal.",
		}
	}
	// On same-boot daemon restart, never replay disk removal. Only adopt an
	// already-active tracking operation if storage.ResumeRemovals picked it up,
	// or finish if it already completed.
	s.opMu.Lock()
	op := s.ops[uuid]
	if op != nil && op.rec.JobID != 0 && op.rec.JobID != job.ID {
		op = nil
	}
	if op != nil && op.rec.JobID == 0 && disk != "" && op.rec.Disk != disk {
		op = nil
	}
	var finished *time.Time
	var phase string
	if op != nil {
		finished = op.view.FinishedAt
		phase = op.view.Phase
	}
	s.opMu.Unlock()

	if op != nil {
		if finished == nil && op.done != nil {
			adopted := op
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionAdopt,
				Attach: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
					s.attachOpHooks(adopted, rc)
					if phase != "" && phase != "moving" {
						_ = rc.SetCancellable(context.Background(), false)
					}
					return s.observePoolOp(ctx, rc, adopted)
				},
			}
		}
		if phase == "done" {
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionFinish,
				Result: s.poolOpResult(op),
			}
		}
	}
	return jobs.ReconcileDecision{
		Action:    jobs.ReconcileActionInterrupt,
		ErrorCode: "interrupted",
		Error:     "Interrupted by daemon restart. Review the pool and disk state in Storage before starting another removal.",
	}
}

func removalPayload(p map[string]any, targetID string) (uuid, disk, serial string) {
	if p != nil {
		if v, ok := p["pool_uuid"].(string); ok {
			uuid = strings.TrimSpace(v)
		}
		if v, ok := p["disk"].(string); ok {
			disk = strings.TrimSpace(v)
		}
		if v, ok := p["serial"].(string); ok {
			serial = strings.TrimSpace(v)
		}
	}
	if (uuid == "" || disk == "") && targetID != "" {
		if u, d, ok := strings.Cut(targetID, ":"); ok {
			if uuid == "" {
				uuid = strings.TrimSpace(u)
			}
			if disk == "" {
				disk = strings.TrimSpace(d)
			}
		}
	}
	return uuid, disk, serial
}

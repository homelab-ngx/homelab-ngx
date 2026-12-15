package jobs_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store/storetest"
)

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

// TestScheduledHoldRecheckedAtHandoff covers review finding 11: a scheduled
// hold installed while a scheduled job is validating must be rechecked at
// handoff so the scheduled job does not start until the hold is released.
func TestScheduledHoldRecheckedAtHandoff(t *testing.T) {
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	stop, _ := startQueue(t, svc)
	defer stop()

	inValidate := make(chan struct{})
	releaseValidate := make(chan struct{})
	var validateCalls atomic.Int32
	var runs atomic.Int32

	svc.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:       "backups",
		RequiredScope: httpx.ScopeOperator,
		Validate: func(_ context.Context, _ jobs.EnqueueRequest) error {
			// First Validate runs during Enqueue; block on pre-start Validate.
			if validateCalls.Add(1) == 1 {
				return nil
			}
			select {
			case <-inValidate:
			default:
				close(inValidate)
			}
			<-releaseValidate
			return nil
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			runs.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	ctx := context.Background()
	schedJob, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "nightly", Label: "Nightly"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "nightly"},
	})
	if err != nil {
		t.Fatalf("Enqueue scheduled job: %v", err)
	}

	// Wait until the scheduled job is inside pre-start Validate.
	select {
	case <-inValidate:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled job did not reach pre-start Validate")
	}

	// Install the hold during validation, then let validation finish.
	svc.HoldScheduled("power_hold", "Held for pending reboot.")
	close(releaseValidate)

	// Job must stay queued with power_hold.
	waitUntil(t, 3*time.Second, func() bool {
		got, err := svc.Get(ctx, schedJob.ID)
		return err == nil && got.State == jobs.StateQueued && got.Wait != nil && got.Wait.Code == "power_hold"
	}, "scheduled job held with power_hold after handoff recheck")

	if runs.Load() != 0 {
		t.Fatalf("scheduled job ran while held: runs=%d", runs.Load())
	}

	// Releasing the hold lets the scheduled job start and complete once.
	svc.ReleaseScheduledHold()
	got := waitForJobState(t, svc, schedJob.ID, jobs.StateCompleted)
	if got.State != jobs.StateCompleted || runs.Load() != 1 {
		t.Fatalf("after release: state=%s runs=%d", got.State, runs.Load())
	}
}

// TestScheduledHoldSharedLockCancelAndRelease covers review finding 11:
// held scheduled jobs must not reserve locks so a deferred action sharing the
// same lock can run, and both canceling a held job and releasing the hold work.
func TestScheduledHoldSharedLockCancelAndRelease(t *testing.T) {
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	stop, _ := startQueue(t, svc)
	defer stop()

	sharedLock := func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
		return []jobs.Lock{{Key: "host:update", WaitCode: "host_update_busy", WaitDetail: "Waiting for host update."}}, nil
	}

	var extRuns atomic.Int32
	var schedRuns atomic.Int32

	svc.RegisterAction("update.extension", jobs.ActionHandler{
		Feature:       "updates",
		RequiredScope: httpx.ScopeOperator,
		Locks:         sharedLock,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			extRuns.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	svc.RegisterAction("update.scheduled", jobs.ActionHandler{
		Feature:       "updates",
		RequiredScope: httpx.ScopeOperator,
		Locks:         sharedLock,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			schedRuns.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	ctx := context.Background()
	svc.HoldScheduled("power_hold", "Held for pending reboot.")

	// Enqueue two scheduled jobs claiming the shared lock BEFORE the operator job.
	held1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "update.scheduled",
		Target:    jobs.JobTarget{Kind: "live_extension", ID: "s1", Label: "Scheduled 1"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "auto-install"},
	})
	if err != nil {
		t.Fatalf("Enqueue held1: %v", err)
	}
	held2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "update.scheduled",
		Target:    jobs.JobTarget{Kind: "live_extension", ID: "s2", Label: "Scheduled 2"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "auto-install"},
	})
	if err != nil {
		t.Fatalf("Enqueue held2: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		g1, err1 := svc.Get(ctx, held1.ID)
		g2, err2 := svc.Get(ctx, held2.ID)
		return err1 == nil && err2 == nil &&
			g1.State == jobs.StateQueued && g1.Wait != nil && g1.Wait.Code == "power_hold" &&
			g2.State == jobs.StateQueued && g2.Wait != nil && g2.Wait.Code == "power_hold"
	}, "both scheduled jobs held")

	// Operator job sharing the same lock MUST NOT be blocked by the held scheduled jobs.
	opJob, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "update.extension",
		Target:    jobs.JobTarget{Kind: "live_extension", ID: "op", Label: "Live Extension"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
	})
	if err != nil {
		t.Fatalf("Enqueue operator job: %v", err)
	}
	gotOp := waitForJobState(t, svc, opJob.ID, jobs.StateCompleted)
	if gotOp.State != jobs.StateCompleted || extRuns.Load() != 1 {
		t.Fatalf("operator job blocked or failed: state=%s runs=%d", gotOp.State, extRuns.Load())
	}
	if schedRuns.Load() != 0 {
		t.Fatalf("held scheduled jobs ran prematurely: %d", schedRuns.Load())
	}

	// Cancel held1 while still held.
	canceled, err := svc.Cancel(ctx, held1.ID)
	if err != nil {
		t.Fatalf("Cancel held1: %v", err)
	}
	if canceled.State != jobs.StateCanceled {
		t.Fatalf("held1 state after cancel = %s, want canceled", canceled.State)
	}

	// Release the hold: held2 runs and completes, held1 stays canceled.
	svc.ReleaseScheduledHold()
	got2 := waitForJobState(t, svc, held2.ID, jobs.StateCompleted)
	if got2.State != jobs.StateCompleted || schedRuns.Load() != 1 {
		t.Fatalf("held2 after release: state=%s runs=%d", got2.State, schedRuns.Load())
	}
}

// TestWaitForJobsHoldsScheduledAndReleasesOnCancel verifies WaitForJobs:
// - waits for active jobs (never on itself or held scheduled jobs)
// - holds scheduled jobs arriving during the wait
// - releases the hold immediately when canceled
// - executes once when blockers finish.
func TestWaitForJobsHoldsScheduledAndReleasesOnCancel(t *testing.T) {
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	stop, _ := startQueue(t, svc)
	defer stop()

	blockerStarted := make(chan struct{})
	releaseBlocker := make(chan struct{})
	var schedRuns atomic.Int32
	var deferredRuns atomic.Int32

	svc.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:       "backups",
		RequiredScope: httpx.ScopeOperator,
		Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
			if rc.Job.Initiator.Kind == jobs.InitiatorSchedule {
				schedRuns.Add(1)
				return jobs.RunResult{State: jobs.StateCompleted}
			}
			close(blockerStarted)
			<-releaseBlocker
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	svc.RegisterAction("power.reboot", jobs.ActionHandler{
		Feature:       "system",
		RequiredScope: httpx.ScopeOperator,
		WaitForJobs: func(_ jobs.JobInitiator, _ map[string]any) *jobs.JobWait {
			return &jobs.JobWait{Code: "power_hold", Detail: "Held while waiting for active jobs before reboot."}
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			deferredRuns.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	ctx := context.Background()
	blocker, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "b1", Label: "Daily"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
	})
	if err != nil {
		t.Fatalf("Enqueue blocker: %v", err)
	}
	<-blockerStarted

	// 1. Enqueue deferred reboot; it must wait on blocker and hold scheduled work.
	reboot1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "power.reboot",
		Target:    jobs.JobTarget{Kind: "host", ID: "host", Label: "Host"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
	})
	if err != nil {
		t.Fatalf("Enqueue reboot1: %v", err)
	}
	waitForWaitReason(t, svc, reboot1.ID, "jobs_running", blocker.ID)

	// Scheduled backup arrives while reboot1 waits: must be held with power_hold.
	sched1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "s1", Label: "Scheduled 1"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "nightly"},
	})
	if err != nil {
		t.Fatalf("Enqueue sched1: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		got, err := svc.Get(ctx, sched1.ID)
		return err == nil && got.State == jobs.StateQueued && got.Wait != nil && got.Wait.Code == "power_hold"
	}, "sched1 held by power_hold")

	// Cancel reboot1: hold releases and sched1 runs immediately (in parallel with blocker).
	if _, err := svc.Cancel(ctx, reboot1.ID); err != nil {
		t.Fatalf("Cancel reboot1: %v", err)
	}
	gotSched1 := waitForJobState(t, svc, sched1.ID, jobs.StateCompleted)
	if gotSched1.State != jobs.StateCompleted || schedRuns.Load() != 1 {
		t.Fatalf("sched1 after cancel: state=%s runs=%d", gotSched1.State, schedRuns.Load())
	}

	// 2. Enqueue reboot2, let another scheduled job arrive, then finish blocker:
	// reboot2 must run once without waiting on the held scheduled job, and after
	// reboot2 finishes, the held scheduled job runs.
	reboot2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "power.reboot",
		Target:    jobs.JobTarget{Kind: "host", ID: "host", Label: "Host"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
	})
	if err != nil {
		t.Fatalf("Enqueue reboot2: %v", err)
	}
	waitForWaitReason(t, svc, reboot2.ID, "jobs_running", blocker.ID)

	sched2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "s2", Label: "Scheduled 2"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "nightly"},
	})
	if err != nil {
		t.Fatalf("Enqueue sched2: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		got, err := svc.Get(ctx, sched2.ID)
		return err == nil && got.State == jobs.StateQueued && got.Wait != nil && got.Wait.Code == "power_hold"
	}, "sched2 held by power_hold")

	close(releaseBlocker)
	waitForJobState(t, svc, blocker.ID, jobs.StateCompleted)
	gotReboot2 := waitForJobState(t, svc, reboot2.ID, jobs.StateCompleted)
	if gotReboot2.State != jobs.StateCompleted || deferredRuns.Load() != 1 {
		t.Fatalf("reboot2: state=%s runs=%d", gotReboot2.State, deferredRuns.Load())
	}
	gotSched2 := waitForJobState(t, svc, sched2.ID, jobs.StateCompleted)
	if gotSched2.State != jobs.StateCompleted || schedRuns.Load() != 2 {
		t.Fatalf("sched2 after reboot2: state=%s runs=%d", gotSched2.State, schedRuns.Load())
	}
}

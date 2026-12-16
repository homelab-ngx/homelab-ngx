package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/auth"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

func waitForJobState(t *testing.T, svc *jobs.Service, id int64, want jobs.JobState) jobs.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := svc.Get(context.Background(), id)
		if err == nil && j.State == want {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	j, _ := svc.Get(context.Background(), id)
	t.Fatalf("job %d state = %q (wait=%+v err=%+v), want %q", id, j.State, j.Wait, j.Error, want)
	return j
}

func waitForWaitReason(t *testing.T, svc *jobs.Service, id int64, wantCode string, wantBlocker int64) jobs.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := svc.Get(context.Background(), id)
		if err == nil && j.State == jobs.StateQueued && j.Wait != nil && j.Wait.Code == wantCode &&
			j.Wait.BlockingJobID != nil && *j.Wait.BlockingJobID == wantBlocker {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	j, _ := svc.Get(context.Background(), id)
	t.Fatalf("job %d wait = %+v (state=%s), want code=%q blocker=%d", id, j.Wait, j.State, wantCode, wantBlocker)
	return j
}

func startQueue(t *testing.T, svc *jobs.Service) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- svc.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return cancel, done
}

func TestQueueContentionFIFOAndIndependentParallelism(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	release1 := make(chan struct{})
	started1 := make(chan struct{})
	var mu sync.Mutex
	var backupOrder []int64

	svc.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:                 "backups",
		CancellableWhileRunning: true,
		Retryable:               true,
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			dest, _ := req.Payload["dest"].(string)
			return []jobs.Lock{{
				Key:        "backup-dest:" + dest,
				WaitCode:   "backup_destination_busy",
				WaitDetail: "Waiting for destination " + dest,
			}}, nil
		},
		Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
			mu.Lock()
			backupOrder = append(backupOrder, rc.Job.ID)
			mu.Unlock()
			if rc.Job.Target.ID == "b1" {
				close(started1)
				<-release1
			}
			return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
		},
	})

	svc.RegisterAction("stack.update", jobs.ActionHandler{
		Feature:   "stacks",
		Retryable: true,
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{
				Key:        "stack:" + req.Target.ID,
				WaitCode:   "stack_busy",
				WaitDetail: "Waiting for stack " + req.Target.ID,
			}}, nil
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
		},
	})

	startQueue(t, svc)

	// Start b1 on Offsite; wait until it is running.
	b1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:  "backup.run",
		Target:  jobs.JobTarget{Kind: "backup", ID: "b1", Label: "Nightly"},
		Payload: map[string]any{"dest": "Offsite"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started1

	// Queue b2 and b3 on the same busy destination.
	b2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:  "backup.run",
		Target:  jobs.JobTarget{Kind: "backup", ID: "b2", Label: "Photos"},
		Payload: map[string]any{"dest": "Offsite"},
	})
	if err != nil {
		t.Fatal(err)
	}
	b3, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:  "backup.run",
		Target:  jobs.JobTarget{Kind: "backup", ID: "b3", Label: "Docs"},
		Payload: map[string]any{"dest": "Offsite"},
	})
	if err != nil {
		t.Fatal(err)
	}

	waitForWaitReason(t, svc, b2.ID, "backup_destination_busy", b1.ID)
	waitForWaitReason(t, svc, b3.ID, "backup_destination_busy", b1.ID)

	// Independent work on stack:immich runs and completes in parallel while b1 is still holding Offsite!
	indep, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "stack.update",
		Target: jobs.JobTarget{Kind: "stack", ID: "immich", Label: "Immich"},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForJobState(t, svc, indep.ID, jobs.StateCompleted)

	// Release b1 and verify b2 runs strictly before b3 (FIFO request order).
	close(release1)
	waitForJobState(t, svc, b1.ID, jobs.StateCompleted)
	waitForJobState(t, svc, b2.ID, jobs.StateCompleted)
	waitForJobState(t, svc, b3.ID, jobs.StateCompleted)

	mu.Lock()
	gotOrder := slices.Clone(backupOrder)
	mu.Unlock()
	wantOrder := []int64{b1.ID, b2.ID, b3.ID}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("conflicting execution order = %v, want %v", gotOrder, wantOrder)
	}
}

func TestCancelQueuedHandoffAndRunning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	// 1. Cancel a queued job before start; Run must never be called.
	releaseBlocker := make(chan struct{})
	blockerStarted := make(chan struct{})
	var queuedRan atomic.Int32

	svc.RegisterAction("safe.op", jobs.ActionHandler{
		Feature:                 "backups",
		CancellableWhileRunning: true,
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "res:1", WaitCode: "resource_busy"}}, nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			if rc.Job.Target.ID == "blocker" {
				close(blockerStarted)
				select {
				case <-releaseBlocker:
					return jobs.RunResult{State: jobs.StateCompleted}
				case <-ctx.Done():
					return jobs.RunResult{State: jobs.StateCanceled}
				}
			}
			queuedRan.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	// 2. Cancel during handoff (while Validate is running before start).
	inValidate := make(chan struct{})
	releaseValidate := make(chan struct{})
	var handoffRan atomic.Int32
	var validateCount atomic.Int32

	svc.RegisterAction("handoff.op", jobs.ActionHandler{
		Feature: "stacks",
		Validate: func(ctx context.Context, _ jobs.EnqueueRequest) error {
			// Enqueue calls Validate once (fast), then pre-start handoff calls it a second time.
			if validateCount.Add(1) == 2 {
				close(inValidate)
				select {
				case <-releaseValidate:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			handoffRan.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	// 3. Running job that cannot be canceled safely refuses cancel while running.
	unsafeStarted := make(chan struct{})
	releaseUnsafe := make(chan struct{})
	svc.RegisterAction("unsafe.op", jobs.ActionHandler{
		Feature:                 "storage",
		CancellableWhileRunning: false,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			close(unsafeStarted)
			<-releaseUnsafe
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	startQueue(t, svc)

	// Enqueue blocker and queued waiter.
	jBlocker, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "safe.op",
		Target: jobs.JobTarget{Kind: "backup", ID: "blocker", Label: "Blocker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-blockerStarted

	jQueued, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "safe.op",
		Target: jobs.JobTarget{Kind: "backup", ID: "waiter", Label: "Waiter"},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForWaitReason(t, svc, jQueued.ID, "resource_busy", jBlocker.ID)

	// Cancel queued waiter.
	canceledQueued, err := svc.Cancel(ctx, jQueued.ID)
	if err != nil {
		t.Fatalf("cancel queued: %v", err)
	}
	if canceledQueued.State != jobs.StateCanceled {
		t.Fatalf("canceled queued state = %s, want canceled", canceledQueued.State)
	}

	// Cancel running cancellable blocker.
	canceledRunning, err := svc.Cancel(ctx, jBlocker.ID)
	if err != nil {
		t.Fatalf("cancel running: %v", err)
	}
	if canceledRunning.State != jobs.StateCanceled {
		waitForJobState(t, svc, jBlocker.ID, jobs.StateCanceled)
	}
	if queuedRan.Load() != 0 {
		t.Fatalf("canceled queued job ran %d times", queuedRan.Load())
	}

	// Cancel during handoff (mid-Validate before start).
	jHandoff, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "handoff.op",
		Target: jobs.JobTarget{Kind: "stack", ID: "immich", Label: "Immich"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-inValidate
	canceledHandoff, err := svc.Cancel(ctx, jHandoff.ID)
	close(releaseValidate)
	if err != nil {
		t.Fatalf("cancel during handoff: %v", err)
	}
	if canceledHandoff.State != jobs.StateCanceled {
		t.Fatalf("handoff cancel state = %s, want canceled", canceledHandoff.State)
	}
	if handoffRan.Load() != 0 {
		t.Fatalf("job canceled during handoff still executed Run (%d times)", handoffRan.Load())
	}

	// Running non-cancellable job refuses cancellation and finishes normally.
	jUnsafe, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "unsafe.op",
		Target: jobs.JobTarget{Kind: "disk", ID: "sdc", Label: "sdc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-unsafeStarted
	if _, err := svc.Cancel(ctx, jUnsafe.ID); !errors.Is(err, jobs.ErrNotCancellable) {
		t.Fatalf("cancel non-cancellable err = %v, want ErrNotCancellable", err)
	}
	close(releaseUnsafe)
	waitForJobState(t, svc, jUnsafe.ID, jobs.StateCompleted)
}

func TestStaleApprovalRecheckAtStartAndRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	var mu sync.Mutex
	approvedRev := "rev-1"
	releaseFirst := make(chan struct{})
	firstStarted := make(chan struct{})
	var secondRuns atomic.Int32

	svc.RegisterAction("stack.update", jobs.ActionHandler{
		Feature:   "stacks",
		Retryable: true,
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "stack:" + req.Target.ID, WaitCode: "stack_busy"}}, nil
		},
		Validate: func(_ context.Context, req jobs.EnqueueRequest) error {
			want, _ := req.Payload["rev"].(string)
			mu.Lock()
			cur := approvedRev
			mu.Unlock()
			if want != "" && want != cur {
				return &jobs.ValidationError{
					Code:    "stale_approval",
					Message: fmt.Sprintf("Approved commit changed from %s to %s.", want, cur),
				}
			}
			return nil
		},
		Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
			if rc.Payload["slot"] == "first" {
				close(firstStarted)
				<-releaseFirst
			} else {
				secondRuns.Add(1)
			}
			return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
		},
	})

	startQueue(t, svc)

	j1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:  "stack.update",
		Target:  jobs.JobTarget{Kind: "stack", ID: "immich", Label: "Immich"},
		Payload: map[string]any{"rev": "rev-1", "slot": "first"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-firstStarted

	// Queue j2 while rev-1 is still approved.
	j2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:  "stack.update",
		Target:  jobs.JobTarget{Kind: "stack", ID: "immich", Label: "Immich"},
		Payload: map[string]any{"rev": "rev-1", "slot": "second"},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForWaitReason(t, svc, j2.ID, "stack_busy", j1.ID)

	// Approval changes while j2 is queued!
	mu.Lock()
	approvedRev = "rev-2"
	mu.Unlock()

	close(releaseFirst)
	waitForJobState(t, svc, j1.ID, jobs.StateCompleted)

	// j2 rechecks at start, sees stale approval, fails without calling Run.
	failed := waitForJobState(t, svc, j2.ID, jobs.StateFailed)
	if failed.Error == nil || failed.Error.Code != "stale_approval" {
		t.Fatalf("j2 error = %+v, want stale_approval", failed.Error)
	}
	if secondRuns.Load() != 0 {
		t.Fatalf("stale job executed Run %d times", secondRuns.Load())
	}

	// Retry while still stale must be refused immediately without creating a new job.
	var ve *jobs.ValidationError
	if _, err := svc.Retry(ctx, j2.ID); !errors.As(err, &ve) || ve.Code != "stale_approval" {
		t.Fatalf("retry while stale err = %v, want ValidationError stale_approval", err)
	}

	// Once approval matches rev-1 again, retry succeeds as attempt 2 linked to j2.
	mu.Lock()
	approvedRev = "rev-1"
	mu.Unlock()

	j3, err := svc.Retry(ctx, j2.ID)
	if err != nil {
		t.Fatalf("retry after valid approval: %v", err)
	}
	if j3.Attempt != 2 || j3.RetryOf == nil || *j3.RetryOf != j2.ID {
		t.Fatalf("j3 retry metadata = %+v", j3)
	}
	waitForJobState(t, svc, j3.ID, jobs.StateCompleted)
	if secondRuns.Load() != 1 {
		t.Fatalf("retried job ran %d times, want 1", secondRuns.Load())
	}
}

func TestRestartReconciliationNoWriteReplayAndPreserveQueued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "homelab.db")

	// ---- Daemon 1: start a restore (write), an external backup runner, a buggy
	// write action, and a queued waiting build, then shut down mid-job! ----
	st1, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	svc1 := jobs.New(st1, nil)
	svc1.SetBootID("boot-1")

	var restoreRuns atomic.Int32
	var backupRuns atomic.Int32
	var buildRuns atomic.Int32
	var buggyWriteRuns atomic.Int32

	restoreStarted := make(chan struct{})
	backupStarted := make(chan struct{})
	buggyStarted := make(chan struct{})

	svc1.RegisterAction("restore.stacks", jobs.ActionHandler{
		Feature:         "restore",
		ReconcilePolicy: jobs.ReconcileInterrupt,
		Retryable:       true,
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "stack:immich", WaitCode: "stack_busy"}}, nil
		},
		Run: func(ctx context.Context, _ *jobs.RunContext) jobs.RunResult {
			restoreRuns.Add(1)
			close(restoreStarted)
			<-ctx.Done()
			return jobs.RunResult{State: jobs.StateInterrupted}
		},
	})
	svc1.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:         "backups",
		ReconcilePolicy: jobs.ReconcileReconnect,
		Retryable:       true,
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "backup-dest:offsite", WaitCode: "backup_destination_busy"}}, nil
		},
		Run: func(ctx context.Context, _ *jobs.RunContext) jobs.RunResult {
			backupRuns.Add(1)
			close(backupStarted)
			<-ctx.Done()
			return jobs.RunResult{State: jobs.StateInterrupted}
		},
	})
	svc1.RegisterAction("storage.disk_remove", jobs.ActionHandler{
		Feature:         "storage",
		ReconcilePolicy: jobs.ReconcileInterrupt,
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "pool:p1", WaitCode: "storage_busy"}}, nil
		},
		Run: func(ctx context.Context, _ *jobs.RunContext) jobs.RunResult {
			buggyWriteRuns.Add(1)
			close(buggyStarted)
			<-ctx.Done()
			return jobs.RunResult{State: jobs.StateInterrupted}
		},
	})
	svc1.RegisterAction("stack.update", jobs.ActionHandler{
		Feature:   "stacks",
		Retryable: true,
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "stack:immich", WaitCode: "stack_busy"}}, nil
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			buildRuns.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	go func() { done1 <- svc1.Run(ctx1) }()

	jRestore, err := svc1.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "restore.stacks",
		Target: jobs.JobTarget{Kind: "stacks", ID: "immich", Label: "immich"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-restoreStarted

	jBackup, err := svc1.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "backup.run",
		Target: jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-backupStarted

	jBuggy, err := svc1.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "storage.disk_remove",
		Target: jobs.JobTarget{Kind: "disk", ID: "sdc", Label: "sdc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-buggyStarted

	// Queue a waiting build behind jRestore (on stack:immich) and a queued backup behind jBackup.
	jBuild, err := svc1.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "stack.update",
		Target: jobs.JobTarget{Kind: "stack", ID: "immich", Label: "Immich"},
	})
	if err != nil {
		t.Fatal(err)
	}
	jBackup2, err := svc1.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "backup.run",
		Target: jobs.JobTarget{Kind: "backup", ID: "2", Label: "Photos"},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForWaitReason(t, svc1, jBuild.ID, "stack_busy", jRestore.ID)
	waitForWaitReason(t, svc1, jBackup2.ID, "backup_destination_busy", jBackup.ID)

	// Stop Daemon 1 mid-job and close SQLite!
	cancel1()
	if err := <-done1; err != nil {
		t.Fatalf("daemon 1 shutdown: %v", err)
	}
	if err := st1.Close(); err != nil {
		t.Fatal(err)
	}

	// ---- Daemon 2: reopen SQLite, reconcile BEFORE dispatch! ----
	st2, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	svc2 := jobs.New(st2, nil)
	svc2.SetBootID("boot-1") // same boot (daemon restart)

	var adoptedCalls atomic.Int32
	releaseAdopted := make(chan struct{})
	adoptedStarted := make(chan struct{})

	svc2.RegisterAction("restore.stacks", jobs.ActionHandler{
		Feature:         "restore",
		ReconcilePolicy: jobs.ReconcileInterrupt,
		Retryable:       true,
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "stack:immich", WaitCode: "stack_busy"}}, nil
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			restoreRuns.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	svc2.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:         "backups",
		ReconcilePolicy: jobs.ReconcileReconnect,
		Retryable:       true,
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "backup-dest:offsite", WaitCode: "backup_destination_busy"}}, nil
		},
		Reconcile: func(_ context.Context, job jobs.Job, _ map[string]any, rebooted bool) jobs.ReconcileDecision {
			if rebooted {
				return jobs.ReconcileDecision{Action: jobs.ReconcileActionInterrupt}
			}
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionAdopt,
				Attach: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
					adoptedCalls.Add(1)
					close(adoptedStarted)
					<-releaseAdopted
					return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
				},
			}
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			backupRuns.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
		},
	})
	// Even if a write action's reconciler mistakenly asks for Requeue, the queue
	// refuses because ReconcilePolicy is ReconcileInterrupt!
	svc2.RegisterAction("storage.disk_remove", jobs.ActionHandler{
		Feature:         "storage",
		ReconcilePolicy: jobs.ReconcileInterrupt,
		Reconcile: func(_ context.Context, _ jobs.Job, _ map[string]any, _ bool) jobs.ReconcileDecision {
			return jobs.ReconcileDecision{Action: jobs.ReconcileActionRequeue}
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			buggyWriteRuns.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	svc2.RegisterAction("stack.update", jobs.ActionHandler{
		Feature:   "stacks",
		Retryable: true,
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "stack:immich", WaitCode: "stack_busy"}}, nil
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			buildRuns.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
		},
	})

	startQueue(t, svc2)

	// 1. Interrupted restore is marked Interrupted and NEVER replayed automatically!
	gotRestore := waitForJobState(t, svc2, jRestore.ID, jobs.StateInterrupted)
	if restoreRuns.Load() != 1 {
		t.Fatalf("restore ran %d times across restart, want 1 (never replayed)", restoreRuns.Load())
	}
	if !gotRestore.CanRetry {
		t.Fatalf("interrupted restore should allow explicit retry")
	}

	// 2. Buggy write reconciler asking for Requeue is refused and marked Interrupted!
	waitForJobState(t, svc2, jBuggy.ID, jobs.StateInterrupted)
	if buggyWriteRuns.Load() != 1 {
		t.Fatalf("buggy write job ran %d times across restart, want 1", buggyWriteRuns.Load())
	}

	// 3. Queued build waiting behind the interrupted restore is preserved and runs once!
	waitForJobState(t, svc2, jBuild.ID, jobs.StateCompleted)
	if buildRuns.Load() != 1 {
		t.Fatalf("queued build ran %d times, want 1", buildRuns.Load())
	}

	// 4. Surviving backup was adopted (not started a second time), and jBackup2 waits until it finishes!
	<-adoptedStarted
	if adoptedCalls.Load() != 1 || backupRuns.Load() != 1 {
		t.Fatalf("adopted=%d backupRuns=%d, want 1 and 1 (no duplicate start)", adoptedCalls.Load(), backupRuns.Load())
	}
	waitForWaitReason(t, svc2, jBackup2.ID, "backup_destination_busy", jBackup.ID)

	close(releaseAdopted)
	waitForJobState(t, svc2, jBackup.ID, jobs.StateCompleted)
	waitForJobState(t, svc2, jBackup2.ID, jobs.StateCompleted)
	if backupRuns.Load() != 2 { // jBackup once in daemon 1 + jBackup2 once in daemon 2
		t.Fatalf("total backup Run calls = %d, want 2", backupRuns.Load())
	}

	// 5. Explicit retry of interrupted restore creates linked attempt 2 and runs cleanly.
	retryRestore, err := svc2.Retry(ctx, jRestore.ID)
	if err != nil {
		t.Fatalf("explicit retry of interrupted restore: %v", err)
	}
	if retryRestore.Attempt != 2 || retryRestore.RetryOf == nil || *retryRestore.RetryOf != jRestore.ID {
		t.Fatalf("retryRestore = %+v", retryRestore)
	}
	waitForJobState(t, svc2, retryRestore.ID, jobs.StateCompleted)
	if restoreRuns.Load() != 2 {
		t.Fatalf("restoreRuns after explicit retry = %d, want 2", restoreRuns.Load())
	}
}

func TestRebootDetectionAndDuplicateDispatchPrevention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "reboot.db")

	st1, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	svc1 := jobs.New(st1, nil)
	svc1.SetBootID("boot-A")

	// Persist a running job from boot-A.
	jRun, err := svc1.Create(ctx, jobs.CreateRequest{
		Feature:   "restore",
		Action:    "restore.stacks",
		Target:    jobs.JobTarget{Kind: "stacks", ID: "immich", Label: "immich"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = st1.Close()

	// Reopen with a different boot ID (host rebooted).
	st2, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	svc2 := jobs.New(st2, nil)
	svc2.SetBootID("boot-B")

	var sawRebooted atomic.Bool
	svc2.RegisterAction("restore.stacks", jobs.ActionHandler{
		Feature: "restore",
		Reconcile: func(_ context.Context, _ jobs.Job, _ map[string]any, rebooted bool) jobs.ReconcileDecision {
			sawRebooted.Store(rebooted)
			return jobs.ReconcileDecision{Action: jobs.ReconcileActionInterrupt}
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	var runCount atomic.Int32
	svc2.RegisterAction("single.op", jobs.ActionHandler{
		Feature: "system",
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			runCount.Add(1)
			time.Sleep(30 * time.Millisecond)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	startQueue(t, svc2)

	got := waitForJobState(t, svc2, jRun.ID, jobs.StateInterrupted)
	if !sawRebooted.Load() || got.Error == nil || !strings.Contains(got.Error.Message, "host reboot") {
		t.Fatalf("reboot reconcile: sawRebooted=%v err=%+v", sawRebooted.Load(), got.Error)
	}

	// Duplicate active dedupe_key is refused; single job executes exactly once.
	j1, err := svc2.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "single.op",
		Target:    jobs.JobTarget{Kind: "host", ID: "host"},
		DedupeKey: "boot:boot-B",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "single.op",
		Target:    jobs.JobTarget{Kind: "host", ID: "host"},
		DedupeKey: "boot:boot-B",
	}); !errors.Is(err, jobs.ErrDuplicateActive) {
		t.Fatalf("duplicate active dedupe_key err = %v, want ErrDuplicateActive", err)
	}
	waitForJobState(t, svc2, j1.ID, jobs.StateCompleted)
	if runCount.Load() != 1 {
		t.Fatalf("single.op ran %d times, want 1", runCount.Load())
	}
}

func TestCancelRetryHTTPAndAuthorization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	authSvc := auth.New(st, nil)
	if err := authSvc.SetPassword(ctx, "correct-horse-battery-staple"); err != nil {
		t.Fatal(err)
	}

	// Operator-only action (e.g., backup restore) vs control-scoped action (e.g., stack start).
	svc.RegisterAction("restore.stacks", jobs.ActionHandler{
		Feature:       "restore",
		RequiredScope: httpx.ScopeOperator,
		Retryable:     true,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	svc.RegisterAction("stack.start", jobs.ActionHandler{
		Feature:       "stacks",
		RequiredScope: httpx.ScopeControl,
		Retryable:     true,
		Authorize: func(ctx context.Context, req jobs.AuthRequest) error {
			// A stack with control scope may only control its own stack in this check.
			if caller, isStack := httpx.CallerStack(ctx); isStack && caller != req.Target.ID {
				return httpx.Forbidden("forbidden", "stack %q cannot control stack %q", caller, req.Target.ID)
			}
			return nil
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	opMux := http.NewServeMux()
	stackMux := http.NewServeMux()
	apis := httpx.APIs{
		Operator: httpx.NewAPI(opMux, "op", "1"),
		Stack:    httpx.NewAPI(stackMux, "stack", "1"),
	}
	// Simulate stack API caller middleware injecting CallerStack from a header in tests.
	stackAuth := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stack := r.Header.Get("X-Test-Stack"); stack != "" {
			r = r.WithContext(httpx.WithCallerStack(r.Context(), stack))
		}
		stackMux.ServeHTTP(w, r)
	})
	jobs.NewHTTP(svc).Register(apis)
	auth.NewHTTP(authSvc).Register(apis)

	opSrv := httptest.NewServer(opMux)
	defer opSrv.Close()
	webSrv := httptest.NewServer(auth.Gate(authSvc)(opMux))
	defer webSrv.Close()
	stackSrv := httptest.NewServer(stackAuth)
	defer stackSrv.Close()

	// Seed a queued operator-only job and a failed control-scoped job (before starting queue).
	jOp, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:       "restore",
		Action:        "restore.stacks",
		Target:        jobs.JobTarget{Kind: "stacks", ID: "immich", Label: "immich"},
		Initiator:     jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		RequiredScope: httpx.ScopeOperator,
		State:         jobs.StateQueued,
		Retryable:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	jCtrl, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:       "stacks",
		Action:        "stack.start",
		Target:        jobs.JobTarget{Kind: "stack", ID: "ha-bridge", Label: "HA Bridge"},
		Initiator:     jobs.JobInitiator{Kind: jobs.InitiatorStack, Name: "ha-bridge"},
		RequiredScope: httpx.ScopeControl,
		State:         jobs.StateFailed,
		Retryable:     true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Dashboard web socket rejects unauthenticated same-origin cancel/retry (401).
	unauthReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/jobs/%d/cancel", webSrv.URL, jOp.ID), nil)
	unauthReq.Header.Set("Origin", webSrv.URL)
	resp, err := http.DefaultClient.Do(unauthReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated web cancel = %d, want 401", resp.StatusCode)
	}

	// 2. Stack with control scope CANNOT cancel an operator-only job (403 forbidden).
	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/jobs/%d/cancel", stackSrv.URL, jOp.ID), nil)
	req.Header.Set("X-Test-Stack", "ha-bridge")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("stack cancel of operator job = %d, want 403", resp.StatusCode)
	}

	// 3. Another stack CANNOT retry ha-bridge's control-scoped job (handler Authorize returns 403).
	req, _ = http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/jobs/%d/retry", stackSrv.URL, jCtrl.ID), nil)
	req.Header.Set("X-Test-Stack", "other-stack")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthorized stack retry = %d, want 403", resp.StatusCode)
	}

	// 4. Owning stack with control scope CAN retry its control-scoped job (201 Created).
	req, _ = http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/jobs/%d/retry", stackSrv.URL, jCtrl.ID), nil)
	req.Header.Set("X-Test-Stack", "ha-bridge")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var retried jobs.Job
	_ = json.NewDecoder(resp.Body).Decode(&retried)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || retried.Attempt != 2 || retried.RetryOf == nil || *retried.RetryOf != jCtrl.ID || retried.Initiator.Kind != jobs.InitiatorStack || retried.Initiator.Name != "ha-bridge" {
		t.Fatalf("authorized stack retry = %d %+v", resp.StatusCode, retried)
	}

	// 5. Operator cancels the queued operator-only job via HTTP (200 OK).
	resp, err = http.Post(fmt.Sprintf("%s/api/jobs/%d/cancel", opSrv.URL, jOp.ID), "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var canceled jobs.Job
	_ = json.NewDecoder(resp.Body).Decode(&canceled)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || canceled.State != jobs.StateCanceled {
		t.Fatalf("operator cancel = %d %+v", resp.StatusCode, canceled)
	}

	// 6. Operator retries the canceled job via HTTP (201 Created).
	resp, err = http.Post(fmt.Sprintf("%s/api/jobs/%d/retry", opSrv.URL, jOp.ID), "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var opRetry jobs.Job
	_ = json.NewDecoder(resp.Body).Decode(&opRetry)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || opRetry.Attempt != 2 || opRetry.RetryOf == nil || *opRetry.RetryOf != jOp.ID {
		t.Fatalf("operator retry = %d %+v", resp.StatusCode, opRetry)
	}
}

func TestDispatchBatchesWaitReasonUpdatesInOneTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	releaseFirst := make(chan struct{})
	releaseRest := make(chan struct{})
	started := make(chan int64, 32)
	var firstID atomic.Int64

	svc.RegisterAction("stack.update", jobs.ActionHandler{
		Feature: "stacks",
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "stack:" + req.Target.ID}}, nil
		},
		Run: func(runCtx context.Context, rc *jobs.RunContext) jobs.RunResult {
			started <- rc.Job.ID
			if rc.Job.ID == firstID.Load() {
				<-releaseFirst
			} else {
				select {
				case <-releaseRest:
				case <-runCtx.Done():
					return jobs.RunResult{State: jobs.StateCanceled}
				}
			}
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	startQueue(t, svc)
	defer close(releaseRest)

	const waiters = 30
	allIDs := make([]int64, 0, waiters+1)
	for i := range waiters + 1 {
		j, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action:    "stack.update",
			Target:    jobs.JobTarget{Kind: "stack", ID: "alpha", Label: "Alpha"},
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		})
		if err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
		if i == 0 {
			firstID.Store(j.ID)
		}
		allIDs = append(allIDs, j.ID)
	}

	// Wait for job 1 to start and all 30 waiters to record their initial wait on job 1.
	gotFirst := <-started
	if gotFirst != allIDs[0] {
		t.Fatalf("first started = %d, want %d", gotFirst, allIDs[0])
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		last, err := svc.Get(ctx, allIDs[len(allIDs)-1])
		if err == nil && last.Wait != nil && last.Wait.BlockingJobID != nil && *last.Wait.BlockingJobID == allIDs[0] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiters did not settle on job %d: last=%+v", allIDs[0], last)
		}
		time.Sleep(5 * time.Millisecond)
	}

	_, ch, cancel, err := svc.Subscribe(ctx)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	var evMu sync.Mutex
	publishedForSecond := make(map[int64]bool, waiters)
	doneDrain := make(chan struct{})
	go func() {
		defer close(doneDrain)
		for ev := range ch {
			if ev.Job.Wait != nil && ev.Job.Wait.BlockingJobID != nil && *ev.Job.Wait.BlockingJobID == allIDs[1] {
				evMu.Lock()
				publishedForSecond[ev.Job.ID] = true
				evMu.Unlock()
			}
		}
	}()

	commitsBefore := st.WriteCommits()
	txBefore := st.TxCommits()
	close(releaseFirst)

	gotSecond := <-started
	if gotSecond != allIDs[1] {
		cancel()
		<-doneDrain
		t.Fatalf("second started = %d, want %d", gotSecond, allIDs[1])
	}

	deadline = time.Now().Add(5 * time.Second)
	for {
		evMu.Lock()
		pubCount := len(publishedForSecond)
		evMu.Unlock()
		if pubCount == waiters-1 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-doneDrain
			t.Fatalf("published wait updates for %d/%d waiters", pubCount, waiters-1)
		}
		time.Sleep(5 * time.Millisecond)
	}

	commits := st.WriteCommits() - commitsBefore
	txCommits := st.TxCommits() - txBefore
	cancel()
	<-doneDrain

	// Job 1 finish (1) + job 2 Running transition (1) + batched wait update for
	// all 29 remaining waiters (1) = 3 commits. Previously this took ~31 commits.
	if commits > 4 {
		t.Fatalf("blocking job handoff with %d waiters performed %d write commits (tx=%d), want <= 4", waiters-1, commits, txCommits)
	}
	t.Logf("blocking job handoff with %d waiters: %d write commits (%d tx)", waiters-1, commits, txCommits)

	for _, id := range allIDs[2:] {
		got, err := svc.Get(ctx, id)
		if err != nil {
			t.Fatalf("get waiter %d: %v", id, err)
		}
		if got.Wait == nil || got.Wait.BlockingJobID == nil || *got.Wait.BlockingJobID != allIDs[1] {
			t.Fatalf("waiter %d wait = %+v, want blocking_job_id=%d", id, got.Wait, allIDs[1])
		}
	}
}

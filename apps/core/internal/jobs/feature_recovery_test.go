package jobs_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store/storetest"
)

func TestFeatureRecoveryGatesDispatchAndKeepsSingleAdoptionOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	svc.SetBootID("boot-1")

	// Seed a surviving Running backup, a conflicting Queued backup waiter,
	// a Queued stack job, and an independent Queued storage job.
	jSurviving, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:         "backups",
		Action:          "backup.run",
		Target:          jobs.JobTarget{Kind: "backup", ID: "nightly", Label: "Nightly"},
		Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "Nightly"},
		State:           jobs.StateRunning,
		ReconcilePolicy: jobs.ReconcileReconnect,
		Locks:           []jobs.Lock{{Key: "backup-dest:offsite", WaitCode: "backup_destination_busy"}},
		Links:           jobs.JobLinks{FeatureRecordKind: "backup_run", FeatureRecordID: "42"},
	})
	if err != nil {
		t.Fatal(err)
	}
	jWaiter, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "photos", Label: "Photos"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateQueued,
		Locks:     []jobs.Lock{{Key: "backup-dest:offsite", WaitCode: "backup_destination_busy"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	jStack, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.update",
		Target:    jobs.JobTarget{Kind: "stack", ID: "immich", Label: "Immich"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateQueued,
		Locks:     []jobs.Lock{{Key: "stack:immich", WaitCode: "stack_busy"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	jStorage, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "storage",
		Action:    "storage.check",
		Target:    jobs.JobTarget{Kind: "pool", ID: "main", Label: "Main"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateQueued,
		Locks:     []jobs.Lock{{Key: "pool:main", WaitCode: "storage_busy"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Gate backups and stacks until their startup recovery finishes; storage is already ready.
	svc.RequireFeatureReady("backups", "stacks")

	// Simulated owning feature adoption state for backups (single owner).
	var featureAdopted atomic.Bool
	var adoptionOwners atomic.Int32
	survivingDone := make(chan struct{})
	observerAttached := make(chan struct{})

	var backupReconciles atomic.Int32
	var survivingRuns atomic.Int32
	var waiterRuns atomic.Int32
	var waiterSawSurvivingDone atomic.Bool

	svc.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:         "backups",
		ReconcilePolicy: jobs.ReconcileReconnect,
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "backup-dest:offsite", WaitCode: "backup_destination_busy"}}, nil
		},
		Reconcile: func(_ context.Context, job jobs.Job, _ map[string]any, _ bool) jobs.ReconcileDecision {
			backupReconciles.Add(1)
			// Reconcile must only run after the owning feature already adopted
			// the surviving runner, and must attach as an observer instead of
			// starting a second adoption.
			if !featureAdopted.Load() {
				t.Errorf("backup.run Reconcile ran before backups feature finished adoption")
			}
			return jobs.ReconcileDecision{
				Action: jobs.ReconcileActionAdopt,
				Attach: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
					close(observerAttached)
					<-survivingDone
					return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
				},
			}
		},
		Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
			if rc.Job.ID == jSurviving.ID {
				survivingRuns.Add(1)
				return jobs.RunResult{State: jobs.StateCompleted}
			}
			waiterRuns.Add(1)
			select {
			case <-survivingDone:
				waiterSawSurvivingDone.Store(true)
			default:
			}
			return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
		},
	})

	// Simulated stacks recovery (InterruptStackUpdates sweep).
	var stacksSwept atomic.Bool
	var stackRuns atomic.Int32
	var stackStartedAfterSweep atomic.Bool
	svc.RegisterAction("stack.update", jobs.ActionHandler{
		Feature: "stacks",
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "stack:immich", WaitCode: "stack_busy"}}, nil
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			stackRuns.Add(1)
			stackStartedAfterSweep.Store(stacksSwept.Load())
			return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
		},
	})

	var storageRuns atomic.Int32
	svc.RegisterAction("storage.check", jobs.ActionHandler{
		Feature: "storage",
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			storageRuns.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	startQueue(t, svc)

	// 1. Independent ungated feature (storage) runs immediately while backups & stacks recover.
	waitForJobState(t, svc, jStorage.ID, jobs.StateCompleted)
	if storageRuns.Load() != 1 {
		t.Fatalf("storage runs = %d, want 1", storageRuns.Load())
	}

	// 2. Gated features wait with feature_recovering; neither Reconcile nor Run has fired.
	waitForRecovering := func(id int64) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			j, err := svc.Get(ctx, id)
			if err == nil && j.State == jobs.StateQueued && j.Wait != nil && j.Wait.Code == "feature_recovering" {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		j, _ := svc.Get(ctx, id)
		t.Fatalf("job %d state=%s wait=%+v, want queued/feature_recovering", id, j.State, j.Wait)
	}
	waitForRecovering(jWaiter.ID)
	waitForRecovering(jStack.ID)
	if backupReconciles.Load() != 0 || waiterRuns.Load() != 0 || stackRuns.Load() != 0 {
		t.Fatalf("work started before feature recovery: reconciles=%d waiterRuns=%d stackRuns=%d",
			backupReconciles.Load(), waiterRuns.Load(), stackRuns.Load())
	}

	// 3. Delayed backups recovery adopts the surviving runner ONCE, then marks backups ready.
	time.Sleep(50 * time.Millisecond)
	adoptionOwners.Add(1)
	featureAdopted.Store(true)
	svc.MarkFeatureReady("backups")

	// Observer attaches to the already-adopted surviving runner; conflicting waiter stays queued behind it.
	select {
	case <-observerAttached:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Jobs to attach observer to surviving backup")
	}
	waitForWaitReason(t, svc, jWaiter.ID, "backup_destination_busy", jSurviving.ID)
	if survivingRuns.Load() != 0 || waiterRuns.Load() != 0 || adoptionOwners.Load() != 1 {
		t.Fatalf("unexpected backup state during surviving run: survivingRuns=%d waiterRuns=%d owners=%d",
			survivingRuns.Load(), waiterRuns.Load(), adoptionOwners.Load())
	}

	// Surviving runner finishes -> waiter starts once and completes.
	close(survivingDone)
	waitForJobState(t, svc, jSurviving.ID, jobs.StateCompleted)
	waitForJobState(t, svc, jWaiter.ID, jobs.StateCompleted)
	if !waiterSawSurvivingDone.Load() || waiterRuns.Load() != 1 || backupReconciles.Load() != 1 {
		t.Fatalf("waiterSawSurvivingDone=%v waiterRuns=%d reconciles=%d",
			waiterSawSurvivingDone.Load(), waiterRuns.Load(), backupReconciles.Load())
	}

	// 4. Delayed stacks recovery finishes InterruptStackUpdates sweep, then marks stacks ready.
	if stackRuns.Load() != 0 {
		t.Fatalf("stack job started before stacks recovery finished")
	}
	stacksSwept.Store(true)
	svc.MarkFeatureReady("stacks")

	waitForJobState(t, svc, jStack.ID, jobs.StateCompleted)
	if !stackStartedAfterSweep.Load() || stackRuns.Load() != 1 {
		t.Fatalf("stackStartedAfterSweep=%v stackRuns=%d, want true and 1", stackStartedAfterSweep.Load(), stackRuns.Load())
	}
}

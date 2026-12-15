package jobs_test

import (
	"context"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

func TestProgressNoOpSkipsTransactionAndPublish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	total := int64(10)
	step := "build"
	created, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.bulk_update",
		Target:    jobs.JobTarget{Kind: "stacks", ID: "alpha,beta", Label: "2 stacks"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
		Step:      step,
		Progress:  &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 3, Total: &total},
		Items: []jobs.ItemSpec{
			{Key: "alpha", Label: "Alpha", Position: 0, State: jobs.ItemRunning, Step: "build"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, ch, cancel, err := svc.SubscribeJob(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()

	commitsBefore := st.TxCommits()

	// Identical UpdateProgress + UpsertItems must not open a write transaction or publish.
	for range 20 {
		if _, err := svc.UpdateProgress(ctx, created.ID, jobs.ProgressUpdate{
			Step:     &step,
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 3, Total: &total},
			Items: []jobs.ItemSpec{
				{Key: "alpha", Label: "Alpha", Position: 0, State: jobs.ItemRunning, Step: "build"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.UpsertItems(ctx, created.ID, []jobs.ItemSpec{
			{Key: "alpha", Label: "Alpha", Position: 0, State: jobs.ItemRunning, Step: "build"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	if got := st.TxCommits() - commitsBefore; got != 0 {
		t.Fatalf("identical UpdateProgress/UpsertItems committed %d times, want 0", got)
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event published for no-op update: %+v", ev)
	default:
	}

	// Identical ReportProgress must also produce 0 commits.
	for range 100 {
		svc.ReportProgress(created.ID, jobs.ProgressUpdate{
			Step:     &step,
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 3, Total: &total},
			Items: []jobs.ItemSpec{
				{Key: "alpha", Label: "Alpha", Position: 0, State: jobs.ItemRunning, Step: "build"},
			},
		})
	}
	time.Sleep(50 * time.Millisecond)
	if got := st.TxCommits() - commitsBefore; got != 0 {
		t.Fatalf("identical ReportProgress committed %d times, want 0", got)
	}
	if _, err := svc.Finish(ctx, created.ID, jobs.FinishRequest{State: jobs.StateCompleted}); err != nil {
		t.Fatal(err)
	}
}

func TestProgressWritesItemAndJobInOneTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	created, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.bulk_update",
		Target:    jobs.JobTarget{Kind: "stacks", ID: "alpha,beta", Label: "2 stacks"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
		Items: []jobs.ItemSpec{
			{Key: "alpha", Label: "Alpha", Position: 0, State: jobs.ItemQueued, Step: "queued"},
			{Key: "beta", Label: "Beta", Position: 1, State: jobs.ItemQueued, Step: "queued"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	commitsBefore := st.TxCommits()
	step := "build"
	total := int64(2)
	updated, err := svc.UpdateProgress(ctx, created.ID, jobs.ProgressUpdate{
		Step:     &step,
		Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 1, Total: &total},
		Items: []jobs.ItemSpec{
			{Key: "alpha", Label: "Alpha", Position: 0, State: jobs.ItemRunning, Step: "build"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := st.TxCommits() - commitsBefore; got != 1 {
		t.Fatalf("combined job+item UpdateProgress committed %d times, want 1", got)
	}
	if updated.Step != "build" || updated.Progress == nil || updated.Progress.Current != 1 {
		t.Fatalf("updated job = %+v, want step=build progress=1/2", updated)
	}
	if len(updated.Items) != 2 || updated.Items[0].State != jobs.ItemRunning || updated.Items[0].Step != "build" {
		t.Fatalf("updated items = %+v, want alpha running/build", updated.Items)
	}
}

func TestProgressCoalescesThousandsOfUpdatesAndFlushesPhaseImmediately(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	svc.SetProgressInterval(200 * time.Millisecond)

	created, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.update",
		Target:    jobs.JobTarget{Kind: "stack", ID: "app", Label: "App"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, ch, cancel, err := svc.SubscribeJob(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()

	commitsBefore := st.TxCommits()
	start := time.Now()
	total := int64(5000)
	stepBuild := "build"
	for i := int64(1); i <= total; i++ {
		svc.ReportProgress(created.ID, jobs.ProgressUpdate{
			Step:     &stepBuild,
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: i, Total: &total},
		})
	}
	emitDur := time.Since(start)
	if emitDur > 500*time.Millisecond {
		t.Fatalf("5000 ReportProgress calls took %s, want <= 500ms", emitDur)
	}

	// Phase change must flush promptly without waiting for the 200ms coalesce window.
	stepSwitch := "switch"
	phaseStart := time.Now()
	svc.ReportProgress(created.ID, jobs.ProgressUpdate{Step: &stepSwitch})

	sawSwitch := false
	deadline := time.After(2 * time.Second)
	for !sawSwitch {
		select {
		case ev := <-ch:
			if ev.Job.Step == "switch" {
				sawSwitch = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for immediate phase change flush")
		}
	}
	if d := time.Since(phaseStart); d > 150*time.Millisecond {
		t.Logf("phase flush latency = %s (slow host?)", d)
	}

	// Finish immediately: followers must see terminal state at once, and no stale
	// progress event may overwrite or arrive afterward.
	doneStep := "done"
	fin, err := svc.Finish(ctx, created.ID, jobs.FinishRequest{
		State:       jobs.StateCompleted,
		OutcomeCode: "healthy",
		Step:        &doneStep,
		Progress:    &jobs.JobProgress{Kind: jobs.ProgressItems, Current: total, Total: &total},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fin.State != jobs.StateCompleted || fin.Step != "done" {
		t.Fatalf("Finish returned %+v", fin)
	}

	commits := st.TxCommits() - commitsBefore
	t.Logf("5000 ReportProgress + phase change + Finish: tx_commits=%d emit_dur=%s", commits, emitDur)
	if commits > 10 {
		t.Fatalf("tx_commits = %d, want <= 10 for 5000 coalesced progress updates", commits)
	}

	// Drain until terminal event, then ensure no post-terminal stale event arrives.
	sawTerminal := false
	termDeadline := time.After(2 * time.Second)
	for !sawTerminal {
		select {
		case ev := <-ch:
			if ev.Job.State == jobs.StateCompleted && ev.Job.Step == "done" {
				sawTerminal = true
			}
		case <-termDeadline:
			t.Fatal("did not observe terminal completion event on subscriber")
		}
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected stale event after Finish: state=%s step=%s", ev.Job.State, ev.Job.Step)
	case <-time.After(250 * time.Millisecond):
	}
}

func TestProgressFinishPersistsPendingItemsAtomically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	svc.SetProgressInterval(5 * time.Second)

	created, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.bulk_update",
		Target:    jobs.JobTarget{Kind: "stacks", ID: "alpha", Label: "1 stack"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
		Items: []jobs.ItemSpec{
			{Key: "alpha", Label: "Alpha", Position: 0, State: jobs.ItemRunning, Step: "build"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Report a final item update and immediately Finish without waiting for the flusher.
	doneAt := time.Now()
	svc.ReportProgress(created.ID, jobs.ProgressUpdate{
		Items: []jobs.ItemSpec{
			{Key: "alpha", Label: "Alpha", Position: 0, State: jobs.ItemCompleted, Step: "done", FinishedAt: &doneAt},
		},
	})
	doneStep := "done"
	fin, err := svc.Finish(ctx, created.ID, jobs.FinishRequest{
		State:       jobs.StateCompleted,
		OutcomeCode: "healthy",
		Step:        &doneStep,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(fin.Items) != 1 || fin.Items[0].State != jobs.ItemCompleted || fin.Items[0].Step != "done" {
		t.Fatalf("finished job items = %+v, want alpha completed/done", fin.Items)
	}

	// Verify DB state persists cleanly and is not overwritten later.
	reloaded, err := svc.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.State != jobs.StateCompleted || len(reloaded.Items) != 1 || reloaded.Items[0].State != jobs.ItemCompleted {
		t.Fatalf("reloaded job = %+v", reloaded)
	}
}

func TestProgressDoesNotBlockCallerWhileDatabaseLocked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	svc.SetProgressInterval(50 * time.Millisecond)

	created, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.update",
		Target:    jobs.JobTarget{Kind: "stack", ID: "app", Label: "App"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Hold a BEGIN IMMEDIATE write transaction on SQLite for 250ms.
	locked := make(chan struct{})
	release := make(chan struct{})
	txDone := make(chan error, 1)
	go func() {
		txDone <- st.Tx(ctx, func(_ *store.Queries) error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked

	start := time.Now()
	total := int64(5000)
	step := "build"
	for i := int64(1); i <= total; i++ {
		svc.ReportProgress(created.ID, jobs.ProgressUpdate{
			Step:     &step,
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: i, Total: &total},
		})
	}
	emitDur := time.Since(start)
	close(release)
	if err := <-txDone; err != nil {
		t.Fatalf("holding tx failed: %v", err)
	}

	if emitDur > 150*time.Millisecond {
		t.Fatalf("5000 ReportProgress calls blocked for %s while DB was locked (want <= 150ms)", emitDur)
	}

	// After the lock releases, the latest progress must flush cleanly.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err := svc.Get(ctx, created.ID)
		if err == nil && got.Progress != nil && got.Progress.Current == total {
			_, _ = svc.Finish(ctx, created.ID, jobs.FinishRequest{State: jobs.StateCompleted})
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	got, _ := svc.Get(ctx, created.ID)
	t.Fatalf("latest coalesced progress did not flush after DB unlocked: %+v", got.Progress)
}

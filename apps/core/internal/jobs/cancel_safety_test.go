package jobs_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store/storetest"
)

func TestSetCancellableFalseRacesCancelNeverCrossesStoppingPoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	type iterState struct {
		ready        chan struct{}
		goRace       chan struct{}
		setErr       error
		enteredWrite bool
		mu           sync.Mutex
	}
	var curMu sync.Mutex
	var cur *iterState

	svc.RegisterAction("disk.swap", jobs.ActionHandler{
		Feature:                 "storage",
		CancellableWhileRunning: true,
		Run: func(rctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			curMu.Lock()
			it := cur
			curMu.Unlock()

			close(it.ready)
			<-it.goRace

			err := rc.SetCancellable(rctx, false)
			it.mu.Lock()
			it.setErr = err
			if err != nil {
				it.mu.Unlock()
				return jobs.RunResult{State: jobs.StateCanceled}
			}
			it.enteredWrite = true
			it.mu.Unlock()
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	startQueue(t, svc)

	var canceledWins, writeWins int
	for i := 0; i < 40; i++ {
		it := &iterState{
			ready:  make(chan struct{}),
			goRace: make(chan struct{}),
		}
		curMu.Lock()
		cur = it
		curMu.Unlock()

		j, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "disk.swap",
			Target: jobs.JobTarget{Kind: "disk", ID: "sda"},
		})
		if err != nil {
			t.Fatal(err)
		}
		<-it.ready

		var cancelErr error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-it.goRace
			_, cancelErr = svc.Cancel(ctx, j.ID)
		}()
		close(it.goRace)
		wg.Wait()

		// Wait for terminal state.
		var final jobs.Job
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			final, err = svc.Get(ctx, j.ID)
			if err == nil && final.State.IsTerminal() {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !final.State.IsTerminal() {
			t.Fatalf("iter %d: job did not reach terminal state: %+v", i, final)
		}

		it.mu.Lock()
		setErr := it.setErr
		enteredWrite := it.enteredWrite
		it.mu.Unlock()

		switch {
		case cancelErr == nil:
			// Cancel was accepted: SetCancellable(false) MUST have rejected it,
			// the irreversible write MUST NOT have been entered, and state must be Canceled.
			canceledWins++
			if !errors.Is(setErr, jobs.ErrCancelRequested) || !errors.Is(setErr, context.Canceled) {
				t.Fatalf("iter %d: Cancel succeeded but SetCancellable(false) err = %v, want ErrCancelRequested+context.Canceled", i, setErr)
			}
			if enteredWrite {
				t.Fatalf("iter %d: Cancel succeeded AND handler crossed last safe stopping point", i)
			}
			if final.State != jobs.StateCanceled {
				t.Fatalf("iter %d: final state = %s, want canceled", i, final.State)
			}
		case errors.Is(cancelErr, jobs.ErrNotCancellable) || errors.Is(cancelErr, jobs.ErrAlreadyFinished):
			// SetCancellable(false) won: write proceeded and job completed cleanly.
			writeWins++
			if setErr != nil {
				t.Fatalf("iter %d: Cancel rejected (%v) but SetCancellable(false) failed: %v", i, cancelErr, setErr)
			}
			if !enteredWrite || final.State != jobs.StateCompleted {
				t.Fatalf("iter %d: expected write completion, enteredWrite=%v state=%s", i, enteredWrite, final.State)
			}
		default:
			t.Fatalf("iter %d: unexpected Cancel error: %v", i, cancelErr)
		}
	}
	if canceledWins == 0 && writeWins == 0 {
		t.Fatal("expected iterations to run")
	}
}

func TestLateCancelRequiresFeatureConfirmationBeforeCanceled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	// Deterministic test: Cancel is accepted while running, but handler had
	// already completed its work and returns an empty RunResult{} without
	// confirming StateCanceled. The job must end Completed, NOT Canceled.
	started := make(chan struct{})
	release := make(chan struct{})
	svc.RegisterAction("finish.unconfirmed", jobs.ActionHandler{
		Feature:                 "backups",
		CancellableWhileRunning: true,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			close(started)
			<-release
			// Empty RunResult{} means success; does not confirm cancellation.
			return jobs.RunResult{}
		},
	})
	startQueue(t, svc)

	j, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "finish.unconfirmed",
		Target: jobs.JobTarget{Kind: "backup", ID: "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started

	cancelDone := make(chan error, 1)
	go func() {
		_, cerr := svc.Cancel(ctx, j.ID)
		cancelDone <- cerr
	}()
	// Give Cancel time to accept and signal the context, then let Run return empty RunResult{}.
	time.Sleep(30 * time.Millisecond)
	close(release)
	<-cancelDone

	got := waitForJobState(t, svc, j.ID, jobs.StateCompleted)
	if got.State != jobs.StateCompleted {
		t.Fatalf("state = %s, want completed (unconfirmed cancel must not overwrite success)", got.State)
	}

	// Race completion against Cancel repeatedly: empty RunResult{} must never become Canceled.
	svc.RegisterAction("fast.complete", jobs.ActionHandler{
		Feature:                 "backups",
		CancellableWhileRunning: true,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			return jobs.RunResult{}
		},
	})
	for i := 0; i < 30; i++ {
		jf, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "fast.complete",
			Target: jobs.JobTarget{Kind: "backup", ID: "fast"},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = svc.Cancel(ctx, jf.ID)
		deadline := time.Now().Add(5 * time.Second)
		var final jobs.Job
		for time.Now().Before(deadline) {
			final, err = svc.Get(ctx, jf.ID)
			if err == nil && final.State.IsTerminal() {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		// Valid outcomes: either canceled BEFORE Run started (Queued cancel), or Completed.
		if final.State == jobs.StateCanceled && final.StartedAt != nil {
			t.Fatalf("iter %d: running job returning empty RunResult{} was turned into Canceled", i)
		}
	}
}

func TestCancelDuringValidationPropagatesWriteFailureAndNeverRedispatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	jobs.SetTestRetryDelay(svc, 10*time.Millisecond, 50*time.Millisecond)

	fault, fired := oneShotFault("cancel_handoff")
	jobs.SetTestFault(svc, fault)

	inValidate := make(chan struct{})
	var validateCalls atomic.Int32
	var j1Runs, j2Runs atomic.Int32

	svc.RegisterAction("handoff.cancel", jobs.ActionHandler{
		Feature: "stacks",
		Locks: func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "stack:immich", WaitCode: "stack_busy"}}, nil
		},
		Validate: func(vctx context.Context, req jobs.EnqueueRequest) error {
			if req.Target.ID == "j1" && validateCalls.Add(1) == 2 {
				close(inValidate)
				<-vctx.Done()
				return vctx.Err()
			}
			return nil
		},
		Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
			if rc.Job.Target.ID == "j1" {
				j1Runs.Add(1)
			} else {
				j2Runs.Add(1)
			}
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	startQueue(t, svc)

	j1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "handoff.cancel",
		Target: jobs.JobTarget{Kind: "stack", ID: "j1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-inValidate

	j2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action: "handoff.cancel",
		Target: jobs.JobTarget{Kind: "stack", ID: "j2"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Cancel during validation hits the injected DB write failure and must propagate it.
	if _, err := svc.Cancel(ctx, j1.ID); err == nil {
		t.Fatal("expected Cancel to propagate failed handoff cancellation write")
	}
	if fired.Load() < 1 {
		t.Fatal("expected cancel_handoff fault to fire")
	}

	// The failed cancellation write must be retried (never redispatching j1), and
	// once j1 becomes Canceled, waiter j2 runs once.
	waitForJobState(t, svc, j1.ID, jobs.StateCanceled)
	waitForJobState(t, svc, j2.ID, jobs.StateCompleted)
	if j1Runs.Load() != 0 {
		t.Fatalf("canceled job j1 ran %d times after failed cancel write, want 0", j1Runs.Load())
	}
	if j2Runs.Load() != 1 {
		t.Fatalf("waiter j2 ran %d times, want 1", j2Runs.Load())
	}
}

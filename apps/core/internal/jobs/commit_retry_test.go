package jobs_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

func TestDisconnectAfterCommitDoesNotStrandAcceptedWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("enqueue wakes idle queue even when client disconnects right after commit", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)

		var runs atomic.Int32
		svc.RegisterAction("backup.run", jobs.ActionHandler{
			Feature:   "backups",
			Retryable: true,
			Run: func(runCtx context.Context, rc *jobs.RunContext) jobs.RunResult {
				runs.Add(1)
				_ = rc.UpsertItems(runCtx, []jobs.ItemSpec{{Key: "immich", Label: "Immich", State: jobs.ItemCompleted}})
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		startQueue(t, svc)

		reqCtx, reqCancel := context.WithCancel(ctx)
		var committedID atomic.Int64
		jobs.SetAfterCreateCommit(svc, func(id int64) {
			committedID.Store(id)
			reqCancel()
		})

		_, err := svc.Enqueue(reqCtx, jobs.EnqueueRequest{
			Action: "backup.run",
			Target: jobs.JobTarget{Kind: "backup", ID: "nightly"},
			Items:  []jobs.ItemSpec{{Key: "immich", Label: "Immich"}},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Enqueue err = %v, want context.Canceled", err)
		}
		id := committedID.Load()
		if id <= 0 {
			t.Fatal("expected commit hook to record job ID")
		}

		// No other enqueue, cancel, or wakeup happens: the idle queue must still
		// dispatch and complete the committed job.
		waitForJobState(t, svc, id, jobs.StateCompleted)
		if runs.Load() != 1 {
			t.Fatalf("runs = %d, want 1", runs.Load())
		}
	})

	t.Run("retry lost response wakes idle queue and blocks duplicate client retry", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)

		started := make(chan struct{})
		release := make(chan struct{})
		var runs atomic.Int32

		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:   "restore",
			Retryable: true,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				if runs.Add(1) == 1 {
					close(started)
					<-release
				}
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})

		orig, err := svc.Create(ctx, jobs.CreateRequest{
			Feature:   "restore",
			Action:    "restore.stacks",
			Target:    jobs.JobTarget{Kind: "stacks", ID: "immich"},
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:     jobs.StateFailed,
			Retryable: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		startQueue(t, svc)

		reqCtx, reqCancel := context.WithCancel(ctx)
		var retryID atomic.Int64
		jobs.SetAfterCreateCommit(svc, func(id int64) {
			retryID.Store(id)
			reqCancel()
		})

		if _, err := svc.Retry(reqCtx, orig.ID); !errors.Is(err, context.Canceled) {
			t.Fatalf("Retry err = %v, want context.Canceled", err)
		}
		jobs.SetAfterCreateCommit(svc, nil)

		// Idle queue wakes and starts attempt 2 with no other signal.
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for retried job to start after lost response")
		}

		// Client retries again after the lost response: refused atomically!
		if _, err := svc.Retry(ctx, orig.ID); !errors.Is(err, jobs.ErrDuplicateActive) {
			t.Fatalf("second Retry after lost response err = %v, want ErrDuplicateActive", err)
		}

		close(release)
		waitForJobState(t, svc, retryID.Load(), jobs.StateCompleted)
		if runs.Load() != 1 {
			t.Fatalf("retry ran %d times, want 1", runs.Load())
		}
	})
}

func TestRetryDeduplicationPolicyAndGroupedSubset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("concurrent retries against one terminal parent create only one attempt 2", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)

		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:   "restore",
			Retryable: true,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		orig, err := svc.Create(ctx, jobs.CreateRequest{
			Feature:   "restore",
			Action:    "restore.stacks",
			Target:    jobs.JobTarget{Kind: "stacks", ID: "immich"},
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:     jobs.StateFailed,
			Retryable: true,
		})
		if err != nil {
			t.Fatal(err)
		}

		const workers = 8
		barrier := make(chan struct{})
		var wg sync.WaitGroup
		var succeeded atomic.Int32
		var duplicates atomic.Int32
		var otherErrs sync.Mutex
		var unexpected []error

		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-barrier
				j, rerr := svc.Retry(ctx, orig.ID)
				if rerr == nil {
					if j.Attempt != 2 {
						otherErrs.Lock()
						unexpected = append(unexpected, errors.New("unexpected attempt number"))
						otherErrs.Unlock()
					}
					succeeded.Add(1)
					return
				}
				if errors.Is(rerr, jobs.ErrDuplicateActive) {
					duplicates.Add(1)
					return
				}
				otherErrs.Lock()
				unexpected = append(unexpected, rerr)
				otherErrs.Unlock()
			}()
		}
		close(barrier)
		wg.Wait()

		if len(unexpected) > 0 {
			t.Fatalf("unexpected errors: %v", unexpected)
		}
		if succeeded.Load() != 1 || duplicates.Load() != workers-1 {
			t.Fatalf("succeeded=%d duplicates=%d, want 1 and %d", succeeded.Load(), duplicates.Load(), workers-1)
		}
	})

	t.Run("retry preserves dedupe key and enforces current retry policy", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)

		started := make(chan struct{})
		release := make(chan struct{})
		svc.RegisterAction("backup.run", jobs.ActionHandler{
			Feature:   "backups",
			Retryable: true,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				close(started)
				<-release
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		// Policy changed to non-retryable even though old row had retryable=true.
		svc.RegisterAction("legacy.nonretryable", jobs.ActionHandler{
			Feature:   "storage",
			Retryable: false,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})

		origKeyed, err := svc.Create(ctx, jobs.CreateRequest{
			Feature:   "backups",
			Action:    "backup.run",
			Target:    jobs.JobTarget{Kind: "backup", ID: "1"},
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:     jobs.StateFailed,
			DedupeKey: "backup:1",
			Retryable: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		origNoRetry, err := svc.Create(ctx, jobs.CreateRequest{
			Feature:   "storage",
			Action:    "legacy.nonretryable",
			Target:    jobs.JobTarget{Kind: "disk", ID: "sda"},
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:     jobs.StateFailed,
			Retryable: true,
		})
		if err != nil {
			t.Fatal(err)
		}

		gotNoRetry, err := svc.Get(ctx, origNoRetry.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotNoRetry.CanRetry {
			t.Fatal("CanRetry should reflect current handler Retryable=false")
		}
		if _, err := svc.Retry(ctx, origNoRetry.ID); !errors.Is(err, jobs.ErrNotRetryable) {
			t.Fatalf("Retry on handler with Retryable=false err = %v, want ErrNotRetryable", err)
		}

		startQueue(t, svc)
		retried, err := svc.Retry(ctx, origKeyed.ID)
		if err != nil {
			t.Fatalf("Retry keyed job: %v", err)
		}
		<-started

		// Raw row kept the original dedupe key, and a new Enqueue with the same
		// dedupe key is refused while the retry is active.
		raw, err := st.Queries().GetJob(ctx, retried.ID)
		if err != nil {
			t.Fatal(err)
		}
		if raw.DedupeKey != "backup:1" {
			t.Fatalf("retried DedupeKey = %q, want backup:1", raw.DedupeKey)
		}
		if _, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action:    "backup.run",
			Target:    jobs.JobTarget{Kind: "backup", ID: "1"},
			DedupeKey: "backup:1",
		}); !errors.Is(err, jobs.ErrDuplicateActive) {
			t.Fatalf("Enqueue duplicate dedupe key during active retry err = %v, want ErrDuplicateActive", err)
		}

		close(release)
		waitForJobState(t, svc, retried.ID, jobs.StateCompleted)
	})

	t.Run("grouped retry passes Items to Validate and PrepareRetry skips completed items", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)

		var mu sync.Mutex
		var validatedItemSets [][]string
		itemRuns := map[string]int{}
		var attempt atomic.Int32

		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:   "restore",
			Retryable: true,
			PrepareRetry: func(_ context.Context, orig jobs.Job, req jobs.EnqueueRequest) (jobs.EnqueueRequest, error) {
				var subset []jobs.ItemSpec
				for _, it := range orig.Items {
					if it.State == jobs.ItemCompleted {
						continue
					}
					subset = append(subset, jobs.ItemSpec{
						Key:      it.Key,
						Label:    it.Label,
						Position: len(subset),
						State:    jobs.ItemQueued,
					})
				}
				if len(subset) == 0 {
					return jobs.EnqueueRequest{}, &jobs.ValidationError{Code: "nothing_to_retry", Message: "All items already completed."}
				}
				req.Items = subset
				return req, nil
			},
			Validate: func(_ context.Context, req jobs.EnqueueRequest) error {
				keys := make([]string, len(req.Items))
				for i, it := range req.Items {
					keys[i] = it.Key
				}
				mu.Lock()
				validatedItemSets = append(validatedItemSets, keys)
				mu.Unlock()
				if len(req.Items) == 0 {
					return &jobs.ValidationError{Code: "empty_items", Message: "At least one item is required."}
				}
				return nil
			},
			Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
				locks := make([]jobs.Lock, 0, len(req.Items))
				for _, it := range req.Items {
					locks = append(locks, jobs.Lock{Key: "stack:" + it.Key, WaitCode: "stack_busy"})
				}
				return locks, nil
			},
			Run: func(rctx context.Context, rc *jobs.RunContext) jobs.RunResult {
				n := attempt.Add(1)
				if n == 1 {
					// Attempt 1: immich succeeds, paperless fails, navidrome is interrupted.
					mu.Lock()
					itemRuns["immich"]++
					itemRuns["paperless"]++
					mu.Unlock()
					_ = rc.UpsertItems(rctx, []jobs.ItemSpec{
						{Key: "immich", Label: "Immich", Position: 0, State: jobs.ItemCompleted},
						{Key: "paperless", Label: "Paperless", Position: 1, State: jobs.ItemFailed, Error: &jobs.JobError{Code: "io", Message: "copy failed"}},
						{Key: "navidrome", Label: "Navidrome", Position: 2, State: jobs.ItemInterrupted},
					})
					return jobs.RunResult{State: jobs.StatePartiallyCompleted, OutcomeCode: "partial"}
				}
				// Attempt 2: executes only the retried subset.
				var doneSpecs []jobs.ItemSpec
				for i, it := range rc.Job.Items {
					mu.Lock()
					itemRuns[it.Key]++
					mu.Unlock()
					doneSpecs = append(doneSpecs, jobs.ItemSpec{
						Key:      it.Key,
						Label:    it.Label,
						Position: i,
						State:    jobs.ItemCompleted,
					})
				}
				_ = rc.UpsertItems(rctx, doneSpecs)
				return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "healthy"}
			},
		})
		startQueue(t, svc)

		j1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "restore.stacks",
			Target: jobs.JobTarget{Kind: "stacks", ID: "bulk", Label: "3 stacks"},
			Items: []jobs.ItemSpec{
				{Key: "immich", Label: "Immich", Position: 0},
				{Key: "paperless", Label: "Paperless", Position: 1},
				{Key: "navidrome", Label: "Navidrome", Position: 2},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		waitForJobState(t, svc, j1.ID, jobs.StatePartiallyCompleted)

		j2, err := svc.Retry(ctx, j1.ID)
		if err != nil {
			t.Fatalf("Retry partial restore: %v", err)
		}
		done2 := waitForJobState(t, svc, j2.ID, jobs.StateCompleted)

		gotKeys := make([]string, len(done2.Items))
		for i, it := range done2.Items {
			gotKeys[i] = it.Key
		}
		wantSubset := []string{"paperless", "navidrome"}
		if !slices.Equal(gotKeys, wantSubset) {
			t.Fatalf("attempt 2 items = %v, want %v", gotKeys, wantSubset)
		}

		mu.Lock()
		defer mu.Unlock()
		if itemRuns["immich"] != 1 || itemRuns["paperless"] != 2 || itemRuns["navidrome"] != 1 {
			t.Fatalf("itemRuns = %v, want immich=1 paperless=2 navidrome=1", itemRuns)
		}
		// Validate ran 4 times: enqueue (3 items), pre-start j1 (3 items),
		// retry j2 (2 items), pre-start j2 (2 items).
		wantValidated := [][]string{
			{"immich", "paperless", "navidrome"},
			{"immich", "paperless", "navidrome"},
			{"paperless", "navidrome"},
			{"paperless", "navidrome"},
		}
		if len(validatedItemSets) != len(wantValidated) {
			t.Fatalf("validatedItemSets = %v, want %v", validatedItemSets, wantValidated)
		}
		for i := range wantValidated {
			if !slices.Equal(validatedItemSets[i], wantValidated[i]) {
				t.Fatalf("validate call %d got %v, want %v", i, validatedItemSets[i], wantValidated[i])
			}
		}
	})
}

// A feature's own record ends in the transaction that ends the job: neither is
// stored without the other, and a failed attempt is retried whole.
func TestRecordEndsWithTheJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	jobs.SetTestRetryDelay(svc, time.Millisecond, time.Millisecond)

	id, err := st.Queries().InsertStackUpdate(ctx, store.InsertStackUpdateParams{Stack: "immich", Kind: "update", Now: 1})
	if err != nil {
		t.Fatal(err)
	}
	var tries atomic.Int32
	failed := make(chan struct{})
	storable := make(chan struct{})
	svc.RegisterAction("stack.update", jobs.ActionHandler{
		Feature: "stacks",
		Run: func(context.Context, *jobs.RunContext) jobs.RunResult {
			return jobs.RunResult{State: jobs.StateFailed, OutcomeCode: "build_failed", ErrorCode: "build_failed", Error: "no such flake",
				Record: func(ctx context.Context, q *store.Queries, j store.Job) error {
					if err := q.FinishStackUpdate(ctx, store.FinishStackUpdateParams{ID: id, Now: j.UpdatedAt, Result: j.OutcomeCode, Reason: j.ErrorMessage}); err != nil {
						return err
					}
					select {
					case <-storable:
						return nil
					default:
					}
					if tries.Add(1) == 1 {
						close(failed)
					}
					return errors.New("not now")
				}}
		},
	})
	startQueue(t, svc)
	job, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "stack.update", Target: jobs.JobTarget{Kind: "stack", ID: "immich"}})
	if err != nil {
		t.Fatal(err)
	}
	<-failed
	if j, err := svc.Get(ctx, job.ID); err != nil || j.State != jobs.StateRunning {
		t.Errorf("job without its record = %s, %v, want running", j.State, err)
	}
	if u, err := st.Queries().GetStackUpdate(ctx, id); err != nil || u.Result != "running" {
		t.Errorf("record without its job = %q, %v, want running", u.Result, err)
	}

	close(storable)
	j := waitForJobState(t, svc, job.ID, jobs.StateFailed)
	u, err := st.Queries().GetStackUpdate(ctx, id)
	if err != nil || u.Result != "build_failed" || u.Reason != "no such flake" || u.FinishedAt != j.FinishedAt.UnixMilli() {
		t.Errorf("record = %+v, %v; job = %+v", u, err, j)
	}
}

// A handler that ended its job and still cleans up counts as active work for a
// job that waits for the others: that one waits, and is not tried over and
// over until the handler returns.
func TestWaitForJobsWaitsForACleanup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	cleaning, cleaned := make(chan struct{}), make(chan struct{})
	svc.RegisterAction("stack.update", jobs.ActionHandler{
		Feature: "stacks",
		Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
			rc.Finish(jobs.RunResult{State: jobs.StateRolledBack, OutcomeCode: "rolled_back"})
			close(cleaning)
			<-cleaned
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	var checks, runs atomic.Int32
	svc.RegisterAction("host.reboot", jobs.ActionHandler{
		Feature:     "power",
		WaitForJobs: func(jobs.JobInitiator, map[string]any) *jobs.JobWait { return &jobs.JobWait{Code: "reboot"} },
		Validate:    func(context.Context, jobs.EnqueueRequest) error { checks.Add(1); return nil },
		Run:         func(context.Context, *jobs.RunContext) jobs.RunResult { runs.Add(1); return jobs.RunResult{} },
	})
	startQueue(t, svc)
	update, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "stack.update", Target: jobs.JobTarget{Kind: "stack", ID: "immich"}})
	if err != nil {
		t.Fatal(err)
	}
	<-cleaning
	waitForJobState(t, svc, update.ID, jobs.StateRolledBack)
	reboot, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "host.reboot", Target: jobs.JobTarget{Kind: "host", ID: "host"}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	j, err := svc.Get(ctx, reboot.ID)
	if err != nil || j.State != jobs.StateQueued || j.Wait == nil || j.Wait.Code != "jobs_running" || *j.Wait.BlockingJobID != update.ID {
		t.Errorf("job during the cleanup = %+v, %v", j, err)
	}
	if n := checks.Load(); n > 2 || runs.Load() != 0 {
		t.Errorf("checked %d times, ran %d times during the cleanup", n, runs.Load())
	}
	close(cleaned)
	waitForJobState(t, svc, reboot.ID, jobs.StateCompleted)
	// What the handler returned after it ended the job changes nothing.
	if j, err := svc.Get(ctx, update.ID); err != nil || j.State != jobs.StateRolledBack {
		t.Errorf("ended job = %+v, %v", j, err)
	}
}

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

func oneShotFault(targetOp string) (func(string) error, *atomic.Int32) {
	var fired atomic.Int32
	return func(op string) error {
		if op == targetOp && fired.Add(1) == 1 {
			return errors.New("injected sqlite busy on " + op)
		}
		return nil
	}, &fired
}

func TestDatabaseFailureBoundariesRecoverWithoutOrphaningLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	lockHandler := func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
		return []jobs.Lock{{Key: "shared:1", WaitCode: "resource_busy"}}, nil
	}

	t.Run("read failure right after StartJobIfQueued still runs and unblocks waiter", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)
		jobs.SetTestRetryDelay(svc, 10*time.Millisecond, 50*time.Millisecond)
		fault, fired := oneShotFault("start_read")
		jobs.SetTestFault(svc, fault)

		var runs1, runs2 atomic.Int32
		svc.RegisterAction("work.op", jobs.ActionHandler{
			Feature: "backups",
			Locks:   lockHandler,
			Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
				if rc.Job.Target.ID == "j1" {
					runs1.Add(1)
				} else {
					runs2.Add(1)
				}
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		startQueue(t, svc)

		j1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "work.op", Target: jobs.JobTarget{Kind: "t", ID: "j1"}})
		if err != nil {
			t.Fatal(err)
		}
		j2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "work.op", Target: jobs.JobTarget{Kind: "t", ID: "j2"}})
		if err != nil {
			t.Fatal(err)
		}

		waitForJobState(t, svc, j1.ID, jobs.StateCompleted)
		waitForJobState(t, svc, j2.ID, jobs.StateCompleted)
		if fired.Load() < 1 {
			t.Fatalf("expected start_read fault to fire")
		}
		if runs1.Load() != 1 || runs2.Load() != 1 {
			t.Fatalf("runs1=%d runs2=%d, want 1 and 1", runs1.Load(), runs2.Load())
		}
	})

	t.Run("finish failure retries persistence without repeating Run and unblocks waiter", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)
		jobs.SetTestRetryDelay(svc, 10*time.Millisecond, 50*time.Millisecond)
		fault, fired := oneShotFault("finish_job")
		jobs.SetTestFault(svc, fault)

		var runs1, runs2 atomic.Int32
		started1 := make(chan struct{})
		release1 := make(chan struct{})
		svc.RegisterAction("work.op", jobs.ActionHandler{
			Feature: "backups",
			Locks:   lockHandler,
			Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
				if rc.Job.Target.ID == "j1" {
					if runs1.Add(1) == 1 {
						close(started1)
						<-release1
					}
				} else {
					runs2.Add(1)
				}
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		startQueue(t, svc)

		j1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "work.op", Target: jobs.JobTarget{Kind: "t", ID: "j1"}})
		if err != nil {
			t.Fatal(err)
		}
		<-started1
		j2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "work.op", Target: jobs.JobTarget{Kind: "t", ID: "j2"}})
		if err != nil {
			t.Fatal(err)
		}
		waitForWaitReason(t, svc, j2.ID, "resource_busy", j1.ID)
		close(release1)

		waitForJobState(t, svc, j1.ID, jobs.StateCompleted)
		waitForJobState(t, svc, j2.ID, jobs.StateCompleted)
		if fired.Load() < 1 {
			t.Fatalf("expected finish_job fault to fire")
		}
		if runs1.Load() != 1 || runs2.Load() != 1 {
			t.Fatalf("runs1=%d runs2=%d, want 1 and 1", runs1.Load(), runs2.Load())
		}
	})

	t.Run("bad final progress value does not strand job in Running", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)

		// Direct Service.Finish still validates progress bounds.
		direct, err := svc.Create(ctx, jobs.CreateRequest{
			Feature:   "backups",
			Action:    "work.op",
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:     jobs.StateRunning,
		})
		if err != nil {
			t.Fatal(err)
		}
		neg := int64(-5)
		if _, err := svc.Finish(ctx, direct.ID, jobs.FinishRequest{
			State:    jobs.StateCompleted,
			Progress: &jobs.JobProgress{Kind: jobs.ProgressBytes, Current: -1, Total: &neg},
		}); !errors.Is(err, jobs.ErrInvalid) {
			t.Fatalf("direct Finish negative progress err = %v, want ErrInvalid", err)
		}
		if _, err := svc.Finish(ctx, direct.ID, jobs.FinishRequest{State: jobs.StateCompleted}); err != nil {
			t.Fatal(err)
		}

		// Queue worker returning malformed final progress must still finish cleanly and unblock waiter.
		var runs1, runs2 atomic.Int32
		svc.RegisterAction("work.op", jobs.ActionHandler{
			Feature: "backups",
			Locks:   lockHandler,
			Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
				if rc.Job.Target.ID == "j1" {
					runs1.Add(1)
					return jobs.RunResult{
						State:    jobs.StateCompleted,
						Progress: &jobs.JobProgress{Kind: "bogus", Current: -10, Total: &neg},
					}
				}
				runs2.Add(1)
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		startQueue(t, svc)

		j1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "work.op", Target: jobs.JobTarget{Kind: "t", ID: "j1"}})
		if err != nil {
			t.Fatal(err)
		}
		j2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "work.op", Target: jobs.JobTarget{Kind: "t", ID: "j2"}})
		if err != nil {
			t.Fatal(err)
		}
		waitForJobState(t, svc, j1.ID, jobs.StateCompleted)
		waitForJobState(t, svc, j2.ID, jobs.StateCompleted)
		if runs1.Load() != 1 || runs2.Load() != 1 {
			t.Fatalf("runs1=%d runs2=%d, want 1 and 1", runs1.Load(), runs2.Load())
		}
	})

	t.Run("startup reconciliation failure retries without repeating Run and unblocks waiter", func(t *testing.T) {
		t.Parallel()
		for _, op := range []string{"reconcile_list", "reconcile_row", "finish_job"} {
			op := op
			t.Run(op, func(t *testing.T) {
				t.Parallel()
				st, _ := storetest.Open(t)
				svc := jobs.New(st, nil)
				jobs.SetTestRetryDelay(svc, 10*time.Millisecond, 50*time.Millisecond)

				jOld, err := svc.Create(ctx, jobs.CreateRequest{
					Feature:   "restore",
					Action:    "work.op",
					Target:    jobs.JobTarget{Kind: "t", ID: "old"},
					Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
					State:     jobs.StateRunning,
					Locks:     []jobs.Lock{{Key: "shared:1", WaitCode: "resource_busy"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				jWait, err := svc.Create(ctx, jobs.CreateRequest{
					Feature:   "restore",
					Action:    "work.op",
					Target:    jobs.JobTarget{Kind: "t", ID: "waiter"},
					Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
					State:     jobs.StateQueued,
					Locks:     []jobs.Lock{{Key: "shared:1", WaitCode: "resource_busy"}},
				})
				if err != nil {
					t.Fatal(err)
				}

				fault, fired := oneShotFault(op)
				jobs.SetTestFault(svc, fault)

				var oldRuns, waiterRuns atomic.Int32
				svc.RegisterAction("work.op", jobs.ActionHandler{
					Feature: "restore",
					Locks:   lockHandler,
					Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
						if rc.Job.ID == jOld.ID {
							oldRuns.Add(1)
						} else {
							waiterRuns.Add(1)
						}
						return jobs.RunResult{State: jobs.StateCompleted}
					},
				})
				startQueue(t, svc)

				waitForJobState(t, svc, jOld.ID, jobs.StateInterrupted)
				waitForJobState(t, svc, jWait.ID, jobs.StateCompleted)
				if fired.Load() < 1 {
					t.Fatalf("expected fault %s to fire", op)
				}
				if oldRuns.Load() != 0 {
					t.Fatalf("interrupted job ran %d times, want 0", oldRuns.Load())
				}
				if waiterRuns.Load() != 1 {
					t.Fatalf("waiter ran %d times, want 1", waiterRuns.Load())
				}
			})
		}
	})

	t.Run("failed queue scan and failed StartJobIfQueued retry automatically on idle queue", func(t *testing.T) {
		t.Parallel()
		for _, op := range []string{"dispatch_list", "start_job"} {
			op := op
			t.Run(op, func(t *testing.T) {
				t.Parallel()
				st, _ := storetest.Open(t)
				svc := jobs.New(st, nil)
				jobs.SetTestRetryDelay(svc, 10*time.Millisecond, 50*time.Millisecond)

				j1, err := svc.Create(ctx, jobs.CreateRequest{
					Feature:   "backups",
					Action:    "work.op",
					Target:    jobs.JobTarget{Kind: "t", ID: "j1"},
					Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
					State:     jobs.StateQueued,
					Locks:     []jobs.Lock{{Key: "shared:1", WaitCode: "resource_busy"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				j2, err := svc.Create(ctx, jobs.CreateRequest{
					Feature:   "backups",
					Action:    "work.op",
					Target:    jobs.JobTarget{Kind: "t", ID: "j2"},
					Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
					State:     jobs.StateQueued,
					Locks:     []jobs.Lock{{Key: "shared:1", WaitCode: "resource_busy"}},
				})
				if err != nil {
					t.Fatal(err)
				}

				fault, fired := oneShotFault(op)
				jobs.SetTestFault(svc, fault)

				var runs1, runs2 atomic.Int32
				svc.RegisterAction("work.op", jobs.ActionHandler{
					Feature: "backups",
					Locks:   lockHandler,
					Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
						if rc.Job.ID == j1.ID {
							runs1.Add(1)
						} else {
							runs2.Add(1)
						}
						return jobs.RunResult{State: jobs.StateCompleted}
					},
				})
				// No Enqueue call after Run starts: queue is otherwise idle.
				startQueue(t, svc)

				waitForJobState(t, svc, j1.ID, jobs.StateCompleted)
				waitForJobState(t, svc, j2.ID, jobs.StateCompleted)
				if fired.Load() < 1 {
					t.Fatalf("expected fault %s to fire", op)
				}
				if runs1.Load() != 1 || runs2.Load() != 1 {
					t.Fatalf("runs1=%d runs2=%d, want 1 and 1", runs1.Load(), runs2.Load())
				}
			})
		}
	})

	t.Run("persistent finish failure surfaces failures and recovers once DB returns", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)
		jobs.SetTestRetryDelay(svc, 10*time.Millisecond, 25*time.Millisecond)

		var mu sync.Mutex
		var observed []string
		var failCount atomic.Int32
		svc.SetPersistFailureHandler(func(op string, _ int64, _ error) {
			mu.Lock()
			observed = append(observed, op)
			mu.Unlock()
		})
		jobs.SetTestFault(svc, func(op string) error {
			if op == "finish_job" && failCount.Add(1) <= 3 {
				return errors.New("persistent sqlite disk I/O error")
			}
			return nil
		})

		var runs1, runs2 atomic.Int32
		svc.RegisterAction("work.op", jobs.ActionHandler{
			Feature: "backups",
			Locks:   lockHandler,
			Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
				if rc.Job.Target.ID == "j1" {
					runs1.Add(1)
				} else {
					runs2.Add(1)
				}
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		startQueue(t, svc)

		j1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "work.op", Target: jobs.JobTarget{Kind: "t", ID: "j1"}})
		if err != nil {
			t.Fatal(err)
		}
		j2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "work.op", Target: jobs.JobTarget{Kind: "t", ID: "j2"}})
		if err != nil {
			t.Fatal(err)
		}

		waitForJobState(t, svc, j1.ID, jobs.StateCompleted)
		waitForJobState(t, svc, j2.ID, jobs.StateCompleted)
		if runs1.Load() != 1 || runs2.Load() != 1 {
			t.Fatalf("runs1=%d runs2=%d, want 1 and 1", runs1.Load(), runs2.Load())
		}
		mu.Lock()
		nObs := len(observed)
		mu.Unlock()
		if nObs < 3 {
			t.Fatalf("expected at least 3 surfaced persist failures, got %d (%v)", nObs, observed)
		}
	})
}

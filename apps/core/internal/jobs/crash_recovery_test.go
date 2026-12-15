package jobs_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

// TestCrashRecoveryHelper is re-executed in a child process by
// TestCrashRecoveryBeforeAndAfterExternalWrite and killed with SIGKILL to
// simulate an unclean crash without closing SQLite.
func TestCrashRecoveryHelper(t *testing.T) {
	scenario := os.Getenv("HOMELAB_CRASH_SCENARIO")
	if scenario == "" {
		return
	}
	dbPath := os.Getenv("HOMELAB_CRASH_DB")
	markerDir := os.Getenv("HOMELAB_CRASH_MARKER_DIR")
	ctx := context.Background()

	st, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "open store: %v\n", err)
		os.Exit(2)
	}
	// Intentionally do not close st: the parent sends SIGKILL while SQLite has
	// active WAL frames on disk.
	svc := jobs.New(st, nil)
	svc.SetBootID("boot-before-crash")

	ready := func(jobID int64) {
		fmt.Printf("READY:%d\n", jobID)
		_ = os.Stdout.Sync()
		select {}
	}

	switch scenario {
	case "accept":
		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:         "restore",
			ReconcilePolicy: jobs.ReconcileInterrupt,
			Retryable:       true,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		j, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "restore.stacks",
			Target: jobs.JobTarget{Kind: "stacks", ID: "immich", Label: "Immich"},
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "enqueue: %v\n", err)
			os.Exit(2)
		}
		ready(j.ID)

	case "cancel":
		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:         "restore",
			ReconcilePolicy: jobs.ReconcileInterrupt,
			Retryable:       true,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		j, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "restore.stacks",
			Target: jobs.JobTarget{Kind: "stacks", ID: "immich", Label: "Immich"},
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "enqueue: %v\n", err)
			os.Exit(2)
		}
		if _, err := svc.Cancel(ctx, j.ID); err != nil {
			fmt.Fprintf(os.Stderr, "cancel: %v\n", err)
			os.Exit(2)
		}
		ready(j.ID)

	case "running_before_write":
		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:         "restore",
			ReconcilePolicy: jobs.ReconcileInterrupt,
			Retryable:       true,
			Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
				// Running transition is already durably committed; crash before
				// the first external write.
				ready(rc.Job.ID)
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		go func() { _ = svc.Run(ctx) }()
		if _, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "restore.stacks",
			Target: jobs.JobTarget{Kind: "stacks", ID: "immich", Label: "Immich"},
		}); err != nil {
			fmt.Fprintf(os.Stderr, "enqueue: %v\n", err)
			os.Exit(2)
		}
		select {}

	case "running_after_write":
		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:         "restore",
			ReconcilePolicy: jobs.ReconcileInterrupt,
			Retryable:       true,
			Run: func(rctx context.Context, rc *jobs.RunContext) jobs.RunResult {
				attemptID := fmt.Sprintf("restore-attempt-%d", rc.Job.ID)
				if err := rc.BindFeatureRecord(rctx, "restore", attemptID); err != nil {
					return jobs.RunResult{State: jobs.StateFailed, Error: err.Error()}
				}
				f, err := os.OpenFile(filepath.Join(markerDir, attemptID), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
				if err != nil {
					return jobs.RunResult{State: jobs.StateFailed, Error: err.Error()}
				}
				if _, err := f.WriteString("write\n"); err != nil {
					_ = f.Close()
					return jobs.RunResult{State: jobs.StateFailed, Error: err.Error()}
				}
				_ = f.Sync()
				_ = f.Close()
				ready(rc.Job.ID)
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		go func() { _ = svc.Run(ctx) }()
		if _, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "restore.stacks",
			Target: jobs.JobTarget{Kind: "stacks", ID: "immich", Label: "Immich"},
		}); err != nil {
			fmt.Fprintf(os.Stderr, "enqueue: %v\n", err)
			os.Exit(2)
		}
		select {}

	default:
		fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
		os.Exit(2)
	}
}

func runCrashScenario(t *testing.T, scenario string) (dbPath, markerDir string, jobID int64) {
	t.Helper()
	dbPath = storetest.Path(t)
	markerDir = t.TempDir()

	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashRecoveryHelper$")
	cmd.Env = append(os.Environ(),
		"HOMELAB_CRASH_SCENARIO="+scenario,
		"HOMELAB_CRASH_DB="+dbPath,
		"HOMELAB_CRASH_MARKER_DIR="+markerDir,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start crash helper: %v", err)
	}

	readyCh := make(chan int64, 1)
	errCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if rest, ok := strings.CutPrefix(line, "READY:"); ok {
				id, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
				if err != nil {
					errCh <- fmt.Errorf("parse job id %q: %w", rest, err)
					return
				}
				readyCh <- id
				return
			}
		}
		if err := sc.Err(); err != nil {
			errCh <- err
			return
		}
		errCh <- errors.New("helper exited before READY")
	}()

	select {
	case jobID = <-readyCh:
	case err := <-errCh:
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("scenario %s failed: %v (stderr: %s)", scenario, err, stderr.String())
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("scenario %s timed out waiting for READY (stderr: %s)", scenario, stderr.String())
	}

	// Simulate abrupt host/process crash with SIGKILL (no SQLite Close).
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatalf("scenario %s: helper exited cleanly after SIGKILL", scenario)
	}
	return dbPath, markerDir, jobID
}

func TestCrashRecoveryBeforeAndAfterExternalWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("accepted job survives SIGKILL and runs once", func(t *testing.T) {
		t.Parallel()
		dbPath, _, jobID := runCrashScenario(t, "accept")

		st, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
		if err != nil {
			t.Fatalf("reopen after crash: %v", err)
		}
		defer st.Close()

		svc := jobs.New(st, nil)
		svc.SetBootID("boot-after-crash")

		before, err := svc.Get(ctx, jobID)
		if err != nil {
			t.Fatalf("accepted job lost after crash: %v", err)
		}
		if before.State != jobs.StateQueued {
			t.Fatalf("state before queue start = %s, want queued", before.State)
		}

		var runs atomic.Int32
		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:         "restore",
			ReconcilePolicy: jobs.ReconcileInterrupt,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				runs.Add(1)
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		startQueue(t, svc)

		waitForJobState(t, svc, jobID, jobs.StateCompleted)
		if runs.Load() != 1 {
			t.Fatalf("runs = %d, want 1", runs.Load())
		}
	})

	t.Run("canceled job survives SIGKILL and never runs", func(t *testing.T) {
		t.Parallel()
		dbPath, _, jobID := runCrashScenario(t, "cancel")

		st, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
		if err != nil {
			t.Fatalf("reopen after crash: %v", err)
		}
		defer st.Close()

		svc := jobs.New(st, nil)
		svc.SetBootID("boot-after-crash")

		var runs atomic.Int32
		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:         "restore",
			ReconcilePolicy: jobs.ReconcileInterrupt,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				runs.Add(1)
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		startQueue(t, svc)

		got, err := svc.Get(ctx, jobID)
		if err != nil {
			t.Fatalf("get canceled job: %v", err)
		}
		if got.State != jobs.StateCanceled {
			t.Fatalf("canceled job state = %s, want canceled", got.State)
		}
		time.Sleep(100 * time.Millisecond)
		if runs.Load() != 0 {
			t.Fatalf("canceled job ran %d times after crash, want 0", runs.Load())
		}
	})

	t.Run("crash after Running commit before first external write reconciles without replay", func(t *testing.T) {
		t.Parallel()
		dbPath, markerDir, jobID := runCrashScenario(t, "running_before_write")

		st, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
		if err != nil {
			t.Fatalf("reopen after crash: %v", err)
		}
		defer st.Close()

		svc := jobs.New(st, nil)
		svc.SetBootID("boot-after-crash")

		var runs atomic.Int32
		var reconciled atomic.Int32
		var sawReboot atomic.Bool
		var sawRecordID atomic.Value
		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:         "restore",
			ReconcilePolicy: jobs.ReconcileInterrupt,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				runs.Add(1)
				return jobs.RunResult{State: jobs.StateCompleted}
			},
			Reconcile: func(_ context.Context, job jobs.Job, _ map[string]any, rebooted bool) jobs.ReconcileDecision {
				reconciled.Add(1)
				sawReboot.Store(rebooted)
				sawRecordID.Store(job.Links.FeatureRecordID)
				// Even if a buggy handler asks to requeue a write action, the
				// replay guard must refuse it and mark it Interrupted.
				return jobs.ReconcileDecision{Action: jobs.ReconcileActionRequeue}
			},
		})
		startQueue(t, svc)

		got := waitForJobState(t, svc, jobID, jobs.StateInterrupted)
		if reconciled.Load() != 1 || !sawReboot.Load() {
			t.Fatalf("reconciled=%d sawReboot=%v, want 1 and true", reconciled.Load(), sawReboot.Load())
		}
		if recID, _ := sawRecordID.Load().(string); recID != "" {
			t.Fatalf("expected empty FeatureRecordID before first write, got %q", recID)
		}
		if runs.Load() != 0 {
			t.Fatalf("write action replayed %d times, want 0", runs.Load())
		}
		if entries, err := os.ReadDir(markerDir); err != nil || len(entries) != 0 {
			t.Fatalf("expected no external write markers, got %d (err=%v)", len(entries), err)
		}
		if got.Error == nil || !strings.Contains(got.Error.Message, "Automatic replay is disabled") {
			t.Fatalf("expected replay-guard error, got %+v", got.Error)
		}
	})

	t.Run("crash after durable feature attempt ID and first external write correlates without replay", func(t *testing.T) {
		t.Parallel()
		dbPath, markerDir, jobID := runCrashScenario(t, "running_after_write")

		st, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
		if err != nil {
			t.Fatalf("reopen after crash: %v", err)
		}
		defer st.Close()

		svc := jobs.New(st, nil)
		svc.SetBootID("boot-after-crash")

		wantAttemptID := fmt.Sprintf("restore-attempt-%d", jobID)
		var runs atomic.Int32
		var correlated atomic.Bool
		svc.RegisterAction("restore.stacks", jobs.ActionHandler{
			Feature:         "restore",
			ReconcilePolicy: jobs.ReconcileInterrupt,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				runs.Add(1)
				return jobs.RunResult{State: jobs.StateCompleted}
			},
			Reconcile: func(_ context.Context, job jobs.Job, _ map[string]any, rebooted bool) jobs.ReconcileDecision {
				if rebooted && job.Links.FeatureRecordKind == "restore" && job.Links.FeatureRecordID == wantAttemptID {
					if data, err := os.ReadFile(filepath.Join(markerDir, job.Links.FeatureRecordID)); err == nil && strings.TrimSpace(string(data)) == "write" {
						correlated.Store(true)
					}
				}
				return jobs.ReconcileDecision{
					Action:    jobs.ReconcileActionInterrupt,
					ErrorCode: "restore_interrupted",
					Error:     "Restore was interrupted after writing data; review per-item results and retry explicitly.",
				}
			},
		})
		startQueue(t, svc)

		got := waitForJobState(t, svc, jobID, jobs.StateInterrupted)
		if !correlated.Load() {
			t.Fatalf("reconcile did not correlate durable FeatureRecordID %q with external write marker (links=%+v)", wantAttemptID, got.Links)
		}
		if runs.Load() != 0 {
			t.Fatalf("write action replayed %d times after first external write, want 0", runs.Load())
		}
		data, err := os.ReadFile(filepath.Join(markerDir, wantAttemptID))
		if err != nil {
			t.Fatalf("read external write marker: %v", err)
		}
		if gotWrites := strings.Count(string(data), "write\n"); gotWrites != 1 {
			t.Fatalf("external write count = %d, want 1 (no replay)", gotWrites)
		}
	})
}

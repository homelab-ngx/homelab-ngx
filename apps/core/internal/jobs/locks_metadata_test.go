package jobs_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store/storetest"
)

func TestStaleLockRefreshOnDestinationChangeAndOverlappingLockSets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("destination change while waiting requeues under new lock without overlapping", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)

		var destMu sync.Mutex
		backupDest := map[string]string{
			"b1": "A",
			"b2": "A", // will change to B while queued behind b1
			"b3": "B",
		}

		b1Started := make(chan struct{})
		releaseB1 := make(chan struct{})
		b3Started := make(chan struct{})
		releaseB3 := make(chan struct{})

		var b3Active atomic.Bool
		var b2Overlap atomic.Bool
		var b2Runs atomic.Int32

		svc.RegisterAction("backup.run", jobs.ActionHandler{
			Feature: "backups",
			Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
				destMu.Lock()
				d := backupDest[req.Target.ID]
				destMu.Unlock()
				return []jobs.Lock{{
					Key:        "backup-dest:" + d,
					WaitCode:   "backup_destination_busy",
					WaitDetail: "Waiting for destination " + d,
				}}, nil
			},
			Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
				switch rc.Job.Target.ID {
				case "b1":
					close(b1Started)
					<-releaseB1
				case "b3":
					b3Active.Store(true)
					close(b3Started)
					<-releaseB3
					b3Active.Store(false)
				case "b2":
					b2Runs.Add(1)
					if b3Active.Load() {
						b2Overlap.Store(true)
					}
				}
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		startQueue(t, svc)

		j1, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "backup.run",
			Target: jobs.JobTarget{Kind: "backup", ID: "b1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		<-b1Started

		j3, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "backup.run",
			Target: jobs.JobTarget{Kind: "backup", ID: "b3"},
		})
		if err != nil {
			t.Fatal(err)
		}
		<-b3Started

		// Queue b2 while it still targets destination A (waits behind j1).
		j2, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action: "backup.run",
			Target: jobs.JobTarget{Kind: "backup", ID: "b2"},
		})
		if err != nil {
			t.Fatal(err)
		}
		waitForWaitReason(t, svc, j2.ID, "backup_destination_busy", j1.ID)

		// Operator changes b2's destination from A to B while it is waiting.
		destMu.Lock()
		backupDest["b2"] = "B"
		destMu.Unlock()

		// Release j1 (dest A): j2 recomputes locks at start, sees dest B != A,
		// updates its stored locks to B, and requeues behind j3 (dest B).
		close(releaseB1)
		waitForJobState(t, svc, j1.ID, jobs.StateCompleted)
		waitForWaitReason(t, svc, j2.ID, "backup_destination_busy", j3.ID)
		if b2Runs.Load() != 0 {
			t.Fatalf("b2 ran while j3 still held destination B")
		}

		// Release j3 (dest B): now j2 runs once with zero overlap.
		close(releaseB3)
		waitForJobState(t, svc, j3.ID, jobs.StateCompleted)
		waitForJobState(t, svc, j2.ID, jobs.StateCompleted)
		if b2Overlap.Load() {
			t.Fatal("b2 overlapped with j3 on destination B")
		}
		if b2Runs.Load() != 1 {
			t.Fatalf("b2 runs = %d, want 1", b2Runs.Load())
		}
	})

	t.Run("overlapping lock sets A, A+B, B serialize in FIFO order without starvation or overlap", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		svc := jobs.New(st, nil)

		aStarted := make(chan struct{})
		releaseA := make(chan struct{})
		abStarted := make(chan struct{})
		releaseAB := make(chan struct{})

		var mu sync.Mutex
		var order []string
		activeLocks := map[string]bool{}
		var overlap bool

		locksFor := func(id string) []jobs.Lock {
			switch id {
			case "A":
				return []jobs.Lock{{Key: "dest:A", WaitCode: "resource_busy"}}
			case "A+B":
				return []jobs.Lock{
					{Key: "dest:A", WaitCode: "resource_busy"},
					{Key: "dest:B", WaitCode: "resource_busy"},
				}
			case "B":
				return []jobs.Lock{{Key: "dest:B", WaitCode: "resource_busy"}}
			default:
				return nil
			}
		}

		svc.RegisterAction("multi.lock", jobs.ActionHandler{
			Feature: "backups",
			Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
				return locksFor(req.Target.ID), nil
			},
			Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
				ls := locksFor(rc.Job.Target.ID)
				mu.Lock()
				for _, l := range ls {
					if activeLocks[l.Key] {
						overlap = true
					}
					activeLocks[l.Key] = true
				}
				order = append(order, rc.Job.Target.ID)
				mu.Unlock()

				switch rc.Job.Target.ID {
				case "A":
					close(aStarted)
					<-releaseA
				case "A+B":
					close(abStarted)
					<-releaseAB
				}

				mu.Lock()
				for _, l := range ls {
					delete(activeLocks, l.Key)
				}
				mu.Unlock()
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		startQueue(t, svc)

		jA, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "multi.lock", Target: jobs.JobTarget{Kind: "t", ID: "A"}})
		if err != nil {
			t.Fatal(err)
		}
		<-aStarted

		jAB, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "multi.lock", Target: jobs.JobTarget{Kind: "t", ID: "A+B"}})
		if err != nil {
			t.Fatal(err)
		}
		waitForWaitReason(t, svc, jAB.ID, "resource_busy", jA.ID)

		// B conflicts with A+B's reserved lock B, so B waits for A+B rather than starving it.
		jB, err := svc.Enqueue(ctx, jobs.EnqueueRequest{Action: "multi.lock", Target: jobs.JobTarget{Kind: "t", ID: "B"}})
		if err != nil {
			t.Fatal(err)
		}
		waitForWaitReason(t, svc, jB.ID, "resource_busy", jAB.ID)

		close(releaseA)
		<-abStarted
		waitForWaitReason(t, svc, jB.ID, "resource_busy", jAB.ID)

		close(releaseAB)
		waitForJobState(t, svc, jA.ID, jobs.StateCompleted)
		waitForJobState(t, svc, jAB.ID, jobs.StateCompleted)
		waitForJobState(t, svc, jB.ID, jobs.StateCompleted)

		mu.Lock()
		defer mu.Unlock()
		if overlap {
			t.Fatal("detected concurrent lock overlap on A or B")
		}
		if want := []string{"A", "A+B", "B"}; !slices.Equal(order, want) {
			t.Fatalf("execution order = %v, want %v", order, want)
		}
	})
}

func TestMalformedLockOrPayloadJSONFailsCleanly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, dbPath := storetest.Open(t)
	svc := jobs.New(st, nil)

	var runs atomic.Int32
	var reconciles atomic.Int32
	svc.RegisterAction("work.op", jobs.ActionHandler{
		Feature:   "backups",
		Retryable: true,
		Reconcile: func(_ context.Context, _ jobs.Job, _ map[string]any, _ bool) jobs.ReconcileDecision {
			reconciles.Add(1)
			return jobs.ReconcileDecision{Action: jobs.ReconcileActionInterrupt}
		},
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			runs.Add(1)
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	jBadLocks, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "work.op",
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateQueued,
	})
	if err != nil {
		t.Fatal(err)
	}
	jBadPayload, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "work.op",
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateQueued,
	})
	if err != nil {
		t.Fatal(err)
	}
	jBadRunning, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "work.op",
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	jBadRetry, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "work.op",
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateFailed,
		Retryable: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Directly corrupt JSON columns in SQLite.
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `UPDATE jobs SET locks_json = '{not-json' WHERE id = ?`, jBadLocks.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE jobs SET payload_json = '{not-json' WHERE id IN (?, ?, ?)`,
		jBadPayload.ID, jBadRunning.ID, jBadRetry.ID); err != nil {
		t.Fatal(err)
	}

	// Retry and CreateRetry must return ErrInvalid on corrupt payload_json.
	if _, err := svc.Retry(ctx, jBadRetry.ID); !errors.Is(err, jobs.ErrInvalid) {
		t.Fatalf("Retry corrupt payload err = %v, want ErrInvalid", err)
	}
	if _, err := svc.CreateRetry(ctx, jBadRetry.ID, jobs.JobInitiator{Kind: jobs.InitiatorOperator}); !errors.Is(err, jobs.ErrInvalid) {
		t.Fatalf("CreateRetry corrupt payload err = %v, want ErrInvalid", err)
	}

	startQueue(t, svc)

	gotLocks := waitForJobState(t, svc, jBadLocks.ID, jobs.StateFailed)
	if gotLocks.Error == nil || gotLocks.Error.Code != "corrupt_job_metadata" {
		t.Fatalf("bad locks job = %+v, want corrupt_job_metadata", gotLocks)
	}
	gotPayload := waitForJobState(t, svc, jBadPayload.ID, jobs.StateFailed)
	if gotPayload.Error == nil || gotPayload.Error.Code != "corrupt_job_metadata" {
		t.Fatalf("bad payload job = %+v, want corrupt_job_metadata", gotPayload)
	}
	gotRunning := waitForJobState(t, svc, jBadRunning.ID, jobs.StateFailed)
	if gotRunning.Error == nil || gotRunning.Error.Code != "corrupt_job_metadata" {
		t.Fatalf("bad running job = %+v, want corrupt_job_metadata", gotRunning)
	}
	if runs.Load() != 0 {
		t.Fatalf("corrupt jobs ran %d times, want 0", runs.Load())
	}
	if reconciles.Load() != 0 {
		t.Fatalf("corrupt running job invoked Reconcile %d times, want 0", reconciles.Load())
	}
}

func TestActionHandlerPayloadAllowlistAndKnownSecretScrubbing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	const knownB2Secret = "K001_RAW_KNOWN_B2_SECRET_VALUE_9988"

	svc.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:            "backups",
		Retryable:          true,
		AllowedPayloadKeys: []string{"backup_id", "destination_id"},
		SecretValues: func(_ context.Context, _ jobs.JobTarget, _ map[string]any) []string {
			return []string{knownB2Secret}
		},
		Run: func(rctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			_ = rc.UpsertItems(rctx, []jobs.ItemSpec{
				{
					Key:   "offsite",
					Label: "Offsite",
					State: jobs.ItemFailed,
					Error: &jobs.JobError{
						Code:    "auth_failed",
						Message: "restic rejected key " + knownB2Secret + ` B2_ACCOUNT_KEY="K001_QUOTED_KEY"`,
					},
				},
			})
			return jobs.RunResult{
				State:     jobs.StateFailed,
				ErrorCode: "auth_failed",
				Error:     "upload failed using " + knownB2Secret + ` and password="my space secret"`,
			}
		},
	})
	startQueue(t, svc)

	// Disallowed payload fields (including standalone B2_ACCOUNT_KEY or arbitrary
	// extra fields) are rejected before persistence.
	for _, bad := range []map[string]any{
		{"backup_id": 1, "B2_ACCOUNT_KEY": "K001bad"},
		{"backup_id": 1, "raw_config": "dump"},
	} {
		if _, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
			Action:  "backup.run",
			Target:  jobs.JobTarget{Kind: "backup", ID: "1"},
			Payload: bad,
		}); !errors.Is(err, jobs.ErrPayloadUnsafe) {
			t.Fatalf("Enqueue bad payload %v: err = %v, want ErrPayloadUnsafe", bad, err)
		}
	}

	// Safe reference fields succeed, and known + patterned secrets are scrubbed
	// from raw SQLite rows (jobs & job_items) and HTTP API output.
	j, err := svc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:  "backup.run",
		Target:  jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
		Payload: map[string]any{"backup_id": 1, "destination_id": 2},
	})
	if err != nil {
		t.Fatalf("Enqueue safe payload: %v", err)
	}
	waitForJobState(t, svc, j.ID, jobs.StateFailed)

	rawJob, err := st.Queries().GetJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	rawItems, err := st.Queries().ListJobItems(ctx, []int64{j.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(rawItems) != 1 {
		t.Fatalf("expected 1 job item, got %d", len(rawItems))
	}

	opMux := http.NewServeMux()
	jobs.NewHTTP(svc).Register(httpx.APIs{Operator: httpx.NewAPI(opMux, "op", "1")})
	rec := httptest.NewRecorder()
	opMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/jobs/"+strconv.FormatInt(j.ID, 10), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs/%d = %d", j.ID, rec.Code)
	}

	combined := rawJob.ErrorMessage + " " + rawJob.PayloadJson + " " + rawItems[0].ErrorMessage + " " + rec.Body.String()
	for _, leak := range []string{knownB2Secret, "K001_QUOTED_KEY", "my space secret"} {
		if strings.Contains(combined, leak) {
			t.Fatalf("secret %q leaked into DB or API: %s", leak, combined)
		}
	}
}

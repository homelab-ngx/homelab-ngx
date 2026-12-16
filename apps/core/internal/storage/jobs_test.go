package storage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store/storetest"
)

func newStorageJobsWorld(t *testing.T, mounted bool) (*world, *jobs.Service, func()) {
	t.Helper()
	w := newWorld(t, true, mounted)
	st, _ := storetest.Open(t)
	j := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.SetBootID("boot-1")
	w.svc.UseJobs(j)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = j.Run(ctx)
	}()
	stop := func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return w, j, stop
}

func waitStorageJobTerminal(t *testing.T, j *jobs.Service, id int64) jobs.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got, err := j.Get(context.Background(), id)
		if err != nil {
			t.Fatalf("get job %d: %v", id, err)
		}
		if got.State.IsTerminal() {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, _ := j.Get(context.Background(), id)
	t.Fatalf("job %d did not finish: state=%s step=%s err=%+v", id, got.State, got.Step, got.Error)
	return got
}

func TestJobsDiskRemovalProgressStepsAndRoutineExcluded(t *testing.T) {
	t.Parallel()
	w, j, _ := newStorageJobsWorld(t, true)
	ctx := context.Background()
	w.svc.usageEvery = 2 * time.Millisecond

	// Routine status/add operations stay out of Jobs.
	if _, err := w.svc.Status(ctx); err != nil {
		t.Fatal(err)
	}
	if ls, _ := j.List(ctx, jobs.ListOptions{Limit: 10}); len(ls.Jobs) != 0 {
		t.Fatalf("Status created jobs: %+v", ls.Jobs)
	}

	end := w.evacuation()
	pool, err := w.svc.RemoveDisk(ctx, poolUUID, "/dev/sdc")
	if err != nil {
		t.Fatalf("RemoveDisk: %v", err)
	}
	if pool.Operation == nil || pool.Operation.JobId == nil {
		t.Fatalf("RemoveDisk missing PoolOperation.JobId: %+v", pool.Operation)
	}
	jobID := *pool.Operation.JobId

	// Second removal on the same pool is refused with ErrBusy.
	if _, err := w.svc.RemoveDisk(ctx, poolUUID, "/dev/sdd"); !errors.Is(err, ErrBusy) {
		t.Fatalf("second RemoveDisk = %v, want ErrBusy", err)
	}

	// Simulate byte progress during evacuation.
	w.mu.Lock()
	w.usage = usageRows(
		"hdd.hdd1 (device 0):  sdb     rw     4000  1300   25%  ",
		"ssd.ssd1 (device 1):  sda     rw     4000  1000   25%  ",
		"hdd.hdd2 (device 2):  sdc     evacuating     4000  400   10%  400",
		"(no label) (device 3):  sdd     rw     4000  1300   25%  ")
	w.mu.Unlock()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := j.Get(ctx, jobID)
		if cur.Progress != nil && cur.Progress.Kind == jobs.ProgressBytes && cur.Progress.Current == 600 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mid, _ := j.Get(ctx, jobID)
	if mid.Progress == nil || mid.Progress.Kind != jobs.ProgressBytes || mid.Progress.Current != 600 {
		t.Fatalf("expected 600/1000 bytes progress, got %+v", mid.Progress)
	}

	end <- nil
	done := waitStorageJobTerminal(t, j, jobID)
	if done.Action != JobActionDiskRemove || done.State != jobs.StateCompleted {
		t.Fatalf("completed disk removal job = %+v", done)
	}
	if done.Links.FeatureRecordKind != "storage_removal" || !strings.Contains(done.Links.FeatureRecordID, "/dev/sdc") {
		t.Errorf("missing storage_removal link: %+v", done.Links)
	}
	if done.CanRetry {
		t.Errorf("disk removal must not be auto-retryable (CanRetry=true)")
	}
	if _, err := j.Retry(ctx, done.ID); !errors.Is(err, jobs.ErrNotRetryable) {
		t.Errorf("Retry on disk removal = %v, want ErrNotRetryable", err)
	}
}

func TestJobsDiskRemovalCancelDuringMovingAndRefuseAtRemoveDevice(t *testing.T) {
	t.Parallel()

	t.Run("cancel during moving restores disk rw and never calls RemoveDevice or Wipe", func(t *testing.T) {
		t.Parallel()
		w, j, _ := newStorageJobsWorld(t, true)
		ctx := context.Background()
		end := w.evacuation()

		pool, err := w.svc.RemoveDisk(ctx, poolUUID, "/dev/sdc")
		if err != nil {
			t.Fatal(err)
		}
		jobID := *pool.Operation.JobId

		if _, err := j.Cancel(ctx, jobID); err != nil {
			t.Fatalf("Cancel during moving: %v", err)
		}
		end <- errors.New("signal: killed")

		got := waitStorageJobTerminal(t, j, jobID)
		if got.State != jobs.StateCanceled {
			t.Fatalf("canceled disk removal state = %s, want canceled", got.State)
		}
		if len(w.commands("bcachefs", "device", "remove")) != 0 || len(w.zeroed) != 0 {
			t.Fatalf("canceled removal called remove=%v or wipe=%v", w.commands("bcachefs", "device", "remove"), w.zeroed)
		}
		if gotSet := w.commands("bcachefs", "device", "set-state"); len(gotSet) != 1 || gotSet[0] != "bcachefs device set-state rw /dev/sdc" {
			t.Fatalf("disk not restored to rw: %v", gotSet)
		}
	})

	t.Run("cancel refused atomically once removing begins", func(t *testing.T) {
		t.Parallel()
		w, j, _ := newStorageJobsWorld(t, true)
		ctx := context.Background()

		removeStarted := make(chan struct{})
		releaseRemove := make(chan struct{})
		var releaseOnce sync.Once
		unlockRemove := func() { releaseOnce.Do(func() { close(releaseRemove) }) }
		defer unlockRemove()
		var once sync.Once
		w.fake.On("bcachefs", "device", "evacuate").Reply("")
		w.fake.On("bcachefs", "device", "remove").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
			once.Do(func() { close(removeStarted) })
			<-releaseRemove
			return cmdrunner.Result{}, nil
		})

		pool, err := w.svc.RemoveDisk(ctx, poolUUID, "/dev/sdc")
		if err != nil {
			t.Fatal(err)
		}
		if pool.Operation == nil || pool.Operation.JobId == nil {
			t.Fatalf("RemoveDisk missing PoolOperation.JobId: %+v", pool.Operation)
		}
		jobID := *pool.Operation.JobId

		select {
		case <-removeStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("RemoveDevice did not start")
		}
		if _, err := j.Cancel(ctx, jobID); !errors.Is(err, jobs.ErrNotCancellable) {
			t.Fatalf("Cancel during RemoveDevice = %v, want ErrNotCancellable", err)
		}
		unlockRemove()
		got := waitStorageJobTerminal(t, j, jobID)
		if got.State != jobs.StateCompleted {
			t.Fatalf("disk removal after remove phase = %+v", got)
		}
	})
}

func TestJobsDiskRemovalDaemonRestartAndHostReboot(t *testing.T) {
	t.Parallel()

	t.Run("host reboot never replays disk removal and requires manual review", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, true, true)
		ctx := context.Background()
		st, _ := storetest.Open(t)

		j1 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j1.SetBootID("boot-old")
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "storage", Action: JobActionDiskRemove,
			Target:          jobs.JobTarget{Kind: "disk", ID: poolUUID + ":/dev/sdc", Label: "sdc from pool"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "storage_removal", FeatureRecordID: poolUUID + ":/dev/sdc"},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       false,
			Payload:         map[string]any{"pool_uuid": poolUUID, "disk": "/dev/sdc", "serial": "serial-sdc"},
		})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(map[string]removal{poolUUID: {
			PoolUUID: poolUUID, Mountpoint: "/var/mnt/pool", Disk: "/dev/sdc", Name: "sdc",
			Serial: "serial-sdc", Total: 1000, StartedAt: time.Now(), JobID: rec.ID, BootID: "boot-old",
		}})
		w.meta.m[removalsKey] = string(b)

		// Host boots into boot-new: ResumeRemovals and Jobs must NEVER replay evacuate or wipe.
		j2 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j2.SetBootID("boot-new")
		j2.RequireFeatureReady("storage")
		w.svc.UseJobs(j2)

		w.svc.ResumeRemovals(ctx)
		j2.MarkFeatureReady("storage")

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-done }()

		got := waitStorageJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateInterrupted {
			t.Fatalf("after host reboot state = %s, want interrupted", got.State)
		}
		if got.CanRetry {
			t.Errorf("interrupted disk removal must require manual review (CanRetry=true)")
		}
		if _, err := j2.Retry(ctx, got.ID); !errors.Is(err, jobs.ErrNotRetryable) {
			t.Errorf("Retry after host reboot = %v, want ErrNotRetryable", err)
		}
		if len(w.commands("bcachefs", "device", "evacuate")) != 0 || len(w.commands("bcachefs", "device", "remove")) != 0 || len(w.zeroed) != 0 {
			t.Fatalf("host reboot replayed disk work: evacuate=%v remove=%v wipe=%v",
				w.commands("bcachefs", "device", "evacuate"), w.commands("bcachefs", "device", "remove"), w.zeroed)
		}
	})

	t.Run("same-boot daemon restart adopts live ResumeRemovals tracking without duplicate launch", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, true, true)
		ctx := context.Background()
		st, _ := storetest.Open(t)
		end := w.evacuation()

		j1 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j1.SetBootID("boot-1")
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "storage", Action: JobActionDiskRemove,
			Target:          jobs.JobTarget{Kind: "disk", ID: poolUUID + ":/dev/sdc", Label: "sdc from pool"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "storage_removal", FeatureRecordID: poolUUID + ":/dev/sdc"},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       false,
			Payload:         map[string]any{"pool_uuid": poolUUID, "disk": "/dev/sdc", "serial": "serial-sdc"},
		})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(map[string]removal{poolUUID: {
			PoolUUID: poolUUID, Mountpoint: "/var/mnt/pool", Disk: "/dev/sdc", Name: "sdc",
			Serial: "serial-sdc", Total: 1000, StartedAt: time.Now(), JobID: rec.ID, BootID: "boot-1",
		}})
		w.meta.m[removalsKey] = string(b)

		j2 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j2.SetBootID("boot-1")
		j2.RequireFeatureReady("storage")
		w.svc.UseJobs(j2)

		w.svc.ResumeRemovals(ctx)
		j2.MarkFeatureReady("storage")

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-done }()

		w.waitOp(t, "moving", func(op *PoolOperation) bool { return op != nil && op.Phase == "moving" })
		end <- nil

		got := waitStorageJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateCompleted {
			t.Fatalf("adopted disk removal state = %s, want completed (%+v)", got.State, got)
		}
		if len(w.commands("bcachefs", "device", "evacuate")) != 1 {
			t.Fatalf("expected exactly 1 evacuate tracking call (no duplicate), got %v", w.commands("bcachefs", "device", "evacuate"))
		}
	})

	t.Run("same-boot daemon restart with unmounted pool marks interrupted and non-retryable", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, true, false) // pool not mounted
		ctx := context.Background()
		st, _ := storetest.Open(t)

		j1 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j1.SetBootID("boot-1")
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "storage", Action: JobActionDiskRemove,
			Target:          jobs.JobTarget{Kind: "disk", ID: poolUUID + ":/dev/sdc", Label: "sdc from pool"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "storage_removal", FeatureRecordID: poolUUID + ":/dev/sdc"},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       false,
			Payload:         map[string]any{"pool_uuid": poolUUID, "disk": "/dev/sdc", "serial": "serial-sdc"},
		})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(map[string]removal{poolUUID: {
			PoolUUID: poolUUID, Mountpoint: "/var/mnt/pool", Disk: "/dev/sdc", Name: "sdc",
			Serial: "serial-sdc", Total: 1000, StartedAt: time.Now(), JobID: rec.ID, BootID: "boot-1",
		}})
		w.meta.m[removalsKey] = string(b)

		j2 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j2.SetBootID("boot-1")
		j2.RequireFeatureReady("storage")
		w.svc.UseJobs(j2)

		w.svc.ResumeRemovals(ctx)
		j2.MarkFeatureReady("storage")

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-done }()

		got := waitStorageJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateInterrupted {
			t.Fatalf("unmounted restart state = %s, want interrupted", got.State)
		}
		if got.CanRetry {
			t.Errorf("interrupted disk removal must not be retryable")
		}
	})
}

func TestJobsDiskRemovalSameBootNeverMatchesBySerial(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, true, true)
	w.evacuation()
	// sdc and sdd share a serial; sdd was wiped before the restart and is
	// no member any more, so its sibling must not be taken for it.
	w.disk("sdc").serial = "bridge"
	w.disks = slices.DeleteFunc(w.disks, func(d *tdisk) bool { return d.name == "sdd" })
	w.usage = usageRows(
		"hdd.hdd1 (device 0):  sdb     rw     4000  1000   25%  ",
		"ssd.ssd1 (device 1):  sda     rw     4000  1000   25%  ",
		"hdd.hdd2 (device 2):  sdc     rw     4000  1000   25%  ")
	st, _ := storetest.Open(t)
	j := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.SetBootID("boot-1")
	w.svc.UseJobs(j)
	b, _ := json.Marshal(map[string]removal{poolUUID: {
		PoolUUID: poolUUID, Mountpoint: "/var/mnt/pool", Disk: "/dev/sdd", Name: "sdd",
		Serial: "bridge", Total: 1000, StartedAt: time.Now(), BootID: "boot-1",
	}})
	w.meta.m[removalsKey] = string(b)

	w.svc.ResumeRemovals(ctx)
	if len(w.commands("bcachefs", "device")) != 0 || len(w.zeroed) != 0 {
		t.Fatalf("zeroed %v, commands %v", w.zeroed, w.commands("bcachefs", "device"))
	}
	if v := w.meta.m[removalsKey]; v != "{}" {
		t.Fatalf("the stored removal stays: %q", v)
	}
}

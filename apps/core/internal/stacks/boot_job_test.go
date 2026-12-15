package stacks

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/storage"
)

func addBuiltStack(t *testing.T, svc *Service, fs *fakeSource, h *fakeHost, name string, autostart bool) {
	t.Helper()
	ctx := context.Background()
	h.On("systemctl", "--machine="+name).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.frozen {
			return cmdrunner.Result{ExitCode: 1, Stderr: "Failed to connect to bus: Connection timed out"}, nil
		}
		return cmdrunner.Result{}, nil
	})
	h.On("systemctl", "--machine="+name, "is-active").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.frozen {
			return cmdrunner.Result{ExitCode: 1, Stderr: "Failed to connect to bus: Connection timed out"}, nil
		}
		if !h.running || h.deadUnits[c.Args[len(c.Args)-1]] {
			return cmdrunner.Result{ExitCode: 3, Stdout: "failed\n"}, nil
		}
		return cmdrunner.Result{Stdout: "active\n"}, nil
	})
	src := "github:example/stack-" + name
	fs.set("rev-"+name, `{"version":"1.0","name":"`+name+`","nixpkgs":"nixos-unstable","health":{"units":["`+name+`.service"]}}`)
	if _, err := svc.Add(ctx, src, name); err != nil {
		t.Fatalf("Add(%s): %v", name, err)
	}
	if _, err := svc.Approve(ctx, name, "rev-"+name); err != nil {
		t.Fatalf("Approve(%s): %v", name, err)
	}
	if _, err := svc.SetAutostart(ctx, name, autostart); err != nil {
		t.Fatalf("SetAutostart(%s): %v", name, err)
	}
	// Build generation 1 by starting once and stopping, so boot tests exercise
	// starting built stacks.
	if _, err := svc.Start(ctx, name); err != nil {
		t.Fatalf("initial Start(%s): %v", name, err)
	}
	waitIdle(t, svc, name)
	if _, err := svc.Stop(ctx, name); err != nil {
		t.Fatalf("initial Stop(%s): %v", name, err)
	}
	waitIdle(t, svc, name)
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
}

func bootJobsIn(t *testing.T, j *jobs.Service) []jobs.Job {
	t.Helper()
	list, err := j.List(context.Background(), jobs.ListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	var out []jobs.Job
	for _, jb := range list.Jobs {
		if jb.Action == JobActionBootStacks {
			out = append(out, jb)
		}
	}
	return out
}

func TestBootJobMixedOutcomesAndSkipsDisabled(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()
	svc.healthTimeout = 0
	svc.healthEvery = time.Millisecond

	// Remove default "immich" from newRuntime so we control the exact stack set.
	if err := svc.Remove(ctx, "immich"); err != nil {
		t.Fatalf("Remove immich: %v", err)
	}

	addBuiltStack(t, svc, fs, h, "alpha", true)
	addBuiltStack(t, svc, fs, h, "beta", true)
	addBuiltStack(t, svc, fs, h, "gamma", false)

	// Make beta fail health check; alpha succeeds.
	svc.probe = func(_ context.Context, _ string) error { return nil }
	h.mu.Lock()
	h.deadUnits["beta.service"] = true
	h.mu.Unlock()

	j := jobs.New(svc.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.SetBootID("boot-mixed-1")
	svc.bootID = func() string { return "boot-mixed-1" }
	svc.UseJobs(j)

	svc.StartWanted(ctx)

	bjs := bootJobsIn(t, j)
	if len(bjs) != 1 {
		t.Fatalf("expected 1 boot job, got %d: %+v", len(bjs), bjs)
	}
	jb := bjs[0]
	if jb.State != jobs.StatePartiallyCompleted {
		t.Fatalf("boot job state = %s, want partially_completed (%+v)", jb.State, jb)
	}
	if jb.Initiator.Kind != jobs.InitiatorSystem || jb.Initiator.Name != "boot" {
		t.Errorf("initiator = %+v, want system/boot", jb.Initiator)
	}
	if jb.Progress == nil || jb.Progress.Current != 1 || jb.Progress.Total == nil || *jb.Progress.Total != 2 {
		t.Errorf("progress = %+v, want 1/2 ready", jb.Progress)
	}
	if len(jb.Items) != 2 {
		t.Fatalf("items = %d, want 2 (disabled gamma must be skipped): %+v", len(jb.Items), jb.Items)
	}

	byKey := map[string]jobs.JobItem{}
	for _, it := range jb.Items {
		byKey[it.Key] = it
	}
	if _, hasGamma := byKey["gamma"]; hasGamma {
		t.Errorf("disabled stack gamma should not appear in boot job items")
	}
	alpha := byKey["alpha"]
	if alpha.State != jobs.ItemCompleted || alpha.Step != "done" || alpha.FeatureRecordID != "alpha" {
		t.Errorf("alpha item = %+v, want completed/done", alpha)
	}
	beta := byKey["beta"]
	if beta.State != jobs.ItemFailed || beta.Error == nil || beta.Error.Message == "" || beta.FeatureRecordID != "beta" {
		t.Errorf("beta item = %+v, want failed with error and record id", beta)
	}
}

func TestBootJobNoEligibleStacks(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	ctx := context.Background()

	// Disable autostart on the only installed stack.
	if _, err := svc.SetAutostart(ctx, "immich", false); err != nil {
		t.Fatal(err)
	}

	j := jobs.New(svc.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.SetBootID("boot-empty-1")
	svc.bootID = func() string { return "boot-empty-1" }
	svc.UseJobs(j)

	svc.StartWanted(ctx)

	if bjs := bootJobsIn(t, j); len(bjs) != 0 {
		t.Fatalf("expected 0 boot jobs when no stacks have autostart enabled, got %d: %+v", len(bjs), bjs)
	}
}

func TestBootJobDelayedStorage(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()

	if err := svc.Remove(ctx, "immich"); err != nil {
		t.Fatal(err)
	}

	mountPath := filepath.Join(t.TempDir(), "cache")
	appRoot := filepath.Join(mountPath, "homelab", "stacks")
	ad := &fakeAppData{info: storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	}}
	svc.UseAppData(ad)

	addBuiltStack(t, svc, fs, h, "media", true)

	// Simulate reboot with Cache still unmounted.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   false,
	})

	j := jobs.New(svc.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.SetBootID("boot-storage-1")
	svc.bootID = func() string { return "boot-storage-1" }
	svc.UseJobs(j)

	svc.StartWanted(ctx)

	bjs := bootJobsIn(t, j)
	if len(bjs) != 1 {
		t.Fatalf("expected 1 boot job, got %d", len(bjs))
	}
	jb := bjs[0]
	if jb.State != jobs.StateRunning {
		t.Fatalf("boot job state while waiting for storage = %s, want running", jb.State)
	}
	if jb.Progress == nil || jb.Progress.Current != 0 || jb.Progress.Total == nil || *jb.Progress.Total != 1 {
		t.Errorf("boot job progress while waiting = %+v, want 0/1", jb.Progress)
	}
	if len(jb.Items) != 1 || jb.Items[0].State != jobs.ItemQueued || jb.Items[0].Wait == nil || jb.Items[0].Wait.Code != "storage_wait" {
		t.Fatalf("waiting item = %+v, want queued with storage_wait", jb.Items)
	}

	// Now mount Cache -> OnArrayMounted starts media and finishes the boot job.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	})
	svc.OnArrayMounted(ctx, mountPath, "Cache")

	got, err := j.Get(ctx, jb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != jobs.StateCompleted {
		t.Fatalf("boot job after mount = %s (%+v), want completed", got.State, got)
	}
	if got.Progress == nil || got.Progress.Current != 1 || got.Progress.Total == nil || *got.Progress.Total != 1 {
		t.Errorf("boot job progress after mount = %+v, want 1/1", got.Progress)
	}
	if len(got.Items) != 1 || got.Items[0].State != jobs.ItemCompleted || got.Items[0].Wait != nil {
		t.Errorf("completed item = %+v, want completed with nil wait", got.Items)
	}
}

func TestBootJobDaemonRestartMidBootAndSecondRealBoot(t *testing.T) {
	t.Parallel()
	svc1, fs, h := newRuntime(t)
	ctx := context.Background()

	if err := svc1.Remove(ctx, "immich"); err != nil {
		t.Fatal(err)
	}

	mountPath := filepath.Join(t.TempDir(), "cache")
	appRoot := filepath.Join(mountPath, "homelab", "stacks")
	ad := &fakeAppData{info: storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	}}
	svc1.UseAppData(ad)
	addBuiltStack(t, svc1, fs, h, "delayed", true)

	// Unmount storage before boot-1 so boot-1 stays active mid-boot.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   false,
	})

	j1 := jobs.New(svc1.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j1.SetBootID("boot-1")
	svc1.bootID = func() string { return "boot-1" }
	svc1.UseJobs(j1)
	svc1.StartWanted(ctx)

	bjs1 := bootJobsIn(t, j1)
	if len(bjs1) != 1 || bjs1[0].State != jobs.StateRunning {
		t.Fatalf("boot-1 initial job = %+v, want 1 running", bjs1)
	}
	boot1ID := bjs1[0].ID

	// ── Daemon restart MID-BOOT in the SAME boot (boot-1) ─────────────────
	svc2 := New(svc1.st, fs, svc1.host, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc2.probe = func(context.Context, string) error { return nil }
	svc2.UseAppData(ad)
	svc2.bootID = func() string { return "boot-1" }

	j2 := jobs.New(svc1.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j2.SetBootID("boot-1")
	j2.RequireFeatureReady("stacks")
	svc2.UseJobs(j2)
	svc2.SetRecoveryReady(func() { j2.MarkFeatureReady("stacks") })

	runCtx2, runCancel2 := context.WithCancel(ctx)
	runDone2 := make(chan struct{})
	go func() {
		defer close(runDone2)
		_ = j2.Run(runCtx2)
	}()

	svc2.StartWanted(runCtx2)

	// Must reconnect to the SAME boot job without creating a duplicate.
	bjs2 := bootJobsIn(t, j2)
	if len(bjs2) != 1 || bjs2[0].ID != boot1ID || bjs2[0].State != jobs.StateRunning {
		runCancel2()
		<-runDone2
		t.Fatalf("after same-boot restart: jobs = %+v, want single running job #%d", bjs2, boot1ID)
	}

	// Mount storage -> finishes the reconnected boot-1 job.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	})
	svc2.OnArrayMounted(runCtx2, mountPath, "Cache")
	finished1 := waitForJobTerminal(t, j2, boot1ID)
	if finished1.State != jobs.StateCompleted {
		runCancel2()
		<-runDone2
		t.Fatalf("boot-1 after mount = %+v, want completed", finished1)
	}
	runCancel2()
	<-runDone2

	// Another daemon restart in the SAME boot (boot-1) after completion must NOT create a new boot job.
	svc3 := New(svc1.st, fs, svc1.host, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc3.probe = func(context.Context, string) error { return nil }
	svc3.UseAppData(ad)
	svc3.bootID = func() string { return "boot-1" }
	j3 := jobs.New(svc1.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j3.SetBootID("boot-1")
	svc3.UseJobs(j3)
	svc3.StartWanted(ctx)
	if bjs3 := bootJobsIn(t, j3); len(bjs3) != 1 {
		t.Fatalf("after post-completion same-boot restart: got %d boot jobs, want 1", len(bjs3))
	}

	// ── Second REAL boot (boot-2) ─────────────────────────────────────────
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	svc4 := New(svc1.st, fs, svc1.host, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc4.probe = func(context.Context, string) error { return nil }
	svc4.UseAppData(ad)
	svc4.bootID = func() string { return "boot-2" }
	j4 := jobs.New(svc1.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j4.SetBootID("boot-2")
	svc4.UseJobs(j4)
	svc4.StartWanted(ctx)

	bjs4 := bootJobsIn(t, j4)
	if len(bjs4) != 2 {
		t.Fatalf("after second real boot: got %d boot jobs, want 2: %+v", len(bjs4), bjs4)
	}
	if bjs4[0].ID == boot1ID || bjs4[0].State != jobs.StateCompleted {
		t.Errorf("second boot job = %+v, want new completed job", bjs4[0])
	}
}

func TestBootJobInterruptedByRebootCreatesFreshBootJob(t *testing.T) {
	t.Parallel()
	svc1, fs, h := newRuntime(t)
	ctx := context.Background()

	if err := svc1.Remove(ctx, "immich"); err != nil {
		t.Fatal(err)
	}

	mountPath := filepath.Join(t.TempDir(), "cache")
	appRoot := filepath.Join(mountPath, "homelab", "stacks")
	ad := &fakeAppData{info: storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	}}
	svc1.UseAppData(ad)
	addBuiltStack(t, svc1, fs, h, "media", true)

	// Unmount storage on boot-1 so boot-1 stays Running when host reboots.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   false,
	})
	j1 := jobs.New(svc1.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j1.SetBootID("boot-old")
	svc1.bootID = func() string { return "boot-old" }
	svc1.UseJobs(j1)
	svc1.StartWanted(ctx)

	oldBootID := bootJobsIn(t, j1)[0].ID

	// Host reboots into boot-new with storage mounted.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	})
	svc2 := New(svc1.st, fs, svc1.host, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc2.probe = func(context.Context, string) error { return nil }
	svc2.UseAppData(ad)
	svc2.bootID = func() string { return "boot-new" }

	j2 := jobs.New(svc1.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j2.SetBootID("boot-new")
	j2.RequireFeatureReady("stacks")
	svc2.UseJobs(j2)
	svc2.SetRecoveryReady(func() { j2.MarkFeatureReady("stacks") })

	runCtx, runCancel := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = j2.Run(runCtx)
	}()
	defer func() {
		runCancel()
		<-runDone
	}()

	svc2.StartWanted(runCtx)

	oldJob := waitForJobTerminal(t, j2, oldBootID)
	if oldJob.State != jobs.StateInterrupted {
		t.Fatalf("old boot job state = %s, want interrupted (%+v)", oldJob.State, oldJob)
	}
	if len(oldJob.Items) != 1 || oldJob.Items[0].State != jobs.ItemInterrupted {
		t.Errorf("old boot item = %+v, want interrupted", oldJob.Items)
	}

	bjs := bootJobsIn(t, j2)
	if len(bjs) != 2 {
		t.Fatalf("expected 2 boot jobs (old interrupted + new completed), got %d", len(bjs))
	}
	if bjs[0].ID == oldBootID || bjs[0].State != jobs.StateCompleted {
		t.Errorf("new boot job = %+v, want completed", bjs[0])
	}
}

func TestBootJobEndToEndDelayedStorageNotificationReadSyncAndRecovery(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()
	svc.healthTimeout = 0
	svc.healthEvery = time.Millisecond
	svc.probe = func(context.Context, string) error { return nil }

	if err := svc.Remove(ctx, "immich"); err != nil {
		t.Fatal(err)
	}

	mountPath := filepath.Join(t.TempDir(), "cache")
	appRoot := filepath.Join(mountPath, "homelab", "stacks")
	ad := &fakeAppData{info: storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	}}
	svc.UseAppData(ad)

	// Track per-stack running state so starting alpha does not mark beta as already running.
	runningStacks := map[string]bool{}
	for _, stName := range []string{"alpha", "beta", "gamma"} {
		name := stName
		unit := unitName(name)
		h.On("systemd-run", "--unit="+unit).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
			h.mu.Lock()
			h.running = true
			runningStacks[name] = true
			h.mu.Unlock()
			return cmdrunner.Result{}, nil
		})
		h.On("systemctl", "stop", unit).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
			h.mu.Lock()
			runningStacks[name] = false
			h.mu.Unlock()
			return cmdrunner.Result{}, nil
		})
		h.On("systemctl", "is-active", unit).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
			h.mu.Lock()
			up := runningStacks[name]
			h.mu.Unlock()
			if up {
				return cmdrunner.Result{Stdout: "active\n"}, nil
			}
			return cmdrunner.Result{ExitCode: 3, Stdout: "inactive\n"}, nil
		})
	}

	addBuiltStack(t, svc, fs, h, "alpha", true)
	addBuiltStack(t, svc, fs, h, "beta", true)
	addBuiltStack(t, svc, fs, h, "gamma", false) // disabled (autostart=false)

	// Wire real notifications.Notifier + jobs.Service before simulating boot.
	notifier := notifications.New(notifications.Config{LinkBase: "https://homelab.example"}, notifications.NewDBStore(svc.st), nil)
	svc.notifier = notifier

	// Unmount Cache before boot so autostart stacks wait on delayed storage; beta will fail health check.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   false,
	})
	h.mu.Lock()
	h.deadUnits["beta.service"] = true
	h.mu.Unlock()

	j := jobs.New(svc.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.SetBootID("boot-e2e-1")
	j.UseNotifier(notifier)
	svc.bootID = func() string { return "boot-e2e-1" }
	svc.UseJobs(j)

	svc.StartWanted(ctx)

	// While storage is unmounted, boot job is running with 0/2 ready and gamma excluded.
	bjs := bootJobsIn(t, j)
	if len(bjs) != 1 || bjs[0].State != jobs.StateRunning || len(bjs[0].Items) != 2 {
		t.Fatalf("boot job while storage unmounted = %+v, want 1 running with 2 items", bjs)
	}
	bootID := bjs[0].ID

	// Mount delayed storage -> alpha succeeds, beta fails -> boot job finishes partially_completed.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	})
	svc.OnArrayMounted(ctx, mountPath, "Cache")

	got, err := j.Get(ctx, bootID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != jobs.StatePartiallyCompleted || got.Severity != jobs.SeverityError || !got.ProblemOpen {
		t.Fatalf("boot job after mount = state:%s sev:%s open:%v (%+v)", got.State, got.Severity, got.ProblemOpen, got)
	}

	// Exactly ONE notification listing beta (not alpha or disabled gamma) with error severity.
	snap, err := notifier.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Open) != 1 {
		t.Fatalf("expected 1 open notification problem, got %+v", snap.Open)
	}
	prob, ok := snap.Open["boot-stacks:boot-e2e-1"]
	if !ok || prob.Level != notifications.LevelError || prob.JobID == nil || *prob.JobID != bootID {
		t.Fatalf("boot problem = %+v", prob)
	}
	entries, _ := notifier.Log(ctx, 0, 10)
	if len(entries) != 1 || !strings.Contains(entries[0].Body, "beta") || strings.Contains(entries[0].Body, "alpha") || strings.Contains(entries[0].Body, "gamma") {
		t.Fatalf("boot notification log = %+v", entries)
	}

	// Shared read status: reading in Jobs clears both unread marks while leaving problem Open.
	if _, err := j.MarkReadJob(ctx, bootID); err != nil {
		t.Fatal(err)
	}
	counts, _ := j.Counts(ctx)
	snap, _ = notifier.Snapshot(ctx)
	if counts.UnreadFailed != 0 || snap.Open["boot-stacks:boot-e2e-1"].ReadAt == nil || len(snap.Open) != 1 {
		t.Fatalf("after read sync: unread_failed=%d snap.Open=%+v", counts.UnreadFailed, snap.Open)
	}

	// Fix beta and start it -> resolves boot-stacks:boot-e2e-1 while preserving the boot job in history.
	h.mu.Lock()
	delete(h.deadUnits, "beta.service")
	h.mu.Unlock()
	if _, err := svc.Start(ctx, "beta"); err != nil {
		t.Fatalf("retry start beta: %v", err)
	}
	waitIdle(t, svc, "beta")

	snap, _ = notifier.Snapshot(ctx)
	if len(snap.Open) != 0 {
		t.Fatalf("expected boot problem resolved after beta recovered, still open: %+v", snap.Open)
	}
	after, _ := j.Get(ctx, bootID)
	if after.State != jobs.StatePartiallyCompleted || after.ProblemOpen {
		t.Fatalf("earlier boot job should be preserved with problem_open=false, got %+v", after)
	}
}

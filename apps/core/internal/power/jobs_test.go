package power

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store/storetest"
)

func waitPowerCond(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func startPowerJobsQueue(t *testing.T, j *jobs.Service) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = j.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return cancel
}

func newPowerWithJobs(t *testing.T, bootID string) (*Service, *jobs.Service, *fakeLogind, *fakeStacks) {
	t.Helper()
	st, _ := storetest.Open(t)
	j := jobs.New(st, nil)
	j.SetBootID(bootID)
	jnl := &journal{}
	fs := &fakeStacks{j: jnl}
	fm := &fakeMounts{j: jnl}
	fl := &fakeLogind{j: jnl, down: make(chan PowerAction, 4)}
	svc := New(fs, &fakeBackups{}, fm, fl, st, cmdrunnertest.NewFake(), nil)
	svc.bootID = bootID
	svc.lingerMax = 10 * time.Millisecond
	svc.UseJobs(j)
	return svc, j, fl, fs
}

func TestAffectedJobsSeverityAndImpact(t *testing.T) {
	svc, j, _, _ := newPowerWithJobs(t, "boot-1")
	startPowerJobsQueue(t, j)

	release := make(chan struct{})
	defer close(release)
	started := make(chan string, 4)

	reg := func(action, feature string) {
		j.RegisterAction(action, jobs.ActionHandler{
			Feature:       feature,
			RequiredScope: httpx.ScopeOperator,
			Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
				started <- action
				<-release
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
	}
	reg("restore.stack", "restore")
	reg("storage.disk_remove", "storage")
	reg("backup.run", "backups")

	ctx := context.Background()
	_, _ = j.Enqueue(ctx, jobs.EnqueueRequest{Action: "restore.stack", Target: jobs.JobTarget{Kind: "stack", ID: "immich", Label: "Immich"}})
	_, _ = j.Enqueue(ctx, jobs.EnqueueRequest{Action: "storage.disk_remove", Target: jobs.JobTarget{Kind: "disk", ID: "sda", Label: "/dev/sda"}})
	_, _ = j.Enqueue(ctx, jobs.EnqueueRequest{Action: "backup.run", Target: jobs.JobTarget{Kind: "backup", ID: "nightly", Label: "Nightly"}})
	for range 3 {
		<-started
	}

	st := svc.Status(ctx)
	if len(st.AffectedJobs) != 3 {
		t.Fatalf("AffectedJobs = %+v, want 3", st.AffectedJobs)
	}
	byAction := map[string]PowerAffectedJob{}
	for _, aj := range st.AffectedJobs {
		byAction[aj.Action] = aj
	}
	if byAction["restore.stack"].Impact != ImpactRestore || byAction["restore.stack"].Severity != SeverityCritical {
		t.Errorf("restore impact/severity = %+v", byAction["restore.stack"])
	}
	if byAction["storage.disk_remove"].Impact != ImpactDiskOperation || byAction["storage.disk_remove"].Severity != SeverityCritical {
		t.Errorf("storage impact/severity = %+v", byAction["storage.disk_remove"])
	}
	if byAction["backup.run"].Impact != ImpactBackup || byAction["backup.run"].Severity != SeverityWarning {
		t.Errorf("backup impact/severity = %+v", byAction["backup.run"])
	}
	// Non-force immediate reboot must be refused while active jobs exist.
	err := svc.RequestWithOptions(ctx, Reboot, false, false, false)
	var prob *httpx.Problem
	if !errors.As(err, &prob) || prob.Code != "busy" {
		t.Fatalf("expected busy conflict, got %v", err)
	}
}

func TestDeferredPowerWaitHoldCancelAndExecuteOnce(t *testing.T) {
	svc, j, fl, fs := newPowerWithJobs(t, "boot-1")
	startPowerJobsQueue(t, j)

	blockerStarted := make(chan struct{})
	releaseBlocker := make(chan struct{})
	var schedRuns atomic.Int32

	j.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:       "backups",
		RequiredScope: httpx.ScopeOperator,
		Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
			if rc.Job.Initiator.Kind == jobs.InitiatorSchedule {
				schedRuns.Add(1)
				return jobs.RunResult{State: jobs.StateCompleted}
			}
			close(blockerStarted)
			<-releaseBlocker
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	ctx := context.Background()
	blocker, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "b1", Label: "Daily"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
	})
	if err != nil {
		t.Fatalf("Enqueue blocker: %v", err)
	}
	<-blockerStarted

	// Frozen stacks still refuse deferred reboot without thaw.
	fs.frozen = []string{"plex"}
	err = svc.RequestWithOptions(ctx, Reboot, false, false, true)
	var prob *httpx.Problem
	if !errors.As(err, &prob) || prob.Code != "stacks_frozen" {
		t.Fatalf("expected stacks_frozen, got %v", err)
	}
	fs.frozen = nil

	// Combining force and wait_for_jobs is rejected.
	err = svc.RequestWithOptions(ctx, Reboot, true, false, true)
	if !errors.As(err, &prob) || prob.Code != "invalid_request" {
		t.Fatalf("expected invalid_request, got %v", err)
	}

	// 1. Defer reboot while backup runs; verify status shows deferred (phase idle) and holds scheduled work.
	if err := svc.RequestWithOptions(ctx, Reboot, false, false, true); err != nil {
		t.Fatalf("RequestWithOptions(wait): %v", err)
	}
	waitPowerCond(t, 3*time.Second, func() bool {
		st := svc.Status(ctx)
		return st.Phase == PhaseIdle && st.Deferred != nil && st.Deferred.Action == Reboot &&
			st.Deferred.Wait != nil && st.Deferred.Wait.Code == "jobs_running" &&
			st.Deferred.Wait.BlockingJobID != nil && *st.Deferred.Wait.BlockingJobID == blocker.ID
	}, "deferred reboot waiting on blocker")

	// Scheduled backup arrives during the wait: must be held with power_hold.
	sched1, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "s1", Label: "Scheduled 1"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "nightly"},
	})
	if err != nil {
		t.Fatalf("Enqueue sched1: %v", err)
	}
	waitPowerCond(t, 3*time.Second, func() bool {
		got, err := j.Get(ctx, sched1.ID)
		return err == nil && got.State == jobs.StateQueued && got.Wait != nil && got.Wait.Code == "power_hold"
	}, "sched1 held by power_hold")

	// Cancel deferred reboot: hold releases immediately and sched1 runs.
	if err := svc.CancelDeferred(ctx); err != nil {
		t.Fatalf("CancelDeferred: %v", err)
	}
	if st := svc.Status(ctx); st.Deferred != nil {
		t.Fatalf("expected nil Deferred after cancel, got %+v", st.Deferred)
	}
	waitPowerCond(t, 3*time.Second, func() bool {
		got, err := j.Get(ctx, sched1.ID)
		return err == nil && got.State == jobs.StateCompleted
	}, "sched1 completed after deferred cancel")

	// 2. Defer shutdown, enqueue another scheduled backup, then finish blocker:
	// shutdown must execute ONCE without waiting on the held scheduled job.
	if err := svc.RequestWithOptions(ctx, PowerOff, false, false, true); err != nil {
		t.Fatalf("RequestWithOptions(poweroff, wait): %v", err)
	}
	sched2, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "s2", Label: "Scheduled 2"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "nightly"},
	})
	if err != nil {
		t.Fatalf("Enqueue sched2: %v", err)
	}
	waitPowerCond(t, 3*time.Second, func() bool {
		got, err := j.Get(ctx, sched2.ID)
		return err == nil && got.State == jobs.StateQueued && got.Wait != nil && got.Wait.Code == "power_hold"
	}, "sched2 held by power_hold")

	close(releaseBlocker)
	waitPowerCond(t, 5*time.Second, func() bool {
		for _, ev := range fl.j.list() {
			if ev == "logind poweroff" {
				return true
			}
		}
		return false
	}, "deferred poweroff called logind.Shutdown")

	shutdownCalls := 0
	for _, ev := range fl.j.list() {
		if ev == "logind poweroff" {
			shutdownCalls++
		}
	}
	if shutdownCalls != 1 {
		t.Fatalf("logind poweroff calls = %d, want 1 (journal=%v)", shutdownCalls, fl.j.list())
	}
}

func TestForcePowerCancelsDeferredAndRunsOnce(t *testing.T) {
	svc, j, fl, _ := newPowerWithJobs(t, "boot-1")
	startPowerJobsQueue(t, j)

	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	j.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:       "backups",
		RequiredScope: httpx.ScopeOperator,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			close(started)
			<-release
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	ctx := context.Background()
	_, _ = j.Enqueue(ctx, jobs.EnqueueRequest{Action: "backup.run", Target: jobs.JobTarget{Kind: "backup", ID: "b1", Label: "Daily"}})
	<-started

	if err := svc.RequestWithOptions(ctx, Reboot, false, false, true); err != nil {
		t.Fatalf("RequestWithOptions(wait): %v", err)
	}
	var deferredID int64
	waitPowerCond(t, 3*time.Second, func() bool {
		st := svc.Status(ctx)
		if st.Deferred != nil {
			deferredID = st.Deferred.JobID
			return true
		}
		return false
	}, "deferred reboot visible")

	// Operator forces immediate reboot: deferred job must be canceled and reboot runs once.
	if err := svc.RequestWithOptions(ctx, Reboot, true, false, false); err != nil {
		t.Fatalf("RequestWithOptions(force): %v", err)
	}
	waitPowerCond(t, 5*time.Second, func() bool {
		for _, ev := range fl.j.list() {
			if ev == "logind reboot" {
				return true
			}
		}
		return false
	}, "forced reboot called logind.Shutdown")

	got, err := j.Get(ctx, deferredID)
	if err != nil || got.State != jobs.StateCanceled {
		t.Fatalf("deferred job after force = %+v (err=%v), want canceled", got, err)
	}
	calls := 0
	for _, ev := range fl.j.list() {
		if ev == "logind reboot" {
			calls++
		}
	}
	if calls != 1 {
		t.Fatalf("logind reboot calls = %d, want 1", calls)
	}
}

func TestDeferredPowerSurvivesDaemonRestartAndSkipsAfterReboot(t *testing.T) {
	st, _ := storetest.Open(t)
	ctx := context.Background()

	// Daemon 1 (boot-A): backup running, deferred reboot queued.
	j1 := jobs.New(st, nil)
	j1.SetBootID("boot-A")
	jnl1 := &journal{}
	fl1 := &fakeLogind{j: jnl1, down: make(chan PowerAction, 4)}
	svc1 := New(&fakeStacks{j: jnl1}, &fakeBackups{}, &fakeMounts{j: jnl1}, fl1, st, cmdrunnertest.NewFake(), nil)
	svc1.bootID = "boot-A"
	svc1.lingerMax = 10 * time.Millisecond
	svc1.UseJobs(j1)

	release1 := make(chan struct{})
	started1 := make(chan struct{})
	j1.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:         "backups",
		RequiredScope:   httpx.ScopeOperator,
		ReconcilePolicy: jobs.ReconcileInterrupt,
		Run: func(rctx context.Context, _ *jobs.RunContext) jobs.RunResult {
			close(started1)
			select {
			case <-release1:
			case <-rctx.Done():
				return jobs.RunResult{}
			}
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	stop1 := startPowerJobsQueue(t, j1)
	_, _ = j1.Enqueue(ctx, jobs.EnqueueRequest{Action: "backup.run", Target: jobs.JobTarget{Kind: "backup", ID: "b1", Label: "Daily"}})
	<-started1
	if err := svc1.RequestWithOptions(ctx, Reboot, false, false, true); err != nil {
		t.Fatalf("RequestWithOptions(wait): %v", err)
	}
	var deferredID int64
	waitPowerCond(t, 3*time.Second, func() bool {
		if d := svc1.Status(ctx).Deferred; d != nil {
			deferredID = d.JobID
			return true
		}
		return false
	}, "deferred reboot queued in daemon 1")

	// Simulate daemon restart in the SAME boot (boot-A): backup is interrupted by
	// reconciliation, then deferred reboot MUST still run once!
	stop1()

	j2 := jobs.New(st, nil)
	j2.SetBootID("boot-A")
	jnl2 := &journal{}
	fl2 := &fakeLogind{j: jnl2, down: make(chan PowerAction, 4)}
	svc2 := New(&fakeStacks{j: jnl2}, &fakeBackups{}, &fakeMounts{j: jnl2}, fl2, st, cmdrunnertest.NewFake(), nil)
	svc2.bootID = "boot-A"
	svc2.lingerMax = 10 * time.Millisecond
	svc2.UseJobs(j2)
	j2.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:         "backups",
		RequiredScope:   httpx.ScopeOperator,
		ReconcilePolicy: jobs.ReconcileInterrupt,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})
	stop2 := startPowerJobsQueue(t, j2)
	defer stop2()

	waitPowerCond(t, 5*time.Second, func() bool {
		got, err := j2.Get(ctx, deferredID)
		return err == nil && got.State == jobs.StateCompleted
	}, "deferred reboot survived daemon restart and completed")
	got, err := j2.Get(ctx, deferredID)
	if err != nil || got.State != jobs.StateCompleted {
		t.Fatalf("deferred job after restart = %+v (err=%v), want completed", got, err)
	}

	// Now verify a queued deferred reboot from an OLD boot_id does NOT reboot again
	// after the host already rebooted into boot-B.
	st2, _ := storetest.Open(t)
	jOld := jobs.New(st2, nil)
	jOld.SetBootID("boot-B")
	jnlB := &journal{}
	flB := &fakeLogind{j: jnlB, down: make(chan PowerAction, 4)}
	svcB := New(&fakeStacks{j: jnlB}, &fakeBackups{}, &fakeMounts{j: jnlB}, flB, st2, cmdrunnertest.NewFake(), nil)
	svcB.bootID = "boot-B"
	svcB.lingerMax = 10 * time.Millisecond
	svcB.UseJobs(jOld)
	oldJob, err := jOld.Create(ctx, jobs.CreateRequest{
		Feature:            "system",
		Action:             JobActionReboot,
		Target:             jobs.JobTarget{Kind: "host", ID: "host", Label: "Host"},
		Initiator:          jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:              jobs.StateQueued,
		AllowedPayloadKeys: []string{"action", "thaw", "boot_id"},
		Payload:            map[string]any{"action": "reboot", "thaw": false, "boot_id": "boot-A"},
	})
	if err != nil {
		t.Fatalf("Create old-boot power job: %v", err)
	}
	stopB := startPowerJobsQueue(t, jOld)
	defer stopB()
	waitPowerCond(t, 3*time.Second, func() bool {
		g, err := jOld.Get(ctx, oldJob.ID)
		return err == nil && g.State == jobs.StateCompleted && g.OutcomeCode == "already_rebooted"
	}, "stale boot_id reboot completed without rebooting again")
	if len(flB.j.list()) != 0 {
		t.Fatalf("host rebooted again on stale boot_id! journal=%v", flB.j.list())
	}
}

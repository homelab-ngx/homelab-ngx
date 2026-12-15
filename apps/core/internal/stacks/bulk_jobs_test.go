package stacks

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
)

func TestBulkStartStopRestartCreateOneJobAndPreservePartialResults(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	// Build two stacks (alpha and beta) without Jobs interfering in setup by
	// detaching temporarily, then re-attaching Jobs.
	svc.mu.Lock()
	svc.jobs = nil
	svc.mu.Unlock()
	addBuiltStack(t, svc, fs, h, "alpha", true)
	addBuiltStack(t, svc, fs, h, "beta", true)
	svc.UseJobs(j)

	// BulkStart with 2 valid stacks + 1 missing stack -> 1 grouped job, partially_completed.
	res, err := svc.BulkStart(ctx, []string{"alpha", "missing", "beta"})
	if err != nil {
		t.Fatalf("BulkStart: %v", err)
	}
	if res.JobId == nil || *res.JobId <= 0 {
		t.Fatalf("BulkStart missing JobId: %+v", res)
	}
	startJob := waitForJobTerminal(t, j, *res.JobId)
	if startJob.Action != JobActionBulkStart {
		t.Errorf("action = %q, want %q", startJob.Action, JobActionBulkStart)
	}
	if startJob.State != jobs.StatePartiallyCompleted {
		t.Fatalf("startJob state = %s, want partially_completed (%+v)", startJob.State, startJob)
	}
	if startJob.Progress == nil || startJob.Progress.Current != 2 || startJob.Progress.Total == nil || *startJob.Progress.Total != 3 {
		t.Errorf("startJob progress = %+v, want 2/3", startJob.Progress)
	}
	if len(startJob.Items) != 3 {
		t.Fatalf("startJob items = %d, want 3", len(startJob.Items))
	}
	if startJob.Items[0].Key != "alpha" || startJob.Items[0].State != jobs.ItemCompleted {
		t.Errorf("item[0] = %+v, want alpha completed", startJob.Items[0])
	}
	if startJob.Items[1].Key != "missing" || startJob.Items[1].State != jobs.ItemFailed || startJob.Items[1].Error == nil {
		t.Errorf("item[1] = %+v, want missing failed with error", startJob.Items[1])
	}
	if startJob.Items[2].Key != "beta" || startJob.Items[2].State != jobs.ItemCompleted {
		t.Errorf("item[2] = %+v, want beta completed", startJob.Items[2])
	}

	// BulkRestart -> 1 grouped job, completed.
	restartRes, err := svc.BulkRestart(ctx, []string{"alpha", "beta"})
	if err != nil {
		t.Fatalf("BulkRestart: %v", err)
	}
	if restartRes.JobId == nil {
		t.Fatalf("BulkRestart missing JobId")
	}
	restartJob := waitForJobTerminal(t, j, *restartRes.JobId)
	if restartJob.Action != JobActionBulkRestart || restartJob.State != jobs.StateCompleted {
		t.Fatalf("restartJob = %+v, want completed %s", restartJob, JobActionBulkRestart)
	}
	if restartJob.Progress == nil || restartJob.Progress.Current != 2 || restartJob.Progress.Total == nil || *restartJob.Progress.Total != 2 {
		t.Errorf("restartJob progress = %+v, want 2/2", restartJob.Progress)
	}

	// BulkStop -> 1 grouped job, completed.
	stopRes, err := svc.BulkStop(ctx, []string{"alpha", "beta"})
	if err != nil {
		t.Fatalf("BulkStop: %v", err)
	}
	if stopRes.JobId == nil {
		t.Fatalf("BulkStop missing JobId")
	}
	stopJob := waitForJobTerminal(t, j, *stopRes.JobId)
	if stopJob.Action != JobActionBulkStop || stopJob.State != jobs.StateCompleted {
		t.Fatalf("stopJob = %+v, want completed %s", stopJob, JobActionBulkStop)
	}
	if stopJob.Progress == nil || stopJob.Progress.Current != 2 || stopJob.Progress.Total == nil || *stopJob.Progress.Total != 2 {
		t.Errorf("stopJob progress = %+v, want 2/2", stopJob.Progress)
	}

	// Verify only 3 jobs exist total (1 bulk_start, 1 bulk_restart, 1 bulk_stop).
	list, err := j.List(ctx, jobs.ListOptions{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Jobs) != 3 {
		t.Fatalf("total jobs = %d, want 3", len(list.Jobs))
	}
}

func TestSingleManualStartStopRestartCreatesNoJob(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	svc.mu.Lock()
	svc.jobs = nil
	svc.mu.Unlock()
	addBuiltStack(t, svc, fs, h, "solo", true)
	svc.UseJobs(j)

	// Direct single-stack Start/Restart/Stop on already-built stack create no job.
	if _, err := svc.Start(ctx, "solo"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitIdle(t, svc, "solo")
	if _, err := svc.Restart(ctx, "solo"); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	waitIdle(t, svc, "solo")
	if _, err := svc.Stop(ctx, "solo"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitIdle(t, svc, "solo")

	// Bulk endpoints with 1 stack also delegate and create no job.
	if r, err := svc.BulkStart(ctx, []string{"solo"}); err != nil || r.JobId != nil {
		t.Fatalf("BulkStart(1) = %+v, %v; want nil JobId", r, err)
	}
	waitIdle(t, svc, "solo")
	if r, err := svc.BulkRestart(ctx, []string{"solo"}); err != nil || r.JobId != nil {
		t.Fatalf("BulkRestart(1) = %+v, %v; want nil JobId", r, err)
	}
	waitIdle(t, svc, "solo")
	if r, err := svc.BulkStop(ctx, []string{"solo"}); err != nil || r.JobId != nil {
		t.Fatalf("BulkStop(1) = %+v, %v; want nil JobId", r, err)
	}
	waitIdle(t, svc, "solo")

	list, err := j.List(ctx, jobs.ListOptions{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Jobs) != 0 {
		t.Fatalf("single manual start/stop/restart created %d jobs, want 0: %+v", len(list.Jobs), list.Jobs)
	}
}

func TestBulkUpdateGroupsMultipleStacksIntoOneJob(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	svc.mu.Lock()
	svc.jobs = nil
	svc.mu.Unlock()
	addBuiltStack(t, svc, fs, h, "alpha", true)
	addBuiltStack(t, svc, fs, h, "beta", true)

	// Push new approved commits for both stacks.
	fs.set("rev-alpha-2", `{"version":"1.0","name":"alpha","nixpkgs":"nixos-unstable","health":{"units":["alpha.service"]}}`)
	if _, err := svc.Fetch(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "alpha", "rev-alpha-2"); err != nil {
		t.Fatal(err)
	}
	fs.set("rev-beta-2", `{"version":"1.0","name":"beta","nixpkgs":"nixos-unstable","health":{"units":["beta.service"]}}`)
	if _, err := svc.Fetch(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "beta", "rev-beta-2"); err != nil {
		t.Fatal(err)
	}
	svc.UseJobs(j)

	res, err := svc.UpdateAllWithJob(ctx, nil)
	if err != nil {
		t.Fatalf("UpdateAllWithJob: %v", err)
	}
	if len(res.Queued) != 2 || res.JobId == nil {
		t.Fatalf("UpdateAllWithJob = %+v, want 2 queued and non-nil JobId", res)
	}
	updJob := waitForJobTerminal(t, j, *res.JobId)
	if updJob.Action != JobActionBulkUpdate || updJob.State != jobs.StateCompleted {
		t.Fatalf("updJob = %+v, want completed %s", updJob, JobActionBulkUpdate)
	}
	if len(updJob.Items) != 2 {
		t.Fatalf("updJob items = %d, want 2", len(updJob.Items))
	}
	for _, it := range updJob.Items {
		if it.State != jobs.ItemCompleted || it.FeatureRecordKind != "stack_update" || it.FeatureRecordID == "" {
			t.Errorf("item %q = %+v, want completed with stack_update link", it.Key, it)
		}
	}

	// Only 1 job in total (grouped, not 2 separate stack.update jobs).
	list, err := j.List(ctx, jobs.ListOptions{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Jobs) != 1 {
		t.Fatalf("total jobs = %d, want 1", len(list.Jobs))
	}
}

func TestBulkJobAuthorizationAndRestartInterruptNeverReplays(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, stop := newJobsRuntime(t)
	ctx := context.Background()

	svc.mu.Lock()
	svc.jobs = nil
	svc.mu.Unlock()
	addBuiltStack(t, svc, fs, h, "alpha", true)
	addBuiltStack(t, svc, fs, h, "beta", true)
	svc.UseJobs(j)

	// Pause jobs loop by stopping it and creating a Running bulk job in SQLite
	// to verify restart reconciliation marks remaining items interrupted without replaying.
	stop()

	now := time.Now()
	total := int64(2)
	created, err := j.Create(ctx, jobs.CreateRequest{
		Feature:                 "stacks",
		Action:                  JobActionBulkStart,
		Target:                  jobs.JobTarget{Kind: "stacks", ID: "alpha,beta", Label: "2 stacks"},
		Initiator:               jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		RequiredScope:           httpx.ScopeControl,
		State:                   jobs.StateRunning,
		Step:                    string(StackStepStart),
		Progress:                &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 1, Total: &total},
		ReconcilePolicy:         jobs.ReconcileInterrupt,
		CancellableWhileRunning: true,
		Retryable:               true,
		Payload:                 map[string]any{"stacks": []string{"alpha", "beta"}},
		AllowedPayloadKeys:      []string{"stacks"},
		Items: []jobs.ItemSpec{
			{Key: "alpha", Label: "alpha", Position: 0, State: jobs.ItemCompleted, Step: "done", StartedAt: &now, FinishedAt: &now},
			{Key: "beta", Label: "beta", Position: 1, State: jobs.ItemRunning, Step: "start", StartedAt: &now},
		},
	})
	if err != nil {
		t.Fatalf("Create running bulk job: %v", err)
	}

	// Simulate daemon restart: new jobs.Service reconciles the running bulk job.
	j2 := jobs.New(svc.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j2.SetStackScopeChecker(svc.HasAPIScope)
	svc.UseJobs(j2)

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

	reconciled := waitForJobTerminal(t, j2, created.ID)
	if reconciled.State != jobs.StateInterrupted {
		t.Fatalf("reconciled bulk job = %s, want interrupted", reconciled.State)
	}
	if len(reconciled.Items) != 2 {
		t.Fatalf("reconciled items = %d, want 2", len(reconciled.Items))
	}
	if reconciled.Items[0].State != jobs.ItemCompleted {
		t.Errorf("completed item alpha should be preserved, got %s", reconciled.Items[0].State)
	}
	if reconciled.Items[1].State != jobs.ItemInterrupted {
		t.Errorf("running item beta should be interrupted, got %s", reconciled.Items[1].State)
	}

	// Verify scope enforcement on Retry: a stack without control scope cannot retry bulk_start.
	stackReadCtx := httpx.WithCallerStack(ctx, "caller")
	if _, err := j2.Retry(stackReadCtx, created.ID); !errors.Is(err, jobs.ErrForbidden) {
		t.Errorf("Retry bulk_start without control scope = %v, want ErrForbidden", err)
	}
}

package stacks

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/jobs/jobstest"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

// wantActions checks the actions of every job there is, newest first.
func wantActions(t *testing.T, j *jobs.Service, want ...string) {
	t.Helper()
	list, err := j.List(context.Background(), jobs.ListOptions{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(list.Jobs))
	for i, job := range list.Jobs {
		got[i] = job.Action
	}
	if !slices.Equal(got, want) {
		t.Fatalf("jobs = %v, want %v", got, want)
	}
}

func TestBulkStartStopRestartCreateOneJobAndPreservePartialResults(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	// Build two stacks (alpha and beta) without Jobs interfering in setup by
	// detaching temporarily, then re-attaching Jobs.
	addBuiltStack(t, svc, fs, h, "alpha", true)
	addBuiltStack(t, svc, fs, h, "beta", true)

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

	// Besides the two installs: 1 bulk_start, 1 bulk_restart, 1 bulk_stop.
	wantActions(t, j, JobActionBulkStop, JobActionBulkRestart, JobActionBulkStart, JobActionInstall, JobActionInstall)
}

func TestSingleManualStartStopRestartCreatesNoJob(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	addBuiltStack(t, svc, fs, h, "solo", true)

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

	wantActions(t, j, JobActionInstall)
}

func TestBulkUpdateGroupsMultipleStacksIntoOneJob(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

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

	// One grouped job, not 2 separate stack.update jobs.
	wantActions(t, j, JobActionBulkUpdate, JobActionInstall, JobActionInstall)
}

func TestBulkUpdateRetrySkipsCurrentStacksAndResolvesProblem(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()
	notifier := notifications.New(notifications.Config{}, notifications.NewDBStore(svc.st), nil)
	j.UseNotifier(notifier)

	for _, name := range []string{"alpha", "beta"} {
		addBuiltStack(t, svc, fs, h, name, true)
		rev := "rev-" + name + "-2"
		fs.set(rev, `{"version":"1.0","name":"`+name+`","nixpkgs":"nixos-unstable","health":{"units":["`+name+`.service"]}}`)
		if _, err := svc.Fetch(ctx, name); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Approve(ctx, name, rev); err != nil {
			t.Fatal(err)
		}
	}

	// Fail the second build of the first attempt only.
	var builds atomic.Int32
	hook := &ctxRunner{base: svc.r}
	hook.setHook(func(_ context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name == "iets" && slices.Contains(c.Args, "build") && builds.Add(1) == 2 {
			res, err := fail(1, "build unavailable")
			return true, res, err
		}
		return false, cmdrunner.Result{}, nil
	})
	svc.r = hook

	res, err := svc.UpdateAllWithJob(ctx, nil)
	if err != nil || res.JobId == nil || !slices.Equal(res.Queued, []string{"alpha", "beta"}) {
		t.Fatalf("UpdateAllWithJob = %+v, %v", res, err)
	}
	first := waitForJobTerminal(t, j, *res.JobId)
	if first.State != jobs.StatePartiallyCompleted || len(first.Items) != 2 ||
		first.Items[0].State != jobs.ItemCompleted || first.Items[1].State != jobs.ItemFailed {
		t.Fatalf("first update = %+v, want alpha completed and beta failed", first)
	}

	waitForProblem := func(open bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			snap, err := notifier.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, found := snap.Open[first.ProblemKey]; open == found {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("problem %q open = %v, want %v", first.ProblemKey, !open, open)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitForProblem(true)

	retried, err := j.Retry(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := waitForJobTerminal(t, j, retried.ID)
	if got.State != jobs.StateCompleted || got.Error != nil ||
		got.Progress == nil || got.Progress.Current != 2 || got.Progress.Total == nil || *got.Progress.Total != 2 {
		t.Fatalf("retry = %+v, want completed at 2/2 without errors", got)
	}
	if len(got.Items) != 2 || got.Items[1].State != jobs.ItemCompleted || got.Items[1].FeatureRecordKind != attemptRecord {
		t.Fatalf("retry items = %+v, want beta updated", got.Items)
	}
	skipped := got.Items[0]
	if skipped.Key != "alpha" || skipped.State != jobs.ItemSkipped || skipped.Step != "up_to_date" ||
		skipped.Error != nil || skipped.FeatureRecordKind != "stack" || skipped.FinishedAt == nil {
		t.Fatalf("alpha = %+v, want skipped without a new update attempt", skipped)
	}
	waitForProblem(false)
	for _, id := range []int64{first.ID, got.ID} {
		job, err := j.Get(ctx, id)
		if err != nil || job.ProblemOpen || job.ProblemKey != first.ProblemKey {
			t.Fatalf("job %d after retry = %+v, %v; want the resolved problem", id, job, err)
		}
	}

	// A repeated explicit request can consist entirely of already current stacks.
	for _, names := range [][]string{{"alpha", "beta"}, {"alpha"}} {
		res, err := svc.UpdateAllWithJob(ctx, names)
		if err != nil || res.JobId == nil {
			t.Fatalf("UpdateAllWithJob(%v) = %+v, %v", names, res, err)
		}
		got := waitForJobTerminal(t, j, *res.JobId)
		if got.State != jobs.StateCompleted || got.OutcomeCode != "unchanged" ||
			got.Progress == nil || got.Progress.Current != int64(len(names)) ||
			len(got.Items) != len(names) {
			t.Fatalf("no-op update = %+v, want all stacks accounted for", got)
		}
		for _, it := range got.Items {
			if it.State != jobs.ItemSkipped || it.Error != nil {
				t.Errorf("no-op item = %+v, want skipped", it)
			}
		}
	}
	// An unrelated approval conflict still fails the item when a sibling is skipped.
	fs.set("rev-gamma", `{"version":"1.0","name":"gamma","nixpkgs":"nixos-unstable","health":{"units":["gamma.service"]}}`)
	if _, err := svc.Add(ctx, "github:example/stack-gamma", "gamma"); err != nil {
		t.Fatal(err)
	}
	res, err = svc.UpdateAllWithJob(ctx, []string{"alpha", "gamma"})
	if err != nil || res.JobId == nil {
		t.Fatalf("UpdateAllWithJob with an unapproved stack = %+v, %v", res, err)
	}
	mixed := waitForJobTerminal(t, j, *res.JobId)
	if mixed.State != jobs.StatePartiallyCompleted || len(mixed.Items) != 2 ||
		mixed.Items[0].State != jobs.ItemSkipped || mixed.Items[1].State != jobs.ItemFailed ||
		mixed.Items[1].Error == nil || mixed.Items[1].Error.Code != "not_approved" {
		t.Fatalf("mixed update = %+v, want alpha skipped and gamma refused for missing approval", mixed)
	}
	if got := builds.Load(); got != 3 {
		t.Errorf("builds = %d, want 2 on first attempt and 1 on retry", got)
	}
}

func TestBulkJobAuthorizationAndRestartInterruptNeverReplays(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, stop := newJobsRuntime(t)
	ctx := context.Background()

	addBuiltStack(t, svc, fs, h, "alpha", true)
	addBuiltStack(t, svc, fs, h, "beta", true)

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
	j2 := jobstest.New(t, svc.st)
	j2.SetStackScopeChecker(svc.HasAPIScope)
	svc.useJobs(j2)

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

func TestBulkUpdateInterruptedByHostShutdownCountsJustFinishedStack(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	beforeGen := make(map[string]int64, 3)
	for _, name := range []string{"alpha", "beta", "gamma"} {
		addBuiltStack(t, svc, fs, h, name, true)
		if _, err := svc.Start(ctx, name); err != nil {
			t.Fatal(err)
		}
		waitIdle(t, svc, name)
		r, err := svc.row(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		beforeGen[name] = r.Generation
		rev := "rev-" + name + "-2"
		fs.set(rev, `{"version":"1.0","name":"`+name+`","nixpkgs":"nixos-unstable","health":{"units":["`+name+`.service"]}}`)
		if _, err := svc.Fetch(ctx, name); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Approve(ctx, name, rev); err != nil {
			t.Fatal(err)
		}
	}

	// Simulate power.Service.sequence calling stacks.BeginShutdown() just as
	// beta finishes its health check, while jobs.Service is still running.
	base := svc.r
	var once sync.Once
	triggered := false
	wrapped := &ctxRunner{base: base}
	wrapped.setHook(func(hctx context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name == "systemctl" && slices.Contains(c.Args, "--machine=beta") && slices.Contains(c.Args, "is-active") {
			res, err := base.Run(hctx, c)
			once.Do(func() {
				triggered = true
				svc.BeginShutdown()
			})
			return true, res, err
		}
		return false, cmdrunner.Result{}, nil
	})
	svc.r = wrapped
	svc.host.Runner = wrapped

	res, err := svc.UpdateAllWithJob(ctx, []string{"alpha", "beta", "gamma"})
	if err != nil {
		t.Fatalf("UpdateAllWithJob: %v", err)
	}
	if res.JobId == nil {
		t.Fatalf("UpdateAllWithJob missing JobId: %+v", res)
	}

	got := waitForJobTerminal(t, j, *res.JobId)
	if !triggered {
		t.Fatal("expected BeginShutdown hook to fire during beta health check")
	}
	if got.State != jobs.StateInterrupted {
		t.Fatalf("job state = %s, want interrupted (err=%+v)", got.State, got.Error)
	}
	if got.Progress == nil || got.Progress.Current != 2 || got.Progress.Total == nil || *got.Progress.Total != 3 {
		t.Fatalf("job progress = %+v, want 2/3", got.Progress)
	}
	if got.Error == nil || !strings.Contains(got.Error.Message, "1 stack remaining") {
		t.Fatalf("job error = %+v, want message naming 1 stack remaining", got.Error)
	}
	if len(got.Items) != 3 {
		t.Fatalf("job items = %d, want 3", len(got.Items))
	}
	if got.Items[0].State != jobs.ItemCompleted || got.Items[1].State != jobs.ItemCompleted {
		t.Errorf("items[0..1] = %s, %s; want both completed", got.Items[0].State, got.Items[1].State)
	}
	if got.Items[2].State != jobs.ItemInterrupted {
		t.Errorf("items[2] (gamma) = %s, want interrupted", got.Items[2].State)
	}

	// Confirm the done count matches the stacks that actually updated and
	// that beta's stored op was cleared so the next boot does not resume it.
	alphaRow, _ := svc.row(ctx, "alpha")
	betaRow, _ := svc.row(ctx, "beta")
	gammaRow, _ := svc.row(ctx, "gamma")
	if alphaRow.Generation <= beforeGen["alpha"] || betaRow.Generation <= beforeGen["beta"] || gammaRow.Generation != beforeGen["gamma"] {
		t.Errorf("generations = alpha:%d (was %d) beta:%d (was %d) gamma:%d (was %d); want alpha & beta advanced, gamma unchanged",
			alphaRow.Generation, beforeGen["alpha"], betaRow.Generation, beforeGen["beta"], gammaRow.Generation, beforeGen["gamma"])
	}
	if betaRow.OpKind != "" {
		t.Errorf("beta op_kind = %q, want empty after clean completion during host shutdown", betaRow.OpKind)
	}
}

func TestBulkUpdateReconcileAfterHardRebootCountsFinishedAttempt(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, stop := newJobsRuntime(t)
	ctx := context.Background()

	addBuiltStack(t, svc, fs, h, "alpha", true)
	addBuiltStack(t, svc, fs, h, "beta", true)
	addBuiltStack(t, svc, fs, h, "gamma", true)
	stop()
	j.SetBootID("boot-old")

	now := time.Now()
	nowMS := now.UnixMilli()
	attemptID, err := svc.st.Queries().InsertStackUpdate(ctx, store.InsertStackUpdateParams{
		Stack:          "beta",
		Kind:           opUpdate,
		Rev:            "rev-2",
		FromGeneration: 1,
		Now:            nowMS,
	})
	if err != nil {
		t.Fatalf("InsertStackUpdate: %v", err)
	}
	if err := svc.st.Queries().FinishStackUpdate(ctx, store.FinishStackUpdateParams{
		Now:    nowMS,
		Result: resultHealthy,
		ID:     attemptID,
	}); err != nil {
		t.Fatalf("FinishStackUpdate: %v", err)
	}

	total := int64(3)
	created, err := j.Create(ctx, jobs.CreateRequest{
		Feature:                 "stacks",
		Action:                  JobActionBulkUpdate,
		Target:                  jobs.JobTarget{Kind: "stacks", ID: "alpha,beta,gamma", Label: "3 stacks"},
		Initiator:               jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		RequiredScope:           httpx.ScopeOperator,
		State:                   jobs.StateRunning,
		Step:                    string(StackStepHealth),
		Progress:                &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 1, Total: &total},
		ReconcilePolicy:         jobs.ReconcileInterrupt,
		CancellableWhileRunning: true,
		Retryable:               true,
		Payload:                 map[string]any{"stacks": []string{"alpha", "beta", "gamma"}},
		AllowedPayloadKeys:      []string{"stacks"},
		Items: []jobs.ItemSpec{
			{Key: "alpha", Label: "alpha", Position: 0, State: jobs.ItemSkipped, Step: "up_to_date", StartedAt: &now, FinishedAt: &now},
			{Key: "beta", Label: "beta", Position: 1, State: jobs.ItemRunning, Step: string(StackStepHealth), FeatureRecordKind: "stack_update", FeatureRecordID: strconv.FormatInt(attemptID, 10), StartedAt: &now},
			{Key: "gamma", Label: "gamma", Position: 2, State: jobs.ItemQueued, Step: "queued"},
		},
	})
	if err != nil {
		t.Fatalf("Create running bulk update job: %v", err)
	}

	j2 := jobstest.New(t, svc.st)
	j2.SetBootID("boot-new")
	j2.SetStackScopeChecker(svc.HasAPIScope)
	svc.useJobs(j2)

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
		t.Fatalf("reconciled state = %s, want interrupted", reconciled.State)
	}
	if reconciled.Progress == nil || reconciled.Progress.Current != 2 || reconciled.Progress.Total == nil || *reconciled.Progress.Total != 3 {
		t.Fatalf("reconciled progress = %+v, want 2/3", reconciled.Progress)
	}
	if reconciled.Error == nil || reconciled.Error.Message != "Interrupted by host reboot. 1 stack remaining." {
		t.Fatalf("reconciled error = %+v, want %q", reconciled.Error, "Interrupted by host reboot. 1 stack remaining.")
	}
	if reconciled.Items[0].State != jobs.ItemSkipped || reconciled.Items[1].State != jobs.ItemCompleted {
		t.Errorf("items[0..1] = %s, %s; want alpha skipped and beta completed", reconciled.Items[0].State, reconciled.Items[1].State)
	}
	if reconciled.Items[2].State != jobs.ItemInterrupted {
		t.Errorf("items[2] (gamma) = %s, want interrupted", reconciled.Items[2].State)
	}
}

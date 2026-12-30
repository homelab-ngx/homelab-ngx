package stacks

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/jobs/jobstest"
	"homelab-ngx.com/core/internal/store"
)

func newJobsRuntime(t *testing.T) (*Service, *jobs.Service, *fakeSource, *fakeHost, func()) {
	t.Helper()
	svc, fs, h := newRuntime(t)
	return svc, svc.jobs, fs, h, func() { jobstest.Stop(svc.jobs) }
}

type ctxRunner struct {
	base cmdrunner.Runner
	mu   sync.Mutex
	hook func(ctx context.Context, c cmdrunner.Cmd) (handled bool, res cmdrunner.Result, err error)
}

func (r *ctxRunner) Run(ctx context.Context, c cmdrunner.Cmd) (cmdrunner.Result, error) {
	r.mu.Lock()
	h := r.hook
	r.mu.Unlock()
	if h != nil {
		if ok, res, err := h(ctx, c); ok {
			return res, err
		}
	}
	return r.base.Run(ctx, c)
}

func (r *ctxRunner) setHook(fn func(ctx context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error)) {
	r.mu.Lock()
	r.hook = fn
	r.mu.Unlock()
}

func waitForJobTerminal(t *testing.T, j *jobs.Service, id int64) jobs.Job {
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
	t.Fatalf("job %d did not finish in time; state=%s step=%s wait=%+v", id, got.State, got.Step, got.Wait)
	return got
}

// updateJob returns the newest stack.update job once it has ended.
func updateJob(t *testing.T, svc *Service) jobs.Job {
	t.Helper()
	for _, j := range waitForJobCount(t, svc.jobs, 1) {
		if j.Action == JobActionUpdate {
			return waitForJobTerminal(t, svc.jobs, j.ID)
		}
	}
	t.Fatal("there is no update job")
	return jobs.Job{}
}

func waitForJobCount(t *testing.T, j *jobs.Service, want int) []jobs.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list, err := j.List(context.Background(), jobs.ListOptions{Limit: 50})
		if err != nil {
			t.Fatalf("list jobs: %v", err)
		}
		if len(list.Jobs) >= want {
			return list.Jobs
		}
		time.Sleep(10 * time.Millisecond)
	}
	list, _ := j.List(context.Background(), jobs.ListOptions{Limit: 50})
	t.Fatalf("expected at least %d jobs, got %d", want, len(list.Jobs))
	return nil
}

func TestJobsInstallUpdateRollbackAndRoutineExcluded(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	// 1. First Start (Generation == 0) creates a stack.install job with ScopeControl.
	st, err := svc.Start(ctx, "immich")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	list := waitForJobCount(t, j, 1)
	installJob := waitForJobTerminal(t, j, list[0].ID)
	if installJob.Action != JobActionInstall || installJob.State != jobs.StateCompleted {
		t.Fatalf("install job = %+v", installJob)
	}
	if installJob.Feature != "stacks" || installJob.Target.ID != "immich" {
		t.Errorf("install job feature/target = %q/%+v", installJob.Feature, installJob.Target)
	}
	if installJob.Links.FeatureRecordKind != "stack_update" || installJob.Links.FeatureRecordID == "" {
		t.Errorf("install job missing stack_update link: %+v", installJob.Links)
	}
	if st.Operation != nil && st.Operation.JobId != nil && *st.Operation.JobId != installJob.ID {
		t.Errorf("operation job id = %d, want %d", *st.Operation.JobId, installJob.ID)
	}

	// 2. Routine single-stack controls (Stop, subsequent Start, Restart, Fetch) stay out of Jobs.
	finished(t, svc, svc.Stop)
	finished(t, svc, svc.Start)
	finished(t, svc, svc.Restart)
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	afterRoutine, err := j.List(ctx, jobs.ListOptions{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(afterRoutine.Jobs) != 1 {
		t.Fatalf("routine controls created jobs: got %d, want 1 (%+v)", len(afterRoutine.Jobs), afterRoutine.Jobs)
	}

	// 3. Update creates stack.update job.
	if _, err := svc.Update(ctx, "immich"); err != nil {
		t.Fatalf("Update: %v", err)
	}
	list = waitForJobCount(t, j, 2)
	updateJob := waitForJobTerminal(t, j, list[0].ID)
	if updateJob.Action != JobActionUpdate || updateJob.State != jobs.StateCompleted {
		t.Fatalf("update job = %+v", updateJob)
	}
	if updateJob.Links.FeatureRecordKind != "stack_update" || updateJob.Links.FeatureRecordID == "" {
		t.Errorf("update job missing stack_update link: %+v", updateJob.Links)
	}
	if v := svc.operationView(ctx, "immich"); v == nil || v.Nix == nil || v.Nix.Client != "iets" || len(v.Nix.Fallbacks) != 0 {
		t.Errorf("update operation does not name its Nix client: %+v", v)
	}

	// 4. Unhealthy Update rolls back -> job ends in StateRolledBack.
	svc.healthTimeout = 0
	h.mu.Lock()
	h.unhealthy["/nix/store/ccccccc3-system"] = true
	h.mu.Unlock()
	release(t, svc, fs, "ccccccc3", immichManifest)
	if _, err := svc.Update(ctx, "immich"); err != nil {
		t.Fatalf("unhealthy Update: %v", err)
	}
	list = waitForJobCount(t, j, 3)
	rolledJob := waitForJobTerminal(t, j, list[0].ID)
	if rolledJob.Action != JobActionUpdate || rolledJob.State != jobs.StateRolledBack {
		t.Fatalf("unhealthy update job = %+v, want rolled_back", rolledJob)
	}

	// 5. Explicit Rollback creates stack.rollback job.
	if _, err := svc.Rollback(ctx, "immich", 1); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	list = waitForJobCount(t, j, 4)
	rbJob := waitForJobTerminal(t, j, list[0].ID)
	if rbJob.Action != JobActionRollback || rbJob.State != jobs.StateCompleted {
		t.Fatalf("rollback job = %+v", rbJob)
	}
	if rbJob.Links.FeatureRecordKind != "stack_update" || rbJob.Links.FeatureRecordID == "" {
		t.Errorf("rollback job missing stack_update link: %+v", rbJob.Links)
	}
}

func TestJobsQuietUpdateInitiatorSchedule(t *testing.T) {
	t.Parallel()
	svc, _, _, fv := newV13Runtime(t)
	ctx := context.Background()
	j := svc.jobs

	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "1.0")
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	atNight(t, svc)
	if _, err := svc.SetQuietUpdates(ctx, "immich", QuietOn); err != nil {
		t.Fatal(err)
	}

	done := svc.quietOnce(ctx)
	if len(done) != 1 || done[0] != "immich" {
		t.Fatalf("quietOnce = %v, want [immich]", done)
	}
	list := waitForJobCount(t, j, 1)
	autoJob := waitForJobTerminal(t, j, list[0].ID)
	if autoJob.Action != JobActionUpdate || autoJob.Initiator.Kind != jobs.InitiatorSchedule || autoJob.State != jobs.StateCompleted {
		t.Fatalf("quiet update job = %+v, want schedule/completed", autoJob)
	}
}

func TestJobsContentionAndParallelism(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	// Add a second stack so we can test parallel runs across different stacks.
	otherManifest := strings.ReplaceAll(immichManifest, `"immich"`, `"paperless"`)
	fs.set("ddddddd1", otherManifest)
	otherSrc := "github:homelab-ngx/stack-paperless"
	if _, err := svc.Add(ctx, otherSrc, ""); err != nil {
		t.Fatalf("Add paperless: %v", err)
	}
	if _, err := svc.Approve(ctx, "paperless", "ddddddd1"); err != nil {
		t.Fatalf("Approve paperless: %v", err)
	}

	immichBuildStarted := make(chan struct{})
	paperlessBuildStarted := make(chan struct{})
	releaseBuilds := make(chan struct{})
	var immichOnce, paperlessOnce sync.Once
	cr := &ctxRunner{base: h}
	svc.r = cr
	svc.host.Runner = cr
	cr.setHook(func(_ context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name != "iets" {
			return false, cmdrunner.Result{}, nil
		}
		rev := builtRev(c)
		switch rev {
		case "aaaaaaa1":
			immichOnce.Do(func() { close(immichBuildStarted) })
			<-releaseBuilds
		case "ddddddd1":
			paperlessOnce.Do(func() { close(paperlessBuildStarted) })
			<-releaseBuilds
		}
		res, err := ok("/nix/store/" + rev + "-system\n")
		return true, res, err
	})

	// Start both stacks: disjoint locks (stack:immich vs stack:paperless) run in parallel.
	if _, err := svc.Start(ctx, "immich"); err != nil {
		t.Fatalf("Start immich: %v", err)
	}
	if _, err := svc.Start(ctx, "paperless"); err != nil {
		t.Fatalf("Start paperless: %v", err)
	}
	select {
	case <-immichBuildStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("immich build did not start")
	}
	select {
	case <-paperlessBuildStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("paperless build did not start in parallel with immich")
	}

	// Queue an update on immich while immich's install is still running -> must wait on stack_busy.
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	if _, err := svc.Update(ctx, "immich"); err != nil {
		t.Fatalf("queued Update: %v", err)
	}
	var waiting jobs.Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := j.List(ctx, jobs.ListOptions{Feature: "stacks", Limit: 10})
		for _, item := range list.Jobs {
			if item.Action == JobActionUpdate && item.State == jobs.StateQueued && item.Wait != nil {
				waiting = item
				break
			}
		}
		if waiting.ID != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if waiting.ID == 0 || waiting.Wait == nil || waiting.Wait.Code != "stack_busy" {
		t.Fatalf("expected stack_busy wait for queued update, got %+v", waiting)
	}

	close(releaseBuilds)
	finishedUpdate := waitForJobTerminal(t, j, waiting.ID)
	if finishedUpdate.State != jobs.StateCompleted {
		t.Fatalf("queued update after release = %+v", finishedUpdate)
	}
	for _, job := range []jobs.Job{waiting, finishedUpdate} {
		if got := job.Links.LogUnit; got != EventLogID("immich") {
			t.Errorf("%s update log unit = %q, want immich.stack", job.State, got)
		}
	}
}

func TestJobsRetryLegacyStackLogLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := newRuntime(t)
	j := jobstest.New(t, svc.st)
	svc.useJobs(j)
	old, err := j.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    JobActionInstall,
		Target:    jobs.JobTarget{Kind: "stack", ID: "immich"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateFailed,
		Links:     jobs.JobLinks{LogUnit: "homelab-stack-immich.service"},
		Retryable: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	retry, err := j.Retry(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := retry.Links.LogUnit; got != EventLogID("immich") {
		t.Errorf("retry log unit = %q, want immich.stack", got)
	}
}

func TestJobsSafeCancelAndCommitBoundary(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	cr := &ctxRunner{base: h}
	svc.r = cr
	svc.host.Runner = cr

	// Install immich first.
	if _, err := svc.Start(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	list := waitForJobCount(t, j, 1)
	waitForJobTerminal(t, j, list[0].ID)

	// 1. Cancel during nix build (before profile commit) -> StateCanceled and op_kind cleared.
	buildStarted := make(chan struct{})
	var buildOnce sync.Once
	cr.setHook(func(runCtx context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name == "iets" && builtRev(c) == "bbbbbbb2" {
			buildOnce.Do(func() { close(buildStarted) })
			<-runCtx.Done()
			res := cmdrunner.Result{ExitCode: -1, Cancelled: true}
			return true, res, &cmdrunner.Error{Result: res, Err: runCtx.Err()}
		}
		return false, cmdrunner.Result{}, nil
	})
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	if _, err := svc.Update(ctx, "immich"); err != nil {
		t.Fatalf("Update: %v", err)
	}
	select {
	case <-buildStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("build did not start")
	}
	list = waitForJobCount(t, j, 2)
	cancelJobID := list[0].ID
	if _, err := j.Cancel(ctx, cancelJobID); err != nil {
		t.Fatalf("Cancel during build: %v", err)
	}
	canceled := waitForJobTerminal(t, j, cancelJobID)
	if canceled.State != jobs.StateCanceled {
		t.Fatalf("canceled job state = %s, want canceled", canceled.State)
	}
	if a := attempts(t, svc)[0]; a.Result != "failed" || a.Reason != canceled.Error.Message || a.FinishedAt == nil {
		t.Errorf("attempt of the canceled job = %+v", a)
	}
	row, err := svc.row(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if row.OpKind != "" {
		t.Errorf("op_kind after user cancel = %q, want empty", row.OpKind)
	}

	// 2. Once setProfile begins (beforeCommit calls SetCancellable(false)), Cancel is refused.
	commitStarted := make(chan struct{})
	releaseCommit := make(chan struct{})
	var commitOnce sync.Once
	cr.setHook(func(runCtx context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name == "nix-env" && len(c.Args) > 2 && c.Args[2] == "--set" {
			commitOnce.Do(func() { close(commitStarted) })
			<-releaseCommit
		}
		return false, cmdrunner.Result{}, nil
	})
	retried, err := j.Retry(ctx, cancelJobID)
	if err != nil {
		t.Fatalf("Retry canceled update: %v", err)
	}
	if retried.RetryOf == nil || *retried.RetryOf != cancelJobID {
		t.Fatalf("retried job missing retry_of=%d: %+v", cancelJobID, retried)
	}
	select {
	case <-commitStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("profile commit did not start")
	}
	if _, err := j.Cancel(ctx, retried.ID); !errors.Is(err, jobs.ErrNotCancellable) {
		t.Fatalf("Cancel during commit = %v, want ErrNotCancellable", err)
	}
	close(releaseCommit)
	doneJob := waitForJobTerminal(t, j, retried.ID)
	if doneJob.State != jobs.StateCompleted {
		t.Fatalf("retried job state = %s, want completed", doneJob.State)
	}
}

func TestJobsAuthorizationWithLiveStackGrant(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	// Add a helper stack with a live "control" API grant and a viewer stack with "read".
	ctrlManifest := `{"version":"1.1","name":"helper","nixpkgs":"nixos-unstable","grants":{"api":["control"]}}`
	fs.set("eeeeeee1", ctrlManifest)
	if _, err := svc.Add(ctx, "github:homelab-ngx/stack-helper", ""); err != nil {
		t.Fatalf("Add helper: %v", err)
	}
	if _, err := svc.Approve(ctx, "helper", "eeeeeee1"); err != nil {
		t.Fatalf("Approve helper: %v", err)
	}
	if ok, err := svc.HasAPIScope(ctx, "helper", httpx.ScopeControl); err != nil || !ok {
		t.Fatalf("expected helper stack to have live control grant: ok=%v err=%v", ok, err)
	}
	readManifest := `{"version":"1.1","name":"viewer","nixpkgs":"nixos-unstable","grants":{"api":["read"]}}`
	fs.set("fffffff1", readManifest)
	if _, err := svc.Add(ctx, "github:homelab-ngx/stack-viewer", ""); err != nil {
		t.Fatalf("Add viewer: %v", err)
	}
	if _, err := svc.Approve(ctx, "viewer", "fffffff1"); err != nil {
		t.Fatalf("Approve viewer: %v", err)
	}

	// Intercept nix via ctxRunner so we can toggle build failure cleanly.
	cr := &ctxRunner{base: h}
	svc.r = cr
	svc.host.Runner = cr
	var failNix sync.Mutex
	shouldFailNix := true
	cr.setHook(func(_ context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name != "iets" {
			return false, cmdrunner.Result{}, nil
		}
		failNix.Lock()
		f := shouldFailNix
		failNix.Unlock()
		if f {
			res, err := fail(1, "boom")
			return true, res, err
		}
		return false, cmdrunner.Result{}, nil
	})
	if _, err := svc.Start(ctx, "immich"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	list := waitForJobCount(t, j, 1)
	failedInstall := waitForJobTerminal(t, j, list[0].ID)
	if failedInstall.State != jobs.StateFailed {
		t.Fatalf("install state = %s, want failed", failedInstall.State)
	}

	// Restore nix so retries succeed.
	failNix.Lock()
	shouldFailNix = false
	failNix.Unlock()

	// 1. Read-only stack caller cannot retry stack.install (requires ScopeControl).
	readCtx := httpx.WithCallerStack(ctx, "viewer")
	if _, err := j.Retry(readCtx, failedInstall.ID); !errors.Is(err, jobs.ErrForbidden) {
		t.Fatalf("read caller retry stack.install = %v, want ErrForbidden", err)
	}

	// 2. Stack caller with live control grant CAN retry stack.install.
	ctrlCtx := httpx.WithCallerStack(ctx, "helper")
	retried, err := j.Retry(ctrlCtx, failedInstall.ID)
	if err != nil {
		t.Fatalf("control stack caller retry stack.install: %v", err)
	}
	doneInstall := waitForJobTerminal(t, j, retried.ID)
	if doneInstall.State != jobs.StateCompleted {
		t.Fatalf("retried install = %+v", doneInstall)
	}

	// 3. Trigger a failed update (ScopeOperator) and verify stack caller with control grant is denied.
	failNix.Lock()
	shouldFailNix = true
	failNix.Unlock()
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	if _, err := svc.Update(ctx, "immich"); err != nil {
		t.Fatalf("Update: %v", err)
	}
	list = waitForJobCount(t, j, 3)
	failedUpdate := waitForJobTerminal(t, j, list[0].ID)
	if failedUpdate.Action != JobActionUpdate || failedUpdate.State != jobs.StateFailed {
		t.Fatalf("failed update = %+v", failedUpdate)
	}
	if _, err := j.Retry(ctrlCtx, failedUpdate.ID); !errors.Is(err, jobs.ErrForbidden) {
		t.Fatalf("control stack caller retry stack.update = %v, want ErrForbidden", err)
	}

	// 4. Revoke helper's control grant (approve manifest without API grant) -> previously allowed stack.install retry is now denied.
	fs.set("eeeeeee2", `{"version":"1.1","name":"helper","nixpkgs":"nixos-unstable"}`)
	if _, err := svc.Fetch(ctx, "helper"); err != nil {
		t.Fatalf("Fetch helper: %v", err)
	}
	if _, err := svc.Approve(ctx, "helper", "eeeeeee2"); err != nil {
		t.Fatalf("Approve helper without api grant: %v", err)
	}
	if _, err := j.Retry(ctrlCtx, failedInstall.ID); !errors.Is(err, jobs.ErrForbidden) {
		t.Fatalf("revoked stack caller retry stack.install = %v, want ErrForbidden", err)
	}
}

func TestJobsDaemonRestartAndRebootRecovery(t *testing.T) {
	t.Parallel()

	t.Run("daemon restart mid-build marks interrupted", func(t *testing.T) {
		t.Parallel()
		svc, fs, _ := newRuntime(t)
		ctx := context.Background()
		j1 := jobstest.New(t, svc.st)
		j1.SetBootID("boot-1")
		svc.useJobs(j1)

		// Install gen 1 first.
		ctx1, cancel1 := context.WithCancel(ctx)
		done1 := make(chan struct{})
		go func() { defer close(done1); _ = j1.Run(ctx1) }()
		if _, err := svc.Start(ctx, "immich"); err != nil {
			t.Fatal(err)
		}
		list := waitForJobCount(t, j1, 1)
		waitForJobTerminal(t, j1, list[0].ID)
		cancel1()
		<-done1

		// Simulate an interrupted build persisted before crash (same boot_id).
		release(t, svc, fs, "bbbbbbb2", immichManifest)
		if err := svc.recordOp(ctx, "immich", opUpdate, &store.StackGeneration{ID: 1, Rev: "aaaaaaa1", Manifest: immichManifest, System: "/nix/store/aaaaaaa1-system"}); err != nil {
			t.Fatal(err)
		}
		attID, err := svc.st.Queries().InsertStackUpdate(ctx, store.InsertStackUpdateParams{
			Stack: "immich", Kind: opUpdate, Rev: "bbbbbbb2",
			FromGeneration: 1, Now: time.Now().UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "stacks", Action: JobActionUpdate,
			Target:          jobs.JobTarget{Kind: "stack", ID: "immich", Label: "immich"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "stack_update", FeatureRecordID: strconv.FormatInt(attID, 10)},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       true,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Daemon restarts: StartWanted marks the unfinished build interrupted, then Jobs reconciles.
		j2 := jobstest.New(t, svc.st)
		j2.SetBootID("boot-1")
		j2.RequireFeatureReady("stacks")
		svc.SetRecoveryReady(func() { j2.MarkFeatureReady("stacks") })
		svc.useJobs(j2)

		svc.StartWanted(ctx)
		ctx2, cancel2 := context.WithCancel(ctx)
		done2 := make(chan struct{})
		go func() { defer close(done2); _ = j2.Run(ctx2) }()
		defer func() { cancel2(); <-done2 }()

		got := waitForJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateInterrupted {
			t.Fatalf("after restart mid-build state = %s, want interrupted", got.State)
		}
		if a := attempts(t, svc)[0]; a.Result != "interrupted" || a.Reason != got.Error.Message || a.FinishedAt == nil {
			t.Errorf("attempt = %+v, job error %+v", a, got.Error)
		}
	})

	t.Run("daemon restart mid-activation finishes with StartWanted", func(t *testing.T) {
		t.Parallel()
		svc, fs, h := newRuntime(t)
		ctx := context.Background()
		j1 := jobstest.New(t, svc.st)
		j1.SetBootID("boot-1")
		svc.useJobs(j1)

		// Install gen 1 first.
		ctx1, cancel1 := context.WithCancel(ctx)
		done1 := make(chan struct{})
		go func() { defer close(done1); _ = j1.Run(ctx1) }()
		if _, err := svc.Start(ctx, "immich"); err != nil {
			t.Fatal(err)
		}
		list := waitForJobCount(t, j1, 1)
		waitForJobTerminal(t, j1, list[0].ID)
		cancel1()
		<-done1

		// Simulate daemon dying AFTER nix-env --set moved profile to gen 2, before health check finished.
		release(t, svc, fs, "bbbbbbb2", immichManifest)
		h.mu.Lock()
		h.gens = append(h.gens, "/nix/store/bbbbbbb2-system")
		h.current = 2
		h.running = true
		h.mu.Unlock()
		if err := svc.recordOp(ctx, "immich", opUpdate, &store.StackGeneration{ID: 1, Rev: "aaaaaaa1", Manifest: immichManifest, System: "/nix/store/aaaaaaa1-system"}); err != nil {
			t.Fatal(err)
		}
		if err := svc.st.Queries().SetStackOpStep(ctx, store.SetStackOpStepParams{
			Name: "immich", Step: stepActivating,
		}); err != nil {
			t.Fatal(err)
		}
		if err := svc.st.Queries().UpsertStackGeneration(ctx, store.UpsertStackGenerationParams{
			Stack: "immich", ID: 2, Rev: "bbbbbbb2", Manifest: immichManifest, System: "/nix/store/bbbbbbb2-system", Now: time.Now().UnixMilli(),
		}); err != nil {
			t.Fatal(err)
		}
		if err := svc.st.Queries().SetStackGeneration(ctx, store.SetStackGenerationParams{
			Name: "immich", Generation: 2,
		}); err != nil {
			t.Fatal(err)
		}
		attID, err := svc.st.Queries().InsertStackUpdate(ctx, store.InsertStackUpdateParams{
			Stack: "immich", Kind: opUpdate, Rev: "bbbbbbb2",
			FromGeneration: 1, Now: time.Now().UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "stacks", Action: JobActionUpdate,
			Target:          jobs.JobTarget{Kind: "stack", ID: "immich", Label: "immich"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "stack_update", FeatureRecordID: strconv.FormatInt(attID, 10)},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       true,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Restart: StartWanted resumes health check on gen 2 and succeeds; Jobs finishes the job as completed.
		j2 := jobstest.New(t, svc.st)
		j2.SetBootID("boot-1")
		j2.RequireFeatureReady("stacks")
		svc.SetRecoveryReady(func() { j2.MarkFeatureReady("stacks") })
		svc.useJobs(j2)

		svc.StartWanted(ctx)
		ctx2, cancel2 := context.WithCancel(ctx)
		done2 := make(chan struct{})
		go func() { defer close(done2); _ = j2.Run(ctx2) }()
		defer func() { cancel2(); <-done2 }()

		got := waitForJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateCompleted {
			t.Fatalf("after restart mid-activation state = %s, want completed", got.State)
		}
	})

	t.Run("host reboot marks interrupted against feature record", func(t *testing.T) {
		t.Parallel()
		svc, _, _ := newRuntime(t)
		ctx := context.Background()
		j1 := jobstest.New(t, svc.st)
		j1.SetBootID("boot-old")
		svc.useJobs(j1)

		attID, err := svc.st.Queries().InsertStackUpdate(ctx, store.InsertStackUpdateParams{
			Stack: "immich", Kind: opUpdate, Rev: "bbbbbbb2",
			FromGeneration: 1, Now: time.Now().UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "stacks", Action: JobActionUpdate,
			Target:          jobs.JobTarget{Kind: "stack", ID: "immich", Label: "immich"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "stack_update", FeatureRecordID: strconv.FormatInt(attID, 10)},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       true,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Host boots into a new boot ID.
		j2 := jobstest.New(t, svc.st)
		j2.SetBootID("boot-new")
		svc.useJobs(j2)

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-done }()

		got := waitForJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateInterrupted {
			t.Fatalf("after reboot state = %s, want interrupted", got.State)
		}
		if a := attempts(t, svc)[0]; a.Result != "interrupted" || a.Reason != got.Error.Message || a.FinishedAt == nil {
			t.Errorf("attempt = %+v, job error %+v", a, got.Error)
		}
	})
}

func TestJobsDisconnectKeepsAcceptedWorkRunning(t *testing.T) {
	t.Parallel()
	svc, j, _, h, _ := newJobsRuntime(t)

	releaseBuild := make(chan struct{})
	cr := &ctxRunner{base: h}
	svc.r = cr
	svc.host.Runner = cr
	cr.setHook(func(_ context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name == "iets" {
			<-releaseBuild
		}
		return false, cmdrunner.Result{}, nil
	})

	reqCtx, cancelReq := context.WithCancel(context.Background())
	if _, err := svc.Start(reqCtx, "immich"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Disconnect caller immediately after request is accepted.
	cancelReq()
	close(releaseBuild)

	list := waitForJobCount(t, j, 1)
	got := waitForJobTerminal(t, j, list[0].ID)
	if got.State != jobs.StateCompleted {
		t.Fatalf("job after caller disconnect = %+v, want completed", got)
	}
}

// The job is the record of an update: while its end cannot be stored, the
// stack's operation and the update history have no end either, and all three
// get the same one.
func TestAnUpdateEndsWithItsJob(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newRuntime(t)
	ctx := context.Background()
	finished(t, svc, svc.Start)

	db := rawDB(t, svc)
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER no_end BEFORE UPDATE OF result ON stack_updates
		BEGIN SELECT RAISE(ABORT, 'no end'); END`); err != nil {
		t.Fatal(err)
	}
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	if _, err := svc.Update(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	for {
		svc.mu.Lock()
		o := svc.ops["immich"]
		done := o.kind == opUpdate && !o.finished.IsZero()
		svc.mu.Unlock()
		if done {
			break
		}
		time.Sleep(time.Millisecond)
	}
	// Long enough for the queue to try.
	time.Sleep(50 * time.Millisecond)
	v := svc.operationView(ctx, "immich")
	j, err := svc.jobs.Get(ctx, *v.JobId)
	if err != nil {
		t.Fatal(err)
	}
	if a := attempts(t, svc)[0]; v.FinishedAt != nil || j.State != jobs.StateRunning || a.Result != "running" || a.FinishedAt != nil {
		t.Errorf("before the end is stored: operation = %+v, job = %s, attempt = %+v", v, j.State, a)
	}

	if _, err := db.ExecContext(ctx, `DROP TRIGGER no_end`); err != nil {
		t.Fatal(err)
	}
	j = waitForJobTerminal(t, svc.jobs, j.ID)
	v = svc.operationView(ctx, "immich")
	a := attempts(t, svc)[0]
	if j.State != jobs.StateCompleted || a.Result != "healthy" || v.Error != "" {
		t.Errorf("job = %+v, attempt = %+v, operation = %+v", j, a, v)
	}
	if v.FinishedAt == nil || !v.FinishedAt.Equal(*j.FinishedAt) || a.FinishedAt == nil || !a.FinishedAt.Equal(*j.FinishedAt) || !v.StartedAt.Equal(*j.StartedAt) {
		t.Errorf("job ended %v, attempt %v, operation %v", j.FinishedAt, a.FinishedAt, v.FinishedAt)
	}
}

// Removing old generations after an update can take minutes. The outcome is
// stored before that, so a daemon that stops meanwhile does not lose it. The
// stack is not free, and its operation not over, until the removal is done.
func TestAnUpdatesOutcomeIsStoredBeforeOldGenerationsGo(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	svc.healthTimeout = 0
	finished(t, svc, svc.Start)

	removing, remove := make(chan struct{}), make(chan struct{})
	cr := &ctxRunner{base: h}
	svc.r, svc.host.Runner = cr, cr
	var once sync.Once
	cr.setHook(func(_ context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name == "nix-env" && slices.Contains(c.Args, "--delete-generations") {
			once.Do(func() { close(removing) })
			<-remove
		}
		return false, cmdrunner.Result{}, nil
	})
	h.unhealthy["/nix/store/bbbbbbb2-system"] = true
	release(t, svc, fs, "bbbbbbb2", strings.Replace(immichManifest, `"port": 2283, "max_body": "50GB"`, `"port": 3001`, 1))
	s, err := svc.Update(context.Background(), "immich")
	if err != nil {
		t.Fatal(err)
	}
	<-removing
	j := updateJob(t, svc)
	a, err := svc.UpdateAttempt(context.Background(), attempts(t, svc)[0].Id)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != jobs.StateRolledBack || a.Result != "rolled_back" || a.Reason != j.Error.Message || !strings.Contains(a.Log, "error: ") {
		t.Errorf("job = %+v, attempt = %+v", j, a)
	}
	if s, err = svc.Get(context.Background(), "immich"); err != nil || s.Operation.FinishedAt != nil || s.Operation.Error != "" {
		t.Errorf("operation = %+v, %v, want it unfinished", s.Operation, err)
	}
	// Whoever waited for the job may stop the stack: that waits its turn.
	stopped := make(chan error, 1)
	go func() {
		_, err := svc.Stop(context.Background(), "immich")
		stopped <- err
	}()
	select {
	case err := <-stopped:
		t.Errorf("the stop did not wait: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(remove)
	if err := <-stopped; err != nil {
		t.Errorf("stop after the job = %v", err)
	}
	if s = waitIdle(t, svc, "immich"); s.Operation.Kind != "stop" || s.Running {
		t.Errorf("running = %v, operation = %+v", s.Running, s.Operation)
	}
}

// A daemon from before the job and the attempt ended together can have ended
// only the attempt.
func TestAJobTakesTheOutcomeAnOlderDaemonStored(t *testing.T) {
	t.Parallel()
	svc, _ := newService(t)
	ctx := context.Background()
	for _, c := range []struct {
		result string
		state  jobs.JobState
	}{
		{"healthy", jobs.StateCompleted}, {"rolled_back", jobs.StateRolledBack},
		{"build_failed", jobs.StateFailed}, {"failed", jobs.StateFailed}, {"running", jobs.StateInterrupted},
	} {
		id, err := svc.st.Queries().InsertStackUpdate(ctx, store.InsertStackUpdateParams{Stack: "immich", Kind: opUpdate, Now: 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.st.Queries().FinishStackUpdate(ctx, store.FinishStackUpdateParams{ID: id, Now: 2, Result: c.result, Reason: "why"}); err != nil {
			t.Fatal(err)
		}
		d := svc.reconcileStackJob(ctx, jobs.Job{Links: jobs.JobLinks{FeatureRecordKind: attemptRecord, FeatureRecordID: strconv.FormatInt(id, 10)}}, "immich", false)
		if d.Action != jobs.ReconcileActionFinish || d.Result.State != c.state {
			t.Errorf("%s: %+v", c.result, d)
		}
	}
}

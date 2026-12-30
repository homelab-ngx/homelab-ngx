package drafts

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/jobs/jobstest"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/store/storetest"
)

func newDraftJobsService(t *testing.T) (*Service, *jobs.Service, func()) {
	t.Helper()
	st, _ := storetest.Open(t)
	fs := &fakeStacks{}
	j := jobstest.New(t, st)
	s := New(filepath.Join(t.TempDir(), "drafts"), parseRunner{t: t}, st, j, fs, stacks.GPU{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.build = func(_ context.Context, b stacks.FileBuild) (string, error) {
		b.OnLine("building draft…")
		return "/nix/store/draft-system", nil
	}
	jobstest.Run(t, j)
	stop := func() { jobstest.Stop(j) }
	return s, j, stop
}

func waitDraftJobTerminal(t *testing.T, j *jobs.Service, id int64) jobs.Job {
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
	t.Fatalf("job %d did not finish: %+v", id, got)
	return got
}

func TestDraftBuildJobsLifecycleCancelRetryAndRestart(t *testing.T) {
	t.Parallel()
	s, j, stop := newDraftJobsService(t)
	ctx := context.Background()

	// Create and check a draft — neither creates a job.
	if _, err := s.Create(ctx, "site"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Check(ctx, "site", nil); err != nil {
		t.Fatal(err)
	}
	list, err := j.List(ctx, jobs.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Jobs) != 0 {
		t.Fatalf("create/check created jobs: %+v", list.Jobs)
	}

	// 1. Successful draft.build job.
	d, err := s.Build(ctx, "site")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if d.Build == nil || d.Build.JobId == nil {
		t.Fatalf("Build missing JobId: %+v", d.Build)
	}
	job1 := waitDraftJobTerminal(t, j, *d.Build.JobId)
	if job1.Action != JobActionBuild || job1.Target.ID != "site" || job1.State != jobs.StateCompleted {
		t.Fatalf("build job = %+v", job1)
	}

	// 2. Cancel an in-flight draft build -> StateCanceled, then Retry -> StateCompleted.
	started := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	blockBuild := true
	s.build = func(runCtx context.Context, b stacks.FileBuild) (string, error) {
		mu.Lock()
		block := blockBuild
		mu.Unlock()
		if block {
			once.Do(func() { close(started) })
			<-runCtx.Done()
			return "", runCtx.Err()
		}
		b.OnLine("rebuilding draft…")
		return "/nix/store/draft-system-2", nil
	}

	d2, err := s.Build(ctx, "site")
	if err != nil {
		t.Fatalf("second Build: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("draft build did not start")
	}
	if _, err := j.Cancel(ctx, *d2.Build.JobId); err != nil {
		t.Fatalf("Cancel draft build: %v", err)
	}
	job2 := waitDraftJobTerminal(t, j, *d2.Build.JobId)
	if job2.State != jobs.StateCanceled {
		t.Fatalf("canceled draft build state = %s, want canceled", job2.State)
	}

	// Unblock build and retry -> succeeds.
	mu.Lock()
	blockBuild = false
	mu.Unlock()
	retried, err := j.Retry(ctx, job2.ID)
	if err != nil {
		t.Fatalf("Retry draft build: %v", err)
	}
	job3 := waitDraftJobTerminal(t, j, retried.ID)
	if job3.State != jobs.StateCompleted {
		t.Fatalf("retried draft build = %+v", job3)
	}

	// 3. Daemon restart with a lingering running draft.build marks both job and draft build interrupted.
	stop()
	rec, err := j.Create(ctx, jobs.CreateRequest{
		Feature: "drafts", Action: JobActionBuild,
		Target:          jobs.JobTarget{Kind: "draft", ID: "site", Label: "site"},
		Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:           jobs.StateRunning,
		ReconcilePolicy: jobs.ReconcileInterrupt,
		Retryable:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.storeBuild(ctx, "site", DraftBuild{Result: BuildRunning, JobId: &rec.ID})

	j2 := jobs.New(s.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.useJobs(j2)
	ctx2, cancel2 := context.WithCancel(ctx)
	done2 := make(chan struct{})
	go func() { defer close(done2); _ = j2.Run(ctx2) }()
	defer func() { cancel2(); <-done2 }()

	reconciled := waitDraftJobTerminal(t, j2, rec.ID)
	if reconciled.State != jobs.StateInterrupted {
		t.Fatalf("reconciled draft build state = %s, want interrupted", reconciled.State)
	}
	gotDraft, err := s.Get(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	if gotDraft.Build == nil || gotDraft.Build.Result != BuildInterrupted {
		t.Fatalf("draft build result after restart = %+v, want %s", gotDraft.Build, BuildInterrupted)
	}
}

func TestQueuedBuildReturnsItsOwnJob(t *testing.T) {
	t.Parallel()
	s, j, stop := newDraftJobsService(t)
	ctx := context.Background()
	if _, err := s.Create(ctx, "site"); err != nil {
		t.Fatal(err)
	}
	first, err := s.Build(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	if first.Build == nil || first.Build.JobId == nil {
		t.Fatalf("first build missing job: %+v", first.Build)
	}
	previous := waitDraftJobTerminal(t, j, *first.Build.JobId)
	// Keep the next job queued past Build's brief wait for a worker.
	stop()
	next, err := s.Build(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	if next.Build == nil || next.Build.JobId == nil || *next.Build.JobId == previous.ID ||
		next.Build.Result != BuildRunning || next.Build.System != "" || next.Build.FinishedAt != nil {
		t.Fatalf("queued build returned %+v after job %d", next.Build, previous.ID)
	}
	current, err := s.Get(ctx, "site")
	if err != nil || current.Build == nil || current.Build.JobId == nil || *current.Build.JobId != *next.Build.JobId {
		t.Fatalf("get queued build: %+v, %v", current.Build, err)
	}
	canceled, err := j.Cancel(ctx, *next.Build.JobId)
	if err != nil || canceled.State != jobs.StateCanceled {
		t.Fatalf("cancel queued job: %+v, %v", canceled, err)
	}
	last, err := s.Get(ctx, "site")
	if err != nil || last.Build == nil || last.Build.JobId == nil || *last.Build.JobId != previous.ID || last.Build.Result != BuildBuilt {
		t.Fatalf("last build after cancellation: %+v, %v", last.Build, err)
	}
}

package audit

import (
	"context"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/config"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store/storetest"
)

func newAuditJobsService(t *testing.T, model *fakeModel) (*Service, *jobs.Service, func()) {
	t.Helper()
	st, _ := storetest.Open(t)
	src := Sources{
		Facts: func(context.Context) (config.Security, config.CloudflareTunnel, string) {
			return config.Security{}, config.CloudflareTunnel{}, "example.test"
		},
		Stacks: fakeStacks{},
	}
	svc := New(st, fakeAssistant{p: model}, src, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.wait = func(context.Context, time.Duration) error { return nil }

	j := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.SetBootID("boot-1")
	svc.UseJobs(j)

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
	return svc, j, stop
}

func waitAuditJobTerminal(t *testing.T, j *jobs.Service, id int64) jobs.Job {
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

func TestJobsSecurityAuditLifecyclePartialCancelAndRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("full audit completes with chunk progress and feature link", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{}
		svc, j, _ := newAuditJobsService(t, m)

		a, err := svc.Start(ctx)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if a.JobId == nil {
			t.Fatalf("Start missing JobId: %+v", a)
		}
		got := waitAuditJobTerminal(t, j, *a.JobId)
		if got.Action != JobActionRun || got.State != jobs.StateCompleted || got.OutcomeCode != string(ResultDone) {
			t.Fatalf("audit job = %+v", got)
		}
		if got.Links.FeatureRecordKind != "security_audit" || got.Links.FeatureRecordID != strconv.FormatInt(a.ID, 10) {
			t.Errorf("audit job link = %+v, want security_audit/%d", got.Links, a.ID)
		}
		if got.Progress == nil || got.Progress.Kind != jobs.ProgressItems || got.Progress.Current != 6 {
			t.Errorf("audit progress = %+v, want 6/6 items", got.Progress)
		}
	})

	t.Run("partial audit maps to partially_completed", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{answers: map[Area]string{AreaAccess: "not valid report xml"}}
		svc, j, _ := newAuditJobsService(t, m)

		a, err := svc.Start(ctx)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		got := waitAuditJobTerminal(t, j, *a.JobId)
		if got.State != jobs.StatePartiallyCompleted || got.OutcomeCode != string(ResultPartial) {
			t.Fatalf("partial audit job = %+v, want partially_completed", got)
		}
	})

	t.Run("cancel running audit stops cleanly and retry completes", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{block: true}
		svc, j, _ := newAuditJobsService(t, m)

		a, err := svc.Start(ctx)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		// Wait until model is asked for the first chunk.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if len(m.askedAreas()) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		// Duplicate Start while running returns conflict.
		if _, err := svc.Start(ctx); err == nil {
			t.Fatalf("expected conflict on duplicate Start while audit is running")
		}

		if _, err := j.Cancel(ctx, *a.JobId); err != nil {
			t.Fatalf("Cancel audit: %v", err)
		}
		canceled := waitAuditJobTerminal(t, j, *a.JobId)
		if canceled.State != jobs.StateCanceled {
			t.Fatalf("canceled audit state = %s, want canceled", canceled.State)
		}
		// Ensure audit row is closed (not left running for Resume).
		rec, err := svc.Get(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Result == ResultRunning {
			t.Fatalf("canceled audit row still running: %+v", rec)
		}

		// Unblock model and retry -> creates a new linked audit attempt that completes.
		m.mu.Lock()
		m.block = false
		m.mu.Unlock()
		retried, err := j.Retry(ctx, canceled.ID)
		if err != nil {
			t.Fatalf("Retry canceled audit: %v", err)
		}
		done := waitAuditJobTerminal(t, j, retried.ID)
		if done.State != jobs.StateCompleted {
			t.Fatalf("retried audit = %+v, want completed", done)
		}
	})
}

func TestJobsSecurityAuditDaemonRestartAdoptionAndReboot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("daemon restart adopts resumed audit chunks without duplicate audit", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		src := Sources{
			Facts: func(context.Context) (config.Security, config.CloudflareTunnel, string) {
				return config.Security{}, config.CloudflareTunnel{}, "example.test"
			},
			Stacks: fakeStacks{},
		}
		m1 := &fakeModel{block: true}
		svc1 := New(st, fakeAssistant{p: m1}, src, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc1.wait = func(context.Context, time.Duration) error { return nil }
		auditID, err := svc1.create(ctx, "audit-model")
		if err != nil {
			t.Fatal(err)
		}
		// Mark first two chunks already done before the restart.
		svc1.finishChunk(ctx, auditID, AreaExposure, ChunkDone, []Finding{}, []string{}, "", "audit-model", nil, "")
		svc1.finishChunk(ctx, auditID, AreaAccess, ChunkDone, []Finding{}, []string{}, "", "audit-model", nil, "")

		j1 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j1.SetBootID("boot-1")
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "audit", Action: JobActionRun,
			Target:          jobs.JobTarget{Kind: "audit", ID: "security", Label: "Security audit"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "security_audit", FeatureRecordID: strconv.FormatInt(auditID, 10)},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       true,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Restart daemon: audit.Resume runs before MarkFeatureReady("audit"), then Jobs adopts without creating a second audit.
		m2 := &fakeModel{}
		svc2 := New(st, fakeAssistant{p: m2}, src, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc2.wait = func(context.Context, time.Duration) error { return nil }
		j2 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j2.SetBootID("boot-1")
		j2.RequireFeatureReady("audit")
		svc2.UseJobs(j2)

		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		svc2.Resume(runCtx)
		j2.MarkFeatureReady("audit")

		doneJ := make(chan struct{})
		go func() { defer close(doneJ); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-doneJ }()

		got := waitAuditJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateCompleted {
			t.Fatalf("adopted audit job state = %s, want completed (%+v)", got.State, got)
		}
		// Only the 4 remaining chunks (stacks, secrets, updates, summary) should have been asked.
		asked := m2.askedAreas()
		if len(asked) != 4 || asked[0] != AreaStacks || asked[3] != areaSummary {
			t.Fatalf("resumed audit asked = %v, want [stacks secrets updates summary]", asked)
		}
		audits, err := svc2.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(audits) != 1 {
			t.Fatalf("expected 1 audit record (no duplicate), got %d", len(audits))
		}
	})

	t.Run("unresumed audit after reboot is marked interrupted", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.Open(t)
		src := Sources{
			Facts: func(context.Context) (config.Security, config.CloudflareTunnel, string) {
				return config.Security{}, config.CloudflareTunnel{}, "example.test"
			},
			Stacks: fakeStacks{},
		}
		svc := New(st, fakeAssistant{p: &fakeModel{}}, src, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		auditID, err := svc.create(ctx, "audit-model")
		if err != nil {
			t.Fatal(err)
		}
		j1 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j1.SetBootID("boot-old")
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "audit", Action: JobActionRun,
			Target:          jobs.JobTarget{Kind: "audit", ID: "security", Label: "Security audit"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "security_audit", FeatureRecordID: strconv.FormatInt(auditID, 10)},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       true,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Reboot without Resume running that audit: Jobs marks it interrupted.
		j2 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j2.SetBootID("boot-new")
		svc.UseJobs(j2)

		runCtx, cancel := context.WithCancel(ctx)
		doneJ := make(chan struct{})
		go func() { defer close(doneJ); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-doneJ }()

		got := waitAuditJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateInterrupted {
			t.Fatalf("unresumed audit after reboot state = %s, want interrupted", got.State)
		}
		if !got.CanRetry {
			t.Errorf("interrupted audit should be retryable")
		}
	})
}

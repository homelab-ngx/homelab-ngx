package backups

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/store"
)

func newJobsHarness(t *testing.T) (*harness, *jobs.Service, func()) {
	t.Helper()
	h := newHarness(t)
	j := jobs.New(h.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.SetBootID("boot-1")
	h.svc.UseJobs(j)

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
	return h, j, stop
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func waitBackupJobTerminal(t *testing.T, j *jobs.Service, id int64) jobs.Job {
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
	t.Fatalf("job %d did not finish: state=%s step=%s wait=%+v err=%+v", id, got.State, got.Step, got.Wait, got.Error)
	return got
}

func TestJobsBackupRunPreviewCheckSecretScrubAndRoutineExcluded(t *testing.T) {
	t.Parallel()
	h, j, _ := newJobsHarness(t)
	ctx := context.Background()

	srcDir := filepath.Join(h.dir, "photos")
	mustMkdir(t, srcDir)
	d := h.dest(s3Input("offsite"))
	rd := h.dest(resticInput("repo", filepath.Join(h.dir, "restic-repo"), resticPass))
	b, err := h.svc.Create(ctx, BackupInput{
		Name: "Photos", Schedule: "0 4 * * *", DestinationIds: []int64{d.Id},
		Sources: []SourceInput{{Kind: SourcePath, Path: srcDir}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Routine destination test stays out of Jobs.
	h.setState(func(spec *runfile.Spec) *runfile.State {
		now := h.clock()
		return &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: runfile.ResultSuccess,
			Items:  []runfile.Item{{Kind: runfile.ItemDestination, Destination: "offsite", Result: runfile.ResultSuccess, Bytes: 4096, Files: 12}},
		}
	})
	if _, err := h.svc.TestDestination(ctx, d.Id); err != nil {
		t.Fatalf("TestDestination: %v", err)
	}
	list, err := j.List(ctx, jobs.ListOptions{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Jobs) != 0 {
		t.Fatalf("TestDestination created jobs: %+v", list.Jobs)
	}

	// 2. Manual backup.run creates a job linked to backup_run with bytes progress.
	_, runJobID, err := h.svc.TriggerWithJob(ctx, b.Id, TriggerManual)
	if err != nil {
		t.Fatalf("TriggerWithJob: %v", err)
	}
	if runJobID == nil {
		t.Fatal("TriggerWithJob returned nil jobID")
	}
	runJob := waitBackupJobTerminal(t, j, *runJobID)
	if runJob.Action != JobActionRun || runJob.State != jobs.StateCompleted {
		t.Fatalf("backup.run job = %+v", runJob)
	}
	if runJob.Links.FeatureRecordKind != "backup_run" || runJob.Links.FeatureRecordID == "" {
		t.Errorf("backup.run missing backup_run link: %+v", runJob.Links)
	}

	// 3. backup.preview creates a job.
	if err := h.svc.Preview(ctx, b.Id); err != nil {
		t.Fatalf("Preview: %v", err)
	}
	var previewJobID int64
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ls, _ := j.List(ctx, jobs.ListOptions{Feature: "backups", Limit: 20})
		for _, item := range ls.Jobs {
			if item.Action == JobActionPreview {
				previewJobID = item.ID
				break
			}
		}
		if previewJobID != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if previewJobID == 0 {
		t.Fatal("Preview did not create a backup.preview job")
	}
	prevJob := waitBackupJobTerminal(t, j, previewJobID)
	if prevJob.State != jobs.StateCompleted {
		t.Fatalf("backup.preview job = %+v", prevJob)
	}

	// 4. backup.check creates a job linked to backup_check.
	h.setState(func(spec *runfile.Spec) *runfile.State {
		return checkState(spec, runfile.ResultSuccess, "")
	})
	chk, err := h.svc.CheckDestination(ctx, rd.Id)
	if err != nil {
		t.Fatalf("CheckDestination: %v", err)
	}
	if chk.JobId == nil {
		t.Fatalf("CheckDestination missing JobId: %+v", chk)
	}
	chkJob := waitBackupJobTerminal(t, j, *chk.JobId)
	if chkJob.Action != JobActionCheck || chkJob.State != jobs.StateCompleted {
		t.Fatalf("backup.check job = %+v", chkJob)
	}
	if chkJob.Links.FeatureRecordKind != "backup_destination_check" || chkJob.Links.FeatureRecordID == "" {
		t.Errorf("backup.check missing backup_destination_check link: %+v", chkJob.Links)
	}

	// 5. Secret scrubbing: a failure error containing S3 secret must be redacted in Jobs.
	h.setState(func(spec *runfile.Spec) *runfile.State {
		now := h.clock()
		return &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: runfile.ResultFailure,
			Error:  "upload failed using secret " + s3Secret + " on bucket",
		}
	})
	_, failedJobID, err := h.svc.TriggerWithJob(ctx, b.Id, TriggerManual)
	if err != nil {
		t.Fatalf("TriggerWithJob failing: %v", err)
	}
	failedJob := waitBackupJobTerminal(t, j, *failedJobID)
	if failedJob.State != jobs.StateFailed || failedJob.Error == nil {
		t.Fatalf("failed backup job = %+v", failedJob)
	}
	if strings.Contains(failedJob.Error.Message, s3Secret) {
		t.Fatalf("secret leaked into persisted job error: %q", failedJob.Error.Message)
	}
}

func TestJobsDestinationContentionAndParallelism(t *testing.T) {
	t.Parallel()
	h, j, _ := newJobsHarness(t)
	ctx := context.Background()

	dirA := filepath.Join(h.dir, "a")
	dirB := filepath.Join(h.dir, "b")
	mustMkdir(t, dirA)
	mustMkdir(t, dirB)
	d1 := h.dest(s3Input("dest-one"))
	d2 := h.dest(s3Input("dest-two"))
	b1, err := h.svc.Create(ctx, BackupInput{Name: "One", Schedule: "0 4 * * *", DestinationIds: []int64{d1.Id}, Sources: []SourceInput{{Kind: SourcePath, Path: dirA}}})
	if err != nil {
		t.Fatal(err)
	}
	b2, err := h.svc.Create(ctx, BackupInput{Name: "Two", Schedule: "0 4 * * *", DestinationIds: []int64{d2.Id}, Sources: []SourceInput{{Kind: SourcePath, Path: dirB}}})
	if err != nil {
		t.Fatal(err)
	}
	b1Shared, err := h.svc.Create(ctx, BackupInput{Name: "One-B", Schedule: "0 4 * * *", DestinationIds: []int64{d1.Id}, Sources: []SourceInput{{Kind: SourcePath, Path: dirB}}})
	if err != nil {
		t.Fatal(err)
	}

	started1 := make(chan struct{})
	started2 := make(chan struct{})
	release := make(chan struct{})
	var once1, once2 sync.Once

	h.setState(func(spec *runfile.Spec) *runfile.State {
		if spec.Backup == "One" {
			once1.Do(func() { close(started1) })
			<-release
		}
		if spec.Backup == "Two" {
			once2.Do(func() { close(started2) })
			<-release
		}
		now := h.clock()
		return &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: runfile.ResultSuccess,
		}
	})

	// Launch b1 (dest-one) and b2 (dest-two): disjoint destinations must run in parallel.
	_, s1JobID, err := h.svc.TriggerWithJob(ctx, b1.Id, TriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	_, s2JobID, err := h.svc.TriggerWithJob(ctx, b2.Id, TriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started1:
	case <-time.After(5 * time.Second):
		t.Fatal("b1 did not start")
	}
	select {
	case <-started2:
	case <-time.After(5 * time.Second):
		t.Fatal("b2 did not start in parallel on disjoint destination")
	}

	// Launch b1Shared (also dest-one): must queue with backup_destination_busy wait.
	_, s3JobID, err := h.svc.TriggerWithJob(ctx, b1Shared.Id, TriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	var waiting jobs.Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err := j.Get(ctx, *s3JobID)
		if err == nil && got.State == jobs.StateQueued && got.Wait != nil {
			waiting = got
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if waiting.Wait == nil || waiting.Wait.Code != "backup_destination_busy" {
		t.Fatalf("expected backup_destination_busy wait, got %+v", waiting)
	}

	close(release)
	if got := waitBackupJobTerminal(t, j, *s1JobID); got.State != jobs.StateCompleted {
		t.Fatalf("b1 = %+v", got)
	}
	if got := waitBackupJobTerminal(t, j, *s2JobID); got.State != jobs.StateCompleted {
		t.Fatalf("b2 = %+v", got)
	}
	if got := waitBackupJobTerminal(t, j, *s3JobID); got.State != jobs.StateCompleted {
		t.Fatalf("b1Shared = %+v", got)
	}
}

func TestJobsBackupRestartAdoptionAndReboot(t *testing.T) {
	t.Parallel()

	t.Run("same-boot restart adopts surviving backup runner without duplicate launch", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		ctx := context.Background()
		srcDir := filepath.Join(h.dir, "photos")
		mustMkdir(t, srcDir)
		d := h.dest(s3Input("offsite"))
		b, err := h.svc.Create(ctx, BackupInput{Name: "Photos", Schedule: "0 4 * * *", DestinationIds: []int64{d.Id}, Sources: []SourceInput{{Kind: SourcePath, Path: srcDir}}})
		if err != nil {
			t.Fatal(err)
		}

		// Seed an in-flight backup_run row + state file as if a runner survived a daemon restart.
		now := h.clock()
		bID := b.Id
		runID, err := h.st.Queries().InsertBackupRun(ctx, store.InsertBackupRunParams{
			BackupID: &bID, BackupName: b.Name, Trigger: TriggerManual, StartedAt: now.UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
		statePath := h.svc.statePath(runID)
		mustMkdir(t, filepath.Dir(statePath))
		writeState := func(res string, finished *time.Time) {
			itemRes := res
			if itemRes == "" {
				itemRes = runfile.ResultRunning
			}
			st := &runfile.State{
				Version: runfile.Version, RunID: runID, StartedAt: now, UpdatedAt: now, FinishedAt: finished,
				Result: res,
				Items:  []runfile.Item{{Kind: runfile.ItemDestination, DestinationID: d.Id, Destination: "offsite", Result: itemRes, Bytes: 2048, Files: 4}},
			}
			raw, err := json.Marshal(st)
			if err != nil {
				t.Fatal(err)
			}
			tmp := statePath + ".tmp"
			if err := os.WriteFile(tmp, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, statePath); err != nil {
				t.Fatal(err)
			}
		}
		writeState("", nil)
		h.setActive(true)

		// Persist a running backup.run job linked to that backup_run under boot-1.
		j1 := jobs.New(h.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j1.SetBootID("boot-1")
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "backups", Action: JobActionRun,
			Target:          jobs.JobTarget{Kind: "backup", ID: strconv.FormatInt(b.Id, 10), Label: b.Name},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "backup_run", FeatureRecordID: strconv.FormatInt(runID, 10)},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       true,
			Payload:         map[string]any{"backup_id": b.Id},
		})
		if err != nil {
			t.Fatal(err)
		}

		// Daemon restarts on the same boot: adoptRunning runs first, gates Jobs, then Jobs adopts without launching a second unit.
		j2 := jobs.New(h.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j2.SetBootID("boot-1")
		j2.RequireFeatureReady("backups", "restore")
		h.svc.SetRecoveryReady(func() { j2.MarkFeatureReady("backups", "restore") })
		h.svc.UseJobs(j2)

		runCtx, cancel := context.WithCancel(ctx)
		go h.svc.Run(runCtx)
		doneJ := make(chan struct{})
		go func() { defer close(doneJ); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-doneJ }()

		// Complete the surviving runner shortly after restart.
		time.Sleep(80 * time.Millisecond)
		fin := now.Add(time.Second)
		writeState(runfile.ResultSuccess, &fin)
		h.setActive(false)

		got := waitBackupJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateCompleted {
			t.Fatalf("adopted backup.run job state = %s, want completed (%+v)", got.State, got)
		}
		if h.launchCount() != 0 {
			t.Fatalf("expected 0 duplicate systemd-run launches during adoption, got %d", h.launchCount())
		}
	})

	t.Run("host reboot marks backup.run interrupted without replay", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		ctx := context.Background()
		srcDir := filepath.Join(h.dir, "photos")
		mustMkdir(t, srcDir)
		d := h.dest(s3Input("offsite"))
		b, err := h.svc.Create(ctx, BackupInput{Name: "Photos", Schedule: "0 4 * * *", DestinationIds: []int64{d.Id}, Sources: []SourceInput{{Kind: SourcePath, Path: srcDir}}})
		if err != nil {
			t.Fatal(err)
		}

		j1 := jobs.New(h.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j1.SetBootID("boot-old")
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "backups", Action: JobActionRun,
			Target:          jobs.JobTarget{Kind: "backup", ID: strconv.FormatInt(b.Id, 10), Label: b.Name},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       true,
			Payload:         map[string]any{"backup_id": b.Id},
		})
		if err != nil {
			t.Fatal(err)
		}

		j2 := jobs.New(h.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j2.SetBootID("boot-new")
		h.svc.UseJobs(j2)
		runCtx, cancel := context.WithCancel(ctx)
		doneJ := make(chan struct{})
		go func() { defer close(doneJ); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-doneJ }()

		got := waitBackupJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateInterrupted {
			t.Fatalf("after reboot state = %s, want interrupted", got.State)
		}
		if h.launchCount() != 0 {
			t.Fatalf("expected 0 launches after reboot, got %d", h.launchCount())
		}
	})
}

func TestJobsRestorePartialCancelAndNoReplayOnRestartOrReboot(t *testing.T) {
	t.Parallel()

	t.Run("partial multi-stack restore keeps per-stack items and requires manual review", func(t *testing.T) {
		t.Parallel()
		h, j, _ := newJobsHarness(t)
		ctx := context.Background()
		h.stacks.stateRoot = filepath.Join(h.dir, "appdata", "stacks")
		h.stacks.installErr = map[string]error{"immich": errors.New("install hook failed")}
		d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))
		pgTarget := filepath.Join(h.dir, "pg-new")
		imTarget := filepath.Join(h.dir, "im-new")

		pgSnap := makeTestStackJSON(t, StackSnapshot{
			Format: 1, Stack: "pgcheck", Source: "git+file:///src/pg", URL: "git+file:///src/pg",
			Commit: "0123456789abcdef0123456789abcdef01234567", Manifest: json.RawMessage(`{"version":"1.4","name":"pgcheck"}`), CoreVersion: "0.7.10",
			Folders: []StackSnapshotFolder{{Key: "PGDATA", Label: "PG", HostPath: pgTarget, Kind: FolderKindPathVariable, Variable: "PGDATA", SnapshotPath: "/stack/PGDATA"}},
		})
		imSnap := makeTestStackJSON(t, StackSnapshot{
			Format: 1, Stack: "immich", Source: "git+file:///src/im", URL: "git+file:///src/im",
			Commit: "0123456789abcdef0123456789abcdef01234567", Manifest: json.RawMessage(`{"version":"1.4","name":"immich"}`), CoreVersion: "0.7.10",
			Folders: []StackSnapshotFolder{{Key: "MEDIA", Label: "Media", HostPath: imTarget, Kind: FolderKindPathVariable, Variable: "MEDIA", SnapshotPath: "/stack/MEDIA"}},
		})

		h.setState(func(spec *runfile.Spec) *runfile.State {
			now := h.clock()
			if spec.RestorePlan != nil {
				return &runfile.State{
					Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
					Result: runfile.ResultSuccess,
					RestorePlan: &runfile.RestorePlanResult{
						ServerID: "srv-old",
						Stacks: []runfile.RestorePlanStack{
							{Stack: "pgcheck", SnapshotID: "snap-pg", ShortID: "snap-pg", TakenAt: now, StackJSON: pgSnap},
							{Stack: "immich", SnapshotID: "snap-im", ShortID: "snap-im", TakenAt: now, StackJSON: imSnap},
						},
					},
				}
			}
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: runfile.ResultSuccess,
				Items:  []runfile.Item{{Kind: runfile.ItemFolder, Destination: "repo", Result: runfile.ResultSuccess, Files: 2, Bytes: 512}},
			}
		})

		// PlanRestore stays out of Jobs.
		if _, err := h.svc.PlanRestore(ctx, d.Id, RestorePlanInput{ServerId: "srv-old", AllStacks: true}); err != nil {
			t.Fatalf("PlanRestore: %v", err)
		}
		if ls, _ := j.List(ctx, jobs.ListOptions{Limit: 10}); len(ls.Jobs) != 0 {
			t.Fatalf("PlanRestore created jobs: %+v", ls.Jobs)
		}

		op, err := h.svc.StartRestore(ctx, d.Id, RestoreStartInput{
			ServerId: "srv-old",
			Stacks: []RestoreStackRequest{
				{Stack: "pgcheck", SnapshotId: "snap-pg", Folders: []RestoreFolderOverride{{Key: "PGDATA", Target: pgTarget}}},
				{Stack: "immich", SnapshotId: "snap-im", Folders: []RestoreFolderOverride{{Key: "MEDIA", Target: imTarget}}},
			},
		})
		if err != nil {
			t.Fatalf("StartRestore: %v", err)
		}
		if op.JobId == nil {
			t.Fatalf("StartRestore missing JobId: %+v", op)
		}
		got := waitBackupJobTerminal(t, j, *op.JobId)
		if got.Action != JobActionRestoreStacks || got.State != jobs.StatePartiallyCompleted {
			t.Fatalf("partial restore job = %+v, want partially_completed", got)
		}
		if got.CanRetry {
			t.Errorf("restore job must not be auto-retryable (CanRetry=%v)", got.CanRetry)
		}
		if _, err := j.Retry(ctx, got.ID); !errors.Is(err, jobs.ErrNotRetryable) {
			t.Errorf("Retry on restore = %v, want ErrNotRetryable", err)
		}
		states := map[string]jobs.JobItemState{}
		for _, it := range got.Items {
			states[it.Key] = it.State
		}
		if states["pgcheck"] != jobs.ItemCompleted || states["immich"] != jobs.ItemFailed {
			t.Fatalf("per-stack restore item states = %+v, want pgcheck=completed immich=failed", states)
		}
	})

	t.Run("daemon restart and host reboot never replay restore and keep per-stack results", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			newBoot  string
			wantText string
		}{
			{name: "daemon_restart", newBoot: "boot-1", wantText: "daemon restart"},
			{name: "host_reboot", newBoot: "boot-2", wantText: "host reboot"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)
				ctx := context.Background()
				d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))

				// Seed a running restore job with 1 stack already completed and 1 stack still running.
				j1 := jobs.New(h.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
				j1.SetBootID("boot-1")
				rec, err := j1.Create(ctx, jobs.CreateRequest{
					Feature: "restore", Action: JobActionRestoreStacks,
					Target:          jobs.JobTarget{Kind: "restore", ID: strconv.FormatInt(d.Id, 10), Label: "2 stacks"},
					Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
					State:           jobs.StateRunning,
					Links:           jobs.JobLinks{FeatureRecordKind: "backup_restore", FeatureRecordID: "1"},
					ReconcilePolicy: jobs.ReconcileInterrupt,
					Retryable:       false,
					Items: []jobs.ItemSpec{
						{Key: "pgcheck", Label: "pgcheck", Position: 0, State: jobs.ItemCompleted},
						{Key: "immich", Label: "immich", Position: 1, State: jobs.ItemRunning},
					},
				})
				if err != nil {
					t.Fatal(err)
				}

				// Restart/reboot daemon.
				j2 := jobs.New(h.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
				j2.SetBootID(tc.newBoot)
				h.svc.UseJobs(j2)

				runCtx, cancel := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() { defer close(done); _ = j2.Run(runCtx) }()
				defer func() { cancel(); <-done }()

				got := waitBackupJobTerminal(t, j2, rec.ID)
				if got.State != jobs.StateInterrupted {
					t.Fatalf("%s restore state = %s, want interrupted", tc.name, got.State)
				}
				if got.CanRetry {
					t.Errorf("%s restore must require manual review (CanRetry=true)", tc.name)
				}
				if _, err := j2.Retry(ctx, got.ID); !errors.Is(err, jobs.ErrNotRetryable) {
					t.Errorf("%s Retry = %v, want ErrNotRetryable", tc.name, err)
				}
				if h.launchCount() != 0 {
					t.Fatalf("%s replayed restore runner (%d launches)!", tc.name, h.launchCount())
				}
				// Per-stack results preserved: pgcheck stays completed, immich is interrupted.
				states := map[string]jobs.JobItemState{}
				for _, it := range got.Items {
					states[it.Key] = it.State
				}
				if states["pgcheck"] != jobs.ItemCompleted || states["immich"] != jobs.ItemInterrupted {
					t.Fatalf("%s per-stack items = %+v, want pgcheck=completed immich=interrupted", tc.name, states)
				}
			})
		}
	})

	t.Run("settings restore completes via Jobs and is non-retryable", func(t *testing.T) {
		t.Parallel()
		h, j, _ := newJobsHarness(t)
		ctx := context.Background()
		rec := &settingsRecorder{}
		h.svc.SetSettingsTargets(rec.targets())

		d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))
		raw, err := EncodeServerSnapshot(oldServerSnapshot())
		if err != nil {
			t.Fatal(err)
		}
		serveServerSnapshot(h, raw)

		res, err := h.svc.RestoreServerSettings(ctx, d.Id, ServerSettingsRestoreRequest{
			Snapshot: "cccc3333",
			Sections: []BrowseServerSectionKind{BrowseSectionSSHKeys},
		})
		if err != nil {
			t.Fatalf("RestoreServerSettings: %v", err)
		}
		if len(res.Sections) == 0 {
			t.Fatalf("expected restored sections, got %+v", res)
		}
		ls, err := j.List(ctx, jobs.ListOptions{Feature: "restore", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(ls.Jobs) != 1 || ls.Jobs[0].Action != JobActionRestoreSettings {
			t.Fatalf("settings restore jobs = %+v", ls.Jobs)
		}
		got := waitBackupJobTerminal(t, j, ls.Jobs[0].ID)
		if got.State != jobs.StateCompleted {
			t.Fatalf("settings restore job = %+v, want completed", got)
		}
		if got.CanRetry {
			t.Errorf("settings restore must not be auto-retryable")
		}
	})

	t.Run("cancel refused atomically once installed restore commit starts", func(t *testing.T) {
		t.Parallel()
		h, j, _ := newJobsHarness(t)
		ctx := context.Background()
		h.stacks.stateRoot = filepath.Join(h.dir, "appdata", "stacks")
		h.stacks.installed = map[string]bool{"immich": true}
		h.stacks.installedInfo = map[string]stackbackup.InstalledRestoreInfo{
			"immich": {
				Installed:       true,
				StateDir:        filepath.Join(h.dir, "appdata", "stacks", "immich"),
				Autostart:       true,
				Running:         true,
				InstalledCommit: "0123456789abcdef0123456789abcdef01234567",
				PathValues:      map[string]string{"MEDIA": filepath.Join(h.dir, "im-live")},
			},
		}
		h.stacks.instStagingDir = filepath.Join(h.dir, "staging")
		mustMkdir(t, h.stacks.instStagingDir)
		commitBlock := make(chan struct{})
		h.stacks.instCommitBlock = commitBlock

		d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))
		imSnap := makeTestStackJSON(t, StackSnapshot{
			Format: 1, Stack: "immich", Source: "git+file:///src/im", URL: "git+file:///src/im",
			Commit: "0123456789abcdef0123456789abcdef01234567", Manifest: json.RawMessage(`{"version":"1.4","name":"immich"}`), CoreVersion: "0.7.10",
			Folders: []StackSnapshotFolder{{Key: "MEDIA", Label: "Media", HostPath: filepath.Join(h.dir, "im-live"), Kind: FolderKindPathVariable, Variable: "MEDIA", SnapshotPath: "/stack/MEDIA"}},
		})
		h.setState(func(spec *runfile.Spec) *runfile.State {
			now := h.clock()
			if spec.RestorePlan != nil {
				return &runfile.State{
					Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
					Result: runfile.ResultSuccess,
					RestorePlan: &runfile.RestorePlanResult{
						ServerID: "srv-old",
						Stacks:   []runfile.RestorePlanStack{{Stack: "immich", SnapshotID: "snap-im", ShortID: "snap-im", TakenAt: now, StackJSON: imSnap}},
					},
				}
			}
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: runfile.ResultSuccess,
				Items:  []runfile.Item{{Kind: runfile.ItemFolder, Destination: "repo", Result: runfile.ResultSuccess, Files: 1, Bytes: 64}},
			}
		})

		op, err := h.svc.StartRestore(ctx, d.Id, RestoreStartInput{
			ServerId: "srv-old",
			Stacks:   []RestoreStackRequest{{Stack: "immich", SnapshotId: "snap-im"}},
		})
		if err != nil {
			t.Fatalf("StartRestore overwrite: %v", err)
		}
		// Wait until commit phase flips CanCancel to false.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := j.Get(ctx, *op.JobId)
			if cur.State == jobs.StateRunning && !cur.CanCancel {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := j.Cancel(ctx, *op.JobId); !errors.Is(err, jobs.ErrNotCancellable) {
			t.Fatalf("Cancel during restore commit = %v, want ErrNotCancellable", err)
		}
		close(commitBlock)
		done := waitBackupJobTerminal(t, j, *op.JobId)
		if done.State != jobs.StateCompleted {
			t.Fatalf("overwrite restore after commit = %+v, want completed", done)
		}
	})
}

func TestJobsCancelQueuedRestoreClearsPendingState(t *testing.T) {
	t.Parallel()

	holdDestination := func(t *testing.T, j *jobs.Service, destID int64) func() {
		t.Helper()
		started := make(chan struct{})
		release := make(chan struct{})
		j.RegisterAction("test.hold_dest", jobs.ActionHandler{
			Feature: "test",
			Locks: func(context.Context, jobs.EnqueueRequest) ([]jobs.Lock, error) {
				return []jobs.Lock{{Key: "backup-destination:" + strconv.FormatInt(destID, 10)}}, nil
			},
			Run: func(ctx context.Context, _ *jobs.RunContext) jobs.RunResult {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
				return jobs.RunResult{State: jobs.StateCompleted}
			},
		})
		blocker, err := j.Enqueue(context.Background(), jobs.EnqueueRequest{
			Feature: "test",
			Action:  "test.hold_dest",
			Target:  jobs.JobTarget{Kind: "destination", ID: strconv.FormatInt(destID, 10)},
		})
		if err != nil {
			t.Fatalf("enqueue blocker: %v", err)
		}
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("blocker job did not start")
		}
		var once sync.Once
		cleanup := func() {
			once.Do(func() {
				close(release)
				waitBackupJobTerminal(t, j, blocker.ID)
			})
		}
		t.Cleanup(cleanup)
		return cleanup
	}

	t.Run("queued restore.stacks canceled via Jobs clears activeRestore and unblocks follow-ups", func(t *testing.T) {
		t.Parallel()
		h, j, _ := newJobsHarness(t)
		ctx := context.Background()
		h.stacks.stateRoot = filepath.Join(h.dir, "appdata", "stacks")

		d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))
		pgSnap := makeTestStackJSON(t, StackSnapshot{
			Format: 1, Stack: "pgcheck", Source: "git+file:///src/pg", URL: "git+file:///src/pg",
			Commit: "0123456789abcdef0123456789abcdef01234567", Manifest: json.RawMessage(`{"version":"1.4","name":"pgcheck"}`), CoreVersion: "0.7.10",
			Folders: []StackSnapshotFolder{{Key: "DATA", Label: "Data", HostPath: filepath.Join(h.dir, "pg-live"), Kind: FolderKindPathVariable, Variable: "DATA", SnapshotPath: "/stack/DATA"}},
		})
		h.setState(func(spec *runfile.Spec) *runfile.State {
			now := h.clock()
			if spec.RestorePlan != nil {
				return &runfile.State{
					Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
					Result: runfile.ResultSuccess,
					RestorePlan: &runfile.RestorePlanResult{
						ServerID: "srv-old",
						Stacks:   []runfile.RestorePlanStack{{Stack: "pgcheck", SnapshotID: "snap-pg", ShortID: "snap-pg", TakenAt: now, StackJSON: pgSnap}},
					},
				}
			}
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: runfile.ResultSuccess,
				Items:  []runfile.Item{{Kind: runfile.ItemFolder, Destination: "repo", Result: runfile.ResultSuccess, Files: 1, Bytes: 64}},
			}
		})

		release := holdDestination(t, j, d.Id)

		op, err := h.svc.StartRestore(ctx, d.Id, RestoreStartInput{
			ServerId: "srv-old",
			Stacks:   []RestoreStackRequest{{Stack: "pgcheck", SnapshotId: "snap-pg"}},
		})
		if err != nil {
			t.Fatalf("StartRestore: %v", err)
		}
		if op.JobId == nil {
			t.Fatalf("StartRestore missing JobId: %+v", op)
		}

		if _, err := j.Cancel(ctx, *op.JobId); err != nil {
			t.Fatalf("j.Cancel queued restore: %v", err)
		}
		gotJob := waitBackupJobTerminal(t, j, *op.JobId)
		if gotJob.State != jobs.StateCanceled {
			t.Fatalf("restore job state = %s, want canceled", gotJob.State)
		}

		// Wait for the restore op's done channel to close.
		h.svc.mu.Lock()
		opDone := h.svc.restores[op.Id].done
		h.svc.mu.Unlock()
		select {
		case <-opDone:
		case <-time.After(5 * time.Second):
			t.Fatal("queued restore op.done was not closed after Jobs cancel")
		}

		view, err := h.svc.GetRestore(ctx, op.Id)
		if err != nil {
			t.Fatalf("GetRestore: %v", err)
		}
		if view.Result != RestoreResultCancelled || view.FinishedAt == nil {
			t.Fatalf("restore view = %+v, want cancelled with FinishedAt", view)
		}
		if len(view.Stacks) != 1 || view.Stacks[0].Result != RestoreItemCancelled {
			t.Fatalf("restore stack items = %+v, want cancelled", view.Stacks)
		}

		h.svc.mu.Lock()
		active := h.svc.activeRestore
		pendingCount := len(h.svc.pendingRestores)
		h.svc.mu.Unlock()
		if active != 0 || pendingCount != 0 {
			t.Fatalf("after cancel: activeRestore=%d pendingRestores=%d, want 0 and 0", active, pendingCount)
		}
		if err := h.svc.CheckSubvolumeDelete(ctx, "/pool/subvol"); err != nil {
			t.Fatalf("CheckSubvolumeDelete still blocked: %v", err)
		}
		if busy := h.svc.Busy(ctx); len(busy) != 0 {
			t.Fatalf("Busy() = %v, want empty", busy)
		}

		// Releasing the blocker allows a subsequent restore to run to completion.
		release()
		op2, err := h.svc.StartRestore(ctx, d.Id, RestoreStartInput{
			ServerId: "srv-old",
			Stacks:   []RestoreStackRequest{{Stack: "pgcheck", SnapshotId: "snap-pg"}},
		})
		if err != nil {
			t.Fatalf("second StartRestore after cancel: %v", err)
		}
		got2 := waitBackupJobTerminal(t, j, *op2.JobId)
		if got2.State != jobs.StateCompleted {
			t.Fatalf("second restore job = %+v, want completed", got2)
		}
	})

	t.Run("queued restore.settings canceled via Jobs unblocks caller and clears pendingSettings", func(t *testing.T) {
		t.Parallel()
		h, j, _ := newJobsHarness(t)
		ctx := context.Background()
		rec := &settingsRecorder{}
		h.svc.SetSettingsTargets(rec.targets())

		d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))
		raw, err := EncodeServerSnapshot(oldServerSnapshot())
		if err != nil {
			t.Fatal(err)
		}
		serveServerSnapshot(h, raw)

		release := holdDestination(t, j, d.Id)
		defer release()

		type settingsCallResult struct {
			res ServerSettingsRestore
			err error
		}
		callDone := make(chan settingsCallResult, 1)
		go func() {
			res, err := h.svc.RestoreServerSettings(ctx, d.Id, ServerSettingsRestoreRequest{
				Snapshot: "cccc3333",
				Sections: []BrowseServerSectionKind{BrowseSectionSSHKeys},
			})
			callDone <- settingsCallResult{res: res, err: err}
		}()

		var settingsJobID int64
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ls, err := j.List(ctx, jobs.ListOptions{Feature: "restore", Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			for _, jb := range ls.Jobs {
				if jb.Action == JobActionRestoreSettings {
					settingsJobID = jb.ID
					break
				}
			}
			if settingsJobID != 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if settingsJobID == 0 {
			t.Fatal("restore.settings job did not appear in queue")
		}

		if _, err := j.Cancel(ctx, settingsJobID); err != nil {
			t.Fatalf("j.Cancel queued restore.settings: %v", err)
		}
		gotJob := waitBackupJobTerminal(t, j, settingsJobID)
		if gotJob.State != jobs.StateCanceled {
			t.Fatalf("settings restore job state = %s, want canceled", gotJob.State)
		}

		select {
		case out := <-callDone:
			if !errors.Is(out.err, context.Canceled) {
				t.Fatalf("RestoreServerSettings err = %v, want context.Canceled", out.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("RestoreServerSettings stayed blocked after queued job was canceled")
		}

		h.svc.mu.Lock()
		pendingCount := len(h.svc.pendingSettings)
		h.svc.mu.Unlock()
		if pendingCount != 0 {
			t.Fatalf("pendingSettings = %d, want 0", pendingCount)
		}
	})
}

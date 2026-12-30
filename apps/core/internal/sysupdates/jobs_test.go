package sysupdates

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/jobs/jobstest"
	"homelab-ngx.com/core/internal/store/storetest"
)

// clock is a time a test moves while a job reads it.
type clock struct{ t atomic.Pointer[time.Time] }

func newClock(t time.Time) *clock { c := &clock{}; c.set(t); return c }

func (c *clock) get() time.Time  { return *c.t.Load() }
func (c *clock) set(t time.Time) { c.t.Store(&t) }

// newQueue is a running queue on a store of its own.
func newQueue(t *testing.T) *jobs.Service {
	t.Helper()
	st, _ := storetest.Open(t)
	return jobstest.Start(t, st)
}

func newSysupdatesJobsModule(t *testing.T, f *cmdrunnertest.Fake) (*Module, *jobs.Service, func()) {
	t.Helper()
	st, _ := storetest.Open(t)
	dir := t.TempDir()
	j := jobstest.New(t, st)
	j.SetBootID("boot-1")
	m := New(f, dir, j)
	m.SetImage(true)
	m.SetDeploy(DeployConfig{Source: "github:homelab-ngx/homelab-ngx", Socket: "/run/homelab.sock", Exe: "/usr/bin/homelab-daemon"})
	m.deployPollEvery = 5 * time.Millisecond

	jobstest.Run(t, j)
	stop := func() { jobstest.Stop(j) }
	return m, j, stop
}

func waitSysupdateJobTerminal(t *testing.T, j *jobs.Service, id int64) jobs.Job {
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

func deployFilePath(m *Module) string {
	return filepath.Join(m.dir, deployFile)
}

func readDeploysFile(path string) []CoreDeploy {
	var cur []CoreDeploy
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &cur)
	}
	return cur
}

func writeDeployRecord(t *testing.T, path string, rec CoreDeploy) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var cur []CoreDeploy
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &cur)
	}
	replaced := false
	for i := range cur {
		if cur[i].Id == rec.Id {
			cur[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		cur = append(cur, rec)
	}
	raw, err := json.Marshal(cur)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "core-deploys-*.tmp")
	if err != nil {
		t.Errorf("create temp deploy record: %v", err)
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		t.Errorf("write temp deploy record: %v", err)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		t.Errorf("close temp deploy record: %v", err)
		return
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		t.Errorf("chmod temp deploy record: %v", err)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		t.Errorf("rename temp deploy record: %v", err)
		return
	}
}

func readDeployIDFromArgs(args []string) int64 {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--id" || args[i] == "-id" {
			id, _ := strconv.ParseInt(args[i+1], 10, 64)
			return id
		}
	}
	return 0
}

func TestJobsSeparateImageAndExtensionAndContention(t *testing.T) {
	imageHost(t, "0.7.0")
	touch(t, filepath.Join(imageESPs[0], "homelab_0.7.0.efi"), filepath.Join(coreExtDir, "homelab-core_0.7.0.raw"))
	useCore(t, "0.7.0")

	var mu sync.Mutex
	unitActive := false
	var holdDeploy chan struct{}
	var deployStarted chan struct{}
	var m *Module

	f := cmdrunnertest.NewFake()
	f.On("systemctl", "is-active", deployUnit).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		mu.Lock()
		active := unitActive
		mu.Unlock()
		if active {
			return cmdrunner.Result{Stdout: "active\n", Output: "active\n"}, nil
		}
		res := cmdrunner.Result{ExitCode: 3, Stdout: "inactive\n", Output: "inactive\n"}
		return res, &cmdrunner.Error{Result: res, Err: errors.New("inactive")}
	})
	f.On("systemctl", "reset-failed").Reply("")
	f.On("systemd-run").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		id := readDeployIDFromArgs(c.Args)
		mu.Lock()
		unitActive = true
		hold := holdDeploy
		started := deployStarted
		mu.Unlock()
		go func() {
			if started != nil {
				select {
				case <-started:
				default:
					close(started)
				}
			}
			if hold != nil {
				<-hold
			}
			now := time.Now().UTC()
			recs := readDeploysFile(deployFilePath(m))
			for _, r := range recs {
				if r.Id == id {
					r.Step = StepHealth
					r.Result = DeployHealthy
					r.FinishedAt = &now
					writeDeployRecord(t, deployFilePath(m), r)
					break
				}
			}
			mu.Lock()
			unitActive = false
			mu.Unlock()
		}()
		return cmdrunner.Result{}, nil
	})

	var j *jobs.Service
	m, j, _ = newSysupdatesJobsModule(t, f)
	ctx := context.Background()

	// 1. OS Image update creates update.image with target os_image.
	dImg, err := m.StartImage(ctx, KindImageUpdate, "")
	if err != nil {
		t.Fatalf("StartImage(image-update): %v", err)
	}
	if dImg.JobId == nil {
		t.Fatalf("StartImage(image-update) missing JobId: %+v", dImg)
	}
	imgJob := waitSysupdateJobTerminal(t, j, *dImg.JobId)
	if imgJob.Action != JobActionImage || imgJob.Target.Kind != "os_image" || imgJob.Target.Label != "OS Image" || imgJob.State != jobs.StateCompleted {
		t.Fatalf("image job = %+v", imgJob)
	}
	if imgJob.Links.FeatureRecordKind != "core_deploy" || imgJob.Links.FeatureRecordID == "" {
		t.Errorf("image job missing core_deploy link: %+v", imgJob.Links)
	}

	// 2. Live Extension update creates update.extension with target live_extension (separate from OS Image).
	dExt, err := m.StartImage(ctx, KindCoreUpdate, "")
	if err != nil {
		t.Fatalf("StartImage(core-update): %v", err)
	}
	if dExt.JobId == nil {
		t.Fatalf("StartImage(core-update) missing JobId: %+v", dExt)
	}
	extJob := waitSysupdateJobTerminal(t, j, *dExt.JobId)
	if extJob.Action != JobActionExtension || extJob.Target.Kind != "live_extension" || extJob.Target.Label != "Live Extension" || extJob.State != jobs.StateCompleted {
		t.Fatalf("extension job = %+v", extJob)
	}

	// 3. Contention: while one host update runs, a second queues with host_update_busy.
	mu.Lock()
	holdDeploy = make(chan struct{})
	deployStarted = make(chan struct{})
	mu.Unlock()

	dFirst, err := m.StartImage(ctx, KindBuild, "")
	if err != nil {
		t.Fatalf("StartImage(build): %v", err)
	}
	select {
	case <-deployStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("build deploy did not start")
	}

	dSecond, err := m.StartImage(ctx, KindCoreUpdate, "")
	if err != nil {
		t.Fatalf("queued StartImage(core-update): %v", err)
	}
	if dSecond.JobId == nil {
		t.Fatalf("queued StartImage missing JobId: %+v", dSecond)
	}
	var waiting jobs.Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err := j.Get(ctx, *dSecond.JobId)
		if err == nil && got.State == jobs.StateQueued && got.Wait != nil {
			waiting = got
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if waiting.Wait == nil || waiting.Wait.Code != "host_update_busy" {
		t.Fatalf("expected host_update_busy wait, got %+v", waiting)
	}

	close(holdDeploy)
	if got := waitSysupdateJobTerminal(t, j, *dFirst.JobId); got.Action != JobActionBuild || got.State != jobs.StateCompleted {
		t.Fatalf("first build job = %+v", got)
	}
	if got := waitSysupdateJobTerminal(t, j, *dSecond.JobId); got.Action != JobActionExtension || got.State != jobs.StateCompleted {
		t.Fatalf("queued extension job = %+v", got)
	}
}

func TestJobsHostUpdateCancelBeforeAndAfterStaging(t *testing.T) {
	imageHost(t, "0.7.0")
	useCore(t, "0.7.0")

	var mu sync.Mutex
	unitActive := false
	var currentStep string
	var m *Module

	f := cmdrunnertest.NewFake()
	f.On("systemctl", "is-active", deployUnit).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		mu.Lock()
		active := unitActive
		mu.Unlock()
		if active {
			return cmdrunner.Result{Stdout: "active\n", Output: "active\n"}, nil
		}
		res := cmdrunner.Result{ExitCode: 3, Stdout: "inactive\n", Output: "inactive\n"}
		return res, &cmdrunner.Error{Result: res, Err: errors.New("inactive")}
	})
	f.On("systemctl", "reset-failed").Reply("")
	f.On("systemctl", "stop", deployUnit).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		mu.Lock()
		unitActive = false
		mu.Unlock()
		return cmdrunner.Result{}, nil
	})
	f.On("systemd-run").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		id := readDeployIDFromArgs(c.Args)
		mu.Lock()
		unitActive = true
		step := currentStep
		mu.Unlock()
		recs := readDeploysFile(deployFilePath(m))
		for _, r := range recs {
			if r.Id == id {
				r.Step = step
				writeDeployRecord(t, deployFilePath(m), r)
				break
			}
		}
		return cmdrunner.Result{}, nil
	})

	var j *jobs.Service
	m, j, _ = newSysupdatesJobsModule(t, f)
	ctx := context.Background()

	// 1. Cancel during StepFetch (before staging) succeeds -> StateCanceled.
	mu.Lock()
	currentStep = StepFetch
	mu.Unlock()
	d1, err := m.StartImage(ctx, KindBuild, "")
	if err != nil {
		t.Fatal(err)
	}
	// Wait until running.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := j.Get(ctx, *d1.JobId)
		if cur.State == jobs.StateRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := j.Cancel(ctx, *d1.JobId); err != nil {
		t.Fatalf("Cancel during StepFetch: %v", err)
	}
	c1 := waitSysupdateJobTerminal(t, j, *d1.JobId)
	if c1.State != jobs.StateCanceled {
		t.Fatalf("canceled build state = %s, want canceled", c1.State)
	}

	// 2. Once StepPrepare (staging) is reached, Cancel is refused with ErrNotCancellable.
	mu.Lock()
	currentStep = StepPrepare
	mu.Unlock()
	d2, err := m.StartImage(ctx, KindBuild, "")
	if err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := j.Get(ctx, *d2.JobId)
		if cur.State == jobs.StateRunning && !cur.CanCancel {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := j.Cancel(ctx, *d2.JobId); !errors.Is(err, jobs.ErrNotCancellable) {
		t.Fatalf("Cancel during StepInstall = %v, want ErrNotCancellable", err)
	}
	// Complete the deploy unit cleanly.
	now := time.Now().UTC()
	recs := readDeploysFile(deployFilePath(m))
	for _, r := range recs {
		if r.Id == d2.Id {
			r.Step = StepHealth
			r.Result = DeployHealthy
			r.FinishedAt = &now
			writeDeployRecord(t, deployFilePath(m), r)
			break
		}
	}
	mu.Lock()
	unitActive = false
	mu.Unlock()
	done2 := waitSysupdateJobTerminal(t, j, *d2.JobId)
	if done2.State != jobs.StateCompleted {
		t.Fatalf("build after staging = %+v", done2)
	}
}

func TestJobsHostUpdateDaemonRestartAdoptionAndReboot(t *testing.T) {
	t.Run("same-boot restart adopts surviving deploy unit without duplicate launch", func(t *testing.T) {
		imageHost(t, "0.7.0")
		useCore(t, "0.7.0")
		st, _ := storetest.Open(t)
		dir := t.TempDir()

		var mu sync.Mutex
		unitActive := true
		f := cmdrunnertest.NewFake()
		f.On("systemctl", "is-active", deployUnit).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
			mu.Lock()
			active := unitActive
			mu.Unlock()
			if active {
				return cmdrunner.Result{Stdout: "active\n", Output: "active\n"}, nil
			}
			res := cmdrunner.Result{ExitCode: 3, Stdout: "inactive\n", Output: "inactive\n"}
			return res, &cmdrunner.Error{Result: res, Err: errors.New("inactive")}
		})

		m := New(f, dir, jobstest.New(t, st))
		m.SetImage(true)
		m.deployPollEvery = 5 * time.Millisecond

		// Seed surviving running deploy record + running update.extension job under boot-1.
		writeDeployRecord(t, deployFilePath(m), CoreDeploy{
			Id: 42, Kind: KindCoreUpdate, Step: StepInstall, Result: DeployRunning, StartedAt: time.Now().UTC(),
		})
		ctx := context.Background()
		j1 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j1.SetBootID("boot-1")
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "updates", Action: JobActionExtension,
			Target:          jobs.JobTarget{Kind: "live_extension", ID: "live_extension", Label: "Live Extension"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "core_deploy", FeatureRecordID: "42"},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       true,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Daemon restarts on same boot: adopts surviving deploy unit without calling systemd-run.
		j2 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j2.SetBootID("boot-1")
		m.useJobs(j2)

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-done }()

		time.Sleep(40 * time.Millisecond)
		now := time.Now().UTC()
		writeDeployRecord(t, deployFilePath(m), CoreDeploy{
			Id: 42, Kind: KindCoreUpdate, Step: StepHealth, Result: DeployRolledBack, Version: "0.7.1", FinishedAt: &now, Reason: "health check failed",
		})
		mu.Lock()
		unitActive = false
		mu.Unlock()

		got := waitSysupdateJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateRolledBack {
			t.Fatalf("adopted deploy job state = %s, want rolled_back (%+v)", got.State, got)
		}
		if len(f.CallsMatching("systemd-run")) != 0 {
			t.Fatalf("expected 0 duplicate systemd-run launches on restart, got %d", len(f.CallsMatching("systemd-run")))
		}
	})

	t.Run("host reboot reconciles unfinished deploy to interrupted", func(t *testing.T) {
		imageHost(t, "0.7.0")
		useCore(t, "0.7.0")
		st, _ := storetest.Open(t)
		dir := t.TempDir()

		f := cmdrunnertest.NewFake()
		f.On("systemctl", "is-active", deployUnit).FailCode(3, "inactive\n")
		m := New(f, dir, jobstest.New(t, st))
		m.SetImage(true)

		writeDeployRecord(t, deployFilePath(m), CoreDeploy{
			Id: 7, Kind: KindImageUpdate, Step: StepInstall, Result: DeployRunning, StartedAt: time.Now().UTC(),
		})
		ctx := context.Background()
		j1 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j1.SetBootID("boot-old")
		rec, err := j1.Create(ctx, jobs.CreateRequest{
			Feature: "updates", Action: JobActionImage,
			Target:          jobs.JobTarget{Kind: "os_image", ID: "os_image", Label: "OS Image"},
			Initiator:       jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:           jobs.StateRunning,
			Links:           jobs.JobLinks{FeatureRecordKind: "core_deploy", FeatureRecordID: "7"},
			ReconcilePolicy: jobs.ReconcileReconnect,
			Retryable:       true,
		})
		if err != nil {
			t.Fatal(err)
		}

		j2 := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		j2.SetBootID("boot-new")
		m.useJobs(j2)
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = j2.Run(runCtx) }()
		defer func() { cancel(); <-done }()

		got := waitSysupdateJobTerminal(t, j2, rec.ID)
		if got.State != jobs.StateInterrupted {
			t.Fatalf("after reboot deploy job state = %s, want interrupted", got.State)
		}
		if len(f.CallsMatching("systemd-run")) != 0 {
			t.Fatalf("expected 0 duplicate systemd-run launches on reboot")
		}
	})
}

func TestVersionStatesSeparateAndDeferredActivation(t *testing.T) {
	ctx := context.Background()

	t.Run("OS Image and Live Extension states distinct from Release, including pending_restart, pending_reboot, fallback, failed", func(t *testing.T) {
		imageHost(t, "0.7.0")
		// OS Image: 0.7.0 booted (active), 0.6.8 older good (fallback), 0.7.1 pending next boot (pending_reboot),
		// 0.6.9 failed (+0-3), 0.7.2 staged download.
		touch(t,
			filepath.Join(imageESPs[0], "homelab_0.6.8.efi"),
			filepath.Join(imageESPs[0], "homelab_0.7.0.efi"),
			filepath.Join(imageESPs[0], "homelab_0.7.1+3-0.efi"),
			filepath.Join(imageESPs[0], "homelab_0.6.9+0-3.efi"),
			filepath.Join(imageUpdates, "homelab_0.7.2.efi"),
			// Live Extension: 0.6.8 older installed (fallback), 0.7.0 running (active),
			// 0.7.1 merged on disk (pending_restart), 0.7.2 staged in updates/core (staged).
			filepath.Join(coreExtDir, "homelab-core_0.6.8.raw"),
			filepath.Join(coreExtDir, "homelab-core_0.7.0.raw"),
			filepath.Join(coreExtDir, "homelab-core_0.7.1.raw"),
			filepath.Join(imageUpdates, "core", "homelab-core_0.7.2.raw"),
		)
		useCore(t, "0.7.1") // symlink moved to 0.7.1 while daemon still runs 0.7.0

		m := &Module{image: true, dir: t.TempDir()}
		m.SetRunningCore(func() string { return "0.7.0" })

		st, err := m.ImageStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}

		// Verify OS Image version states.
		imgStates := map[string][]VersionState{}
		for _, cv := range st.Versions {
			imgStates[cv.Version] = append(imgStates[cv.Version], cv.State)
		}
		if !containsState(imgStates["0.7.0"], VersionActive) {
			t.Errorf("OS Image 0.7.0 states = %v, want active", imgStates["0.7.0"])
		}
		if !containsState(imgStates["0.6.8"], VersionFallback) {
			t.Errorf("OS Image 0.6.8 states = %v, want fallback", imgStates["0.6.8"])
		}
		if !containsState(imgStates["0.7.1"], VersionPendingReboot) {
			t.Errorf("OS Image 0.7.1 states = %v, want pending_reboot", imgStates["0.7.1"])
		}
		if !containsState(imgStates["0.7.2"], VersionStaged) {
			t.Errorf("OS Image 0.7.2 states = %v, want staged", imgStates["0.7.2"])
		}
		if !containsState(imgStates["0.6.9"], VersionFailed) {
			t.Errorf("OS Image 0.6.9 states = %v, want failed", imgStates["0.6.9"])
		}

		// Verify Live Extension version states (running 0.7.0 active, older 0.6.8 fallback, merged 0.7.1 pending_restart, staged 0.7.2 staged).
		if st.Core.Running != "0.7.0" || st.Core.PendingRestart != "0.7.1" {
			t.Fatalf("Core running=%q pending_restart=%q, want 0.7.0 / 0.7.1", st.Core.Running, st.Core.PendingRestart)
		}
		extStates := map[string][]VersionState{}
		for _, cv := range st.Core.Versions {
			extStates[cv.Version] = append(extStates[cv.Version], cv.State)
		}
		if !containsState(extStates["0.7.0"], VersionActive) {
			t.Errorf("Live Extension 0.7.0 states = %v, want active", extStates["0.7.0"])
		}
		if !containsState(extStates["0.6.8"], VersionFallback) {
			t.Errorf("Live Extension 0.6.8 states = %v, want fallback", extStates["0.6.8"])
		}
		if !containsState(extStates["0.7.1"], VersionPendingRestart) {
			t.Errorf("Live Extension 0.7.1 states = %v, want pending_restart", extStates["0.7.1"])
		}
		if !containsState(extStates["0.7.2"], VersionStaged) {
			t.Errorf("Live Extension 0.7.2 states = %v, want staged", extStates["0.7.2"])
		}

		// Verify Live Extension deferred to boot reports pending_reboot when combined install
		// stopped after OS Image install and left the staged Live Extension for the next boot.
		_ = os.Remove(filepath.Join(coreExtDir, "homelab-core_0.7.1.raw"))
		_ = os.Remove(filepath.Join(imageUpdates, "core", "homelab-core_0.7.2.raw"))
		useCore(t, "0.7.0")
		touch(t, filepath.Join(imageUpdates, "core", "homelab-core_0.7.1.raw"))
		now := time.Now().UTC()
		writeDeployRecord(t, deployFilePath(m), CoreDeploy{
			Id: 100, Kind: KindInstall, Version: "0.7.1", Step: StepInstall, Result: DeployHealthy, StartedAt: now, FinishedAt: &now,
		})
		st2, err := m.ImageStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st2.Core.PendingReboot != "0.7.1" {
			t.Fatalf("deferred Live Extension PendingReboot = %q, want 0.7.1 (versions=%+v)", st2.Core.PendingReboot, st2.Core.Versions)
		}
		ext2 := map[string][]VersionState{}
		for _, cv := range st2.Core.Versions {
			ext2[cv.Version] = append(ext2[cv.Version], cv.State)
		}
		if !containsState(ext2["0.7.1"], VersionPendingReboot) {
			t.Errorf("deferred Live Extension 0.7.1 states = %v, want pending_reboot", ext2["0.7.1"])
		}
	})

	t.Run("verified active versions after restart and after fallback", func(t *testing.T) {
		imageHost(t, "0.7.0")
		touch(t,
			filepath.Join(imageESPs[0], "homelab_0.6.9.efi"),
			filepath.Join(imageESPs[0], "homelab_0.7.0.efi"),
			filepath.Join(imageESPs[0], "homelab_0.7.1+0-3.efi"),
			filepath.Join(coreExtDir, "homelab-core_0.6.9.raw"),
			filepath.Join(coreExtDir, "homelab-core_0.7.0.raw"),
			filepath.Join(coreExtDir, "homelab-core_0.7.1.raw"),
		)
		useCore(t, "0.7.0")
		// Record a core fallback from 0.7.1 back to 0.7.0.
		if err := os.WriteFile(coreFellBackFile, []byte(`{"from":"0.7.1","to":"0.7.0"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		m := &Module{image: true, dir: t.TempDir()}
		m.SetRunningCore(func() string { return "0.7.0" })

		st, err := m.ImageStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// Both OS Image and Live Extension active versions are verified as 0.7.0; 0.6.9 is fallback; 0.7.1 is failed.
		if st.Booted != "0.7.0" || st.FellBackFrom != "0.7.1" {
			t.Fatalf("OS Image after fallback = %+v", st)
		}
		if st.Core.Running != "0.7.0" || st.Core.Active != "0.7.0" || st.Core.FellBackFrom != "0.7.1" {
			t.Fatalf("Live Extension after fallback = %+v", st.Core)
		}
		imgStates := map[string][]VersionState{}
		for _, cv := range st.Versions {
			imgStates[cv.Version] = append(imgStates[cv.Version], cv.State)
		}
		if !containsState(imgStates["0.7.0"], VersionActive) || !containsState(imgStates["0.6.9"], VersionFallback) || !containsState(imgStates["0.7.1"], VersionFailed) {
			t.Errorf("OS Image fallback states = %+v, want 0.7.0=active 0.6.9=fallback 0.7.1=failed", imgStates)
		}
		extStates := map[string][]VersionState{}
		for _, cv := range st.Core.Versions {
			extStates[cv.Version] = append(extStates[cv.Version], cv.State)
		}
		if !containsState(extStates["0.7.0"], VersionActive) || !containsState(extStates["0.6.9"], VersionFallback) || !containsState(extStates["0.7.1"], VersionFailed) {
			t.Errorf("Live Extension fallback states = %+v, want 0.7.0=active 0.6.9=fallback 0.7.1=failed", extStates)
		}
	})
}

func TestOpenAPIDocumentsDeferredExtensionActivation(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1.0.0"))
	m := New(cmdrunnertest.NewFake(), t.TempDir(), newQueue(t))
	NewHTTP(m).Register(httpx.APIs{Operator: api})

	spec := api.OpenAPI()
	imgPath := spec.Paths["/system-updates/image"]
	if imgPath == nil || imgPath.Get == nil {
		t.Fatal("missing GET /system-updates/image in OpenAPI spec")
	}
	desc := strings.ToLower(imgPath.Get.Description)
	if !strings.Contains(desc, "pending_reboot") || !strings.Contains(desc, "live extension") || !strings.Contains(desc, "os image") {
		t.Fatalf("GET /system-updates/image description missing deferred activation / component docs: %q", imgPath.Get.Description)
	}
	relPath := spec.Paths["/system-updates/image/release"]
	if relPath == nil || relPath.Post == nil {
		t.Fatal("missing POST /system-updates/image/release in OpenAPI spec")
	}
	if !strings.Contains(strings.ToLower(relPath.Post.Description), "pending_reboot") {
		t.Fatalf("POST /system-updates/image/release description missing deferred activation docs: %q", relPath.Post.Description)
	}
}

func containsState(states []VersionState, want VersionState) bool {
	for _, s := range states {
		if s == want {
			return true
		}
	}
	return false
}

func TestLiveExtensionWaitsForActiveJobsAndHoldsScheduled(t *testing.T) {
	imageHost(t, "0.7.0")
	useCore(t, "0.7.0")

	var mu sync.Mutex
	unitActive := false
	var deployStarts int
	var m *Module

	f := cmdrunnertest.NewFake()
	f.On("systemctl", "is-active", deployUnit).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		mu.Lock()
		active := unitActive
		mu.Unlock()
		if active {
			return cmdrunner.Result{Stdout: "active\n", Output: "active\n"}, nil
		}
		res := cmdrunner.Result{ExitCode: 3, Stdout: "inactive\n", Output: "inactive\n"}
		return res, &cmdrunner.Error{Result: res, Err: errors.New("inactive")}
	})
	f.On("systemctl", "reset-failed").Reply("")
	f.On("systemd-run").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		id := readDeployIDFromArgs(c.Args)
		mu.Lock()
		unitActive = true
		deployStarts++
		mu.Unlock()
		go func() {
			now := time.Now()
			recs := readDeploysFile(deployFilePath(m))
			for _, r := range recs {
				if r.Id == id {
					r.Step = StepHealth
					r.Result = DeployHealthy
					r.FinishedAt = &now
					writeDeployRecord(t, deployFilePath(m), r)
					break
				}
			}
			mu.Lock()
			unitActive = false
			mu.Unlock()
		}()
		return cmdrunner.Result{}, nil
	})

	var j *jobs.Service
	m, j, _ = newSysupdatesJobsModule(t, f)
	ctx := context.Background()

	blockerStarted := make(chan struct{})
	releaseBlocker := make(chan struct{})
	var schedRuns int
	var schedMu sync.Mutex

	j.RegisterAction("backup.run", jobs.ActionHandler{
		Feature:       "backups",
		RequiredScope: httpx.ScopeOperator,
		Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
			if rc.Job.Initiator.Kind == jobs.InitiatorSchedule {
				schedMu.Lock()
				schedRuns++
				schedMu.Unlock()
				return jobs.RunResult{State: jobs.StateCompleted}
			}
			close(blockerStarted)
			<-releaseBlocker
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	blocker, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "b1", Label: "Nightly"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
	})
	if err != nil {
		t.Fatalf("Enqueue blocker: %v", err)
	}
	<-blockerStarted

	// 1. Default Live Extension update waits for active jobs and holds scheduled work.
	dExt, err := m.StartImage(ctx, KindCoreUpdate, "")
	if err != nil {
		t.Fatalf("StartImage(core-update): %v", err)
	}
	if dExt.JobId == nil {
		t.Fatalf("missing JobId: %+v", dExt)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err := j.Get(ctx, *dExt.JobId)
		if err == nil && got.State == jobs.StateQueued && got.Wait != nil && got.Wait.Code == "jobs_running" {
			if got.Wait.BlockingJobID == nil || *got.Wait.BlockingJobID != blocker.ID {
				t.Fatalf("blocking_job_id = %v, want %d", got.Wait.BlockingJobID, blocker.ID)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Scheduled backup arriving while Live Extension update waits is held with update_hold.
	schedJob, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "s1", Label: "Scheduled"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "nightly"},
	})
	if err != nil {
		t.Fatalf("Enqueue scheduled backup: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err := j.Get(ctx, schedJob.ID)
		if err == nil && got.State == jobs.StateQueued && got.Wait != nil && got.Wait.Code == "update_hold" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Cancel deferred update: hold releases and scheduled backup completes.
	if _, err := j.Cancel(ctx, *dExt.JobId); err != nil {
		t.Fatalf("Cancel deferred extension update: %v", err)
	}
	if got := waitSysupdateJobTerminal(t, j, schedJob.ID); got.State != jobs.StateCompleted {
		t.Fatalf("scheduled backup after cancel = %+v", got)
	}

	// 2. Explicit wait_for_jobs=false starts immediately even while blocker is still running.
	immediate := false
	dNow, err := m.StartImageWithOptions(ctx, KindCoreUpdate, "", &immediate)
	if err != nil {
		t.Fatalf("StartImageWithOptions(immediate): %v", err)
	}
	if got := waitSysupdateJobTerminal(t, j, *dNow.JobId); got.State != jobs.StateCompleted {
		t.Fatalf("immediate extension update = %+v", got)
	}

	// 3. Scheduled update waits automatically until blocker finishes, then runs once.
	dSched, err := m.enqueueDeployJob(ctx, KindCoreUpdate, "", "", false, nil, jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "auto-install"})
	if err != nil {
		t.Fatalf("enqueue scheduled update: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err := j.Get(ctx, *dSched.JobId)
		if err == nil && got.State == jobs.StateQueued && got.Wait != nil && got.Wait.Code == "jobs_running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	close(releaseBlocker)
	waitSysupdateJobTerminal(t, j, blocker.ID)
	if got := waitSysupdateJobTerminal(t, j, *dSched.JobId); got.State != jobs.StateCompleted {
		t.Fatalf("scheduled extension update after blocker = %+v", got)
	}
	mu.Lock()
	starts := deployStarts
	mu.Unlock()
	if starts != 2 {
		t.Fatalf("deployStarts = %d, want 2 (immediate + scheduled)", starts)
	}
}

func TestJobsPinnedDownloadPassesVersionArg(t *testing.T) {
	imageHost(t, "0.7.12")
	useCore(t, "0.7.18")

	var mu sync.Mutex
	var gotArgs []string
	var m *Module

	f := cmdrunnertest.NewFake()
	f.On("systemctl", "is-active", deployUnit).FailCode(3, "inactive")
	f.On("systemd-run").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		mu.Lock()
		gotArgs = append([]string(nil), c.Args...)
		mu.Unlock()
		id := readDeployIDFromArgs(c.Args)
		fin := time.Now()
		writeDeployRecord(t, deployFilePath(m), CoreDeploy{
			Id:          id,
			Kind:        KindDownload,
			Version:     "0.7.19",
			Phase:       "Downloaded 0.7.19",
			Steps:       []string{StepVerify, StepDownload, StepPrepare},
			Step:        StepPrepare,
			Result:      DeployHealthy,
			StartedAt:   fin.Add(-time.Second),
			FinishedAt:  &fin,
			FailedUnits: []string{},
		})
		return cmdrunner.Result{}, nil
	})

	var j *jobs.Service
	m, j, _ = newSysupdatesJobsModule(t, f)
	ctx := context.Background()

	d, err := m.DownloadReleaseVersion(ctx, "0.7.19")
	if err != nil {
		t.Fatalf("DownloadReleaseVersion: %v", err)
	}
	if d.JobId == nil || d.Version != "0.7.19" {
		t.Fatalf("deploy = %+v, want job_id and version 0.7.19", d)
	}
	if got := waitSysupdateJobTerminal(t, j, *d.JobId); got.State != jobs.StateCompleted {
		t.Fatalf("download job = %+v", got)
	}
	mu.Lock()
	args := strings.Join(gotArgs, " ")
	mu.Unlock()
	if !strings.Contains(args, "--version 0.7.19") {
		t.Fatalf("systemd-run args = %q, want --version 0.7.19", args)
	}
}

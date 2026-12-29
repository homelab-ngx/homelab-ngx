package backups

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

// errDaemonStopped is a run's error when the daemon that started it stopped
// before the runner was launched, or the runner left nothing to read.
var errDaemonStopped = errors.New("the daemon stopped before the run finished")

// unitReadAttempts is how many failed reads of the run's unit a watcher
// allows before it reads the outcome from what the runner left.
const unitReadAttempts = 3

// launchTimeout bounds starting the unit, not the run.
const launchTimeout = 30 * time.Second

func unitName(backupID int64) string { return fmt.Sprintf("homelab-backup-%d.service", backupID) }

func (s *Service) statePath(runID int64) string {
	return filepath.Join(s.cfg.StateDir, strconv.FormatInt(runID, 10)+".json")
}

func (s *Service) runDir(runID int64) string {
	return filepath.Join(s.cfg.RunDir, "run-"+strconv.FormatInt(runID, 10))
}

// prepare is a stack whose prepare unit a run starts before copying.
type prepare struct {
	stack, unit string
	running     bool
}

// afterHook is a stack whose post-backup unit a run starts after copying
// finishes (success or not).
type afterHook struct {
	stack, unit string
}

// stackStageMeta holds the folder map and skipped folder keys for one stack in
// plan.spec.Stacks (indexed 1:1 with plan.spec.Stacks).
type stackStageMeta struct {
	folders []StackSnapshotFolder
	skipped []string
}

// plan is a run as the runner will be told, plus what the daemon does first.
type plan struct {
	spec      *runfile.Spec
	write     []string         // local directories the run may write (local destinations)
	prepares  []prepare        // one per stack with a prepare unit
	afters    []afterHook      // one per stack with an after unit
	stackMeta []stackStageMeta // parallel to spec.Stacks
	hasRestic bool
	server    bool
}

// buildPlan resolves a backup into a plan. ErrNotReady means it cannot run
// as configured.
func (s *Service) buildPlan(ctx context.Context, b store.Backup) (*plan, error) {
	targets, err := s.q.ListBackupTargetsOf(ctx, b.ID)
	if err != nil {
		return nil, err
	}
	sources, err := s.q.ListBackupSourcesOf(ctx, b.ID)
	if err != nil {
		return nil, err
	}
	return s.buildPlanFor(ctx, b, targets, sources)
}

// buildPlanFor is buildPlan for a caller with the backup's targets and sources
// already in hand, such as a one-off stack snapshot.
func (s *Service) buildPlanFor(ctx context.Context, b store.Backup, targets []store.BackupTarget, sources []store.BackupSource) (*plan, error) {
	if len(targets) == 0 {
		return nil, fmt.Errorf("%w: %s has no destination", ErrNotReady, b.Name)
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("%w: %s has nothing to back up", ErrNotReady, b.Name)
	}
	p := &plan{spec: &runfile.Spec{
		Version: runfile.Version, Backup: b.Name, ServerID: s.cfg.ServerID,
		Bwlimit: b.Bwlimit, Transfers: int(b.Transfers), CacheDir: s.cfg.CacheDir, ReadSummary: true,
	}}
	if s.cfg.PoolMounts != nil {
		p.spec.PoolMounts = s.cfg.PoolMounts()
	}
	for _, t := range targets {
		row, err := s.destination(ctx, t.DestinationID)
		if err != nil {
			return nil, err
		}
		if !destinationReady(row) {
			return nil, fmt.Errorf("%w: confirm that the password of %s is saved first", ErrNotReady, row.Name)
		}
		d, write, err := s.destinationSpec(row)
		if err != nil {
			return nil, err
		}
		if d.Kind == runfile.KindRestic {
			p.hasRestic = true
		}
		p.spec.Destinations = append(p.spec.Destinations, d)
		p.write = append(p.write, write...)
	}
	folders := s.stackFolders(ctx)
	seenPrepare := map[string]bool{}
	seenAfter := map[string]bool{}
	for _, src := range sources {
		view := s.sourceView(src, folders)
		remote := func(host string) string {
			if src.RemotePath != nil {
				return *src.RemotePath
			}
			return strings.TrimPrefix(host, "/")
		}
		var extra []string
		for _, e := range view.Excludes {
			extra = append(extra, e.Pattern)
		}
		switch view.Kind {
		case SourceServer:
			p.server = true
			p.spec.Server = &runfile.Server{Label: "Server"}
		case SourcePath:
			p.spec.Folders = append(p.spec.Folders, runfile.Folder{
				Label: view.Label, Path: view.Path, RemotePath: remote(view.Path), Excludes: extra, SizeOnly: view.SizeOnly,
			})
		case SourceStack:
			sk := runfile.Stack{Name: src.Stack, Label: src.Stack}
			var meta stackStageMeta
			if view.Problem != "" {
				sk.Fail = view.Problem
				p.spec.Stacks = append(p.spec.Stacks, sk)
				p.stackMeta = append(p.stackMeta, meta)
				continue
			}
			rawStack, hasRaw := findStack(folders, src.Stack)
			rawByKey := map[string]StackFolder{}
			if hasRaw {
				for _, rf := range rawStack.Folders {
					rawByKey[rf.Key] = rf
				}
			}
			for _, sf := range view.Folders {
				if sf.Skipped {
					meta.skipped = append(meta.skipped, sf.Key)
					continue
				}
				trimmedKey := strings.TrimPrefix(sf.Key, "/")
				rf := runfile.StackFolder{
					Key:      sf.Key,
					Label:    sf.Label,
					Path:     sf.HostPath,
					StageRel: path.Join("stack", trimmedKey),
					SizeOnly: view.SizeOnly,
				}
				rf.Excludes = append(rf.Excludes, extra...)
				for _, e := range sf.Excludes {
					rf.Excludes = append(rf.Excludes, e.Pattern)
				}
				if sf.Problem != "" {
					rf.Fail = sf.Problem
				} else {
					rf.RemotePath = path.Join(src.Stack, trimmedKey)
				}
				sk.Folders = append(sk.Folders, rf)
				if rawF, ok := rawByKey[sf.Key]; ok {
					meta.folders = append(meta.folders, stackSnapshotFolder(rawF))
				} else {
					meta.folders = append(meta.folders, stackSnapshotFolder(StackFolder{
						Key: sf.Key, Label: sf.Label, HostPath: sf.HostPath,
					}))
				}
			}
			p.spec.Stacks = append(p.spec.Stacks, sk)
			p.stackMeta = append(p.stackMeta, meta)
			if hasRaw {
				if len(sk.Folders) > 0 && rawStack.Prepare != "" && !seenPrepare[rawStack.Stack] {
					seenPrepare[rawStack.Stack] = true
					p.prepares = append(p.prepares, prepare{stack: rawStack.Stack, unit: rawStack.Prepare, running: rawStack.Running})
				}
				if rawStack.After != "" && !seenAfter[rawStack.Stack] {
					seenAfter[rawStack.Stack] = true
					p.afters = append(p.afters, afterHook{stack: rawStack.Stack, unit: rawStack.After})
				}
			}
		}
	}
	return p, nil
}

func (p *plan) copyCount() int {
	n := len(p.spec.Folders)
	for _, sk := range p.spec.Stacks {
		if len(sk.Folders) > 0 {
			n += len(sk.Folders)
		} else {
			n++
		}
	}
	if p.spec.Server != nil {
		n++
	}
	return n
}

// launch starts the runner in a transient unit that sees the whole
// filesystem read-only and may write only its own files and write. binds maps
// read-only bcachefs snapshots onto the live source paths so restic and rclone
// record the live paths. It returns when the unit has started, or with wait
// when it has ended.
func (s *Service) launch(ctx context.Context, unit, desc, specPath, statePath string, write []string, binds []bindMount, wait bool, runnerArgs ...string) (cmdrunner.Result, error) {
	return s.launchWithCaps(ctx, unit, desc, specPath, statePath, write, binds, "CAP_DAC_READ_SEARCH", wait, runnerArgs...)
}

func (s *Service) launchWithCaps(ctx context.Context, unit, desc, specPath, statePath string, write []string, binds []bindMount, caps string, wait bool, runnerArgs ...string) (cmdrunner.Result, error) {
	workDir := filepath.Dir(specPath)
	for _, d := range []string{filepath.Dir(statePath), s.cfg.CacheDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return cmdrunner.Result{}, err
		}
	}
	args := []string{"--unit=" + strings.TrimSuffix(unit, ".service"), "--collect", "--quiet", "--description=" + desc}
	// Without --wait systemd-run returns once the unit has started, so a
	// watcher that asks about the unit right after never sees it "inactive"
	// because its start job has not run yet. (--no-block would return before.)
	if wait {
		args = append(args, "--wait")
	}
	if caps == "" {
		caps = "CAP_DAC_READ_SEARCH"
	}
	args = append(args,
		"-p", "ProtectSystem=strict",
		"-p", "CapabilityBoundingSet="+caps,
		"-p", "NoNewPrivileges=yes",
		"-p", "PrivateTmp=yes",
		"-p", "TimeoutStopSec=2min",
		// A stop sends SIGTERM to the runner alone, which passes it to the
		// tool's process group once. The default (control-group) signals the
		// tool as well, so it gets two: rclone stops listening after the
		// first, dies on the second, and leaves its .partial file behind.
		// What is left at TimeoutStopSec still gets SIGKILL.
		"-p", "KillMode=mixed",
		"-p", "ReadWritePaths="+workDir,
		"-p", "ReadWritePaths="+filepath.Dir(statePath),
		"-p", "ReadWritePaths="+s.cfg.CacheDir,
	)
	// The priority and the time limit come from the settings. The slice's
	// weights are set before every launch: a runtime property is gone after a
	// reboot, and the priority may have changed since the last run. Without
	// them the run still starts, at the slice's default weights.
	settings := s.settingsOrDefault(ctx)
	setSlice := append([]string{"set-property", "--runtime", Slice}, settings.Priority.sliceProperties()...)
	if _, err := s.r.Run(ctx, cmdrunner.Cmd{Module: "backups", Name: "systemctl", Args: setSlice}); err != nil {
		s.log.Warn("set the backup slice's weights", "slice", Slice, "error", err)
	}
	args = append(args, "--slice="+Slice)
	for _, p := range settings.unitProperties() {
		args = append(args, "-p", p)
	}
	for _, w := range write {
		// "-": a local destination that is not there fails in the tool, with
		// its own message, instead of failing the unit's start.
		args = append(args, "-p", "ReadWritePaths=-"+w)
	}
	for _, bm := range binds {
		args = append(args, "-p", "BindReadOnlyPaths="+formatBindReadOnly(bm.src, bm.dst))
	}
	if s.cfg.PoolMounts != nil {
		// At a shutdown systemd stops units in the reverse of their start order:
		// a pool mount is unmounted only after the backup unit has stopped.
		seen := map[string]bool{}
		for _, mp := range s.cfg.PoolMounts() {
			if mp == "" || seen[mp] {
				continue
			}
			seen[mp] = true
			args = append(args, "-p", "WantsMountsFor="+mp)
		}
	}
	args = append(args,
		"--setenv=PATH="+os.Getenv("PATH"), "--setenv=HOME="+workDir, "--setenv=XDG_CACHE_HOME="+s.cfg.CacheDir,
		"--", s.cfg.Runner, "--spec", specPath, "--state", statePath,
	)
	args = append(args, runnerArgs...)
	return s.r.Run(ctx, cmdrunner.Cmd{Module: "backups", Name: "systemd-run", Args: args})
}

var probeSeq, browseSeq atomic.Int64

// shortRun configures one synchronous (--wait) transient runner invocation.
type shortRun struct {
	kind         string
	desc         string
	dest         runfile.Destination
	spec         runfile.Spec // Version, Backup, WorkDir, CacheDir and Destinations are filled by runShort
	write        []string
	caps         string        // empty defaults to CAP_DAC_READ_SEARCH
	timeout      time.Duration // <= 0 uses ctx without adding a deadline
	stopOnCancel bool          // stop the transient unit if ctx/timeout ends before cleanup
}

// shortRunResult is what a synchronous runner invocation produced.
type shortRunResult struct {
	meta    []byte
	metaErr error
	state   *runfile.State
	readErr error
	runErr  error
	ctxErr  error
}

// assignNames allocates the unit and directory names and the temporary ID for a probe.
// Destination tests use a fixed unit per destination. Other jobs can overlap.
func (cfg *shortRun) assignNames(now int64) (unit, dir string) {
	prefix := cfg.kind
	var seq int64
	switch cfg.kind {
	case "test":
		return fmt.Sprintf("homelab-backup-test-%d", cfg.dest.ID), fmt.Sprintf("test-%d-%d", cfg.dest.ID, now)
	case "browse", "restore-meta":
		seq = browseSeq.Add(1)
		prefix += fmt.Sprintf("-%d", cfg.dest.ID)
	default: // probe or restore-plan
		seq = probeSeq.Add(1)
		if cfg.spec.Probe != nil {
			cfg.dest.ID = seq
		}
	}
	return fmt.Sprintf("homelab-backup-%s-%d", prefix, seq), fmt.Sprintf("%s-%d-%d", prefix, now, seq)
}

// runShort reads the runner's output before cleanup, even when systemd-run
// failed. Each caller decides which error to report when the state is missing.
func (s *Service) runShort(ctx context.Context, cfg shortRun) (shortRunResult, error) {
	unit, name := cfg.assignNames(s.now().UnixNano())
	dir := filepath.Join(s.cfg.RunDir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return shortRunResult{}, err
	}
	defer os.RemoveAll(dir)

	spec := cfg.spec
	spec.Version = runfile.Version
	spec.Backup = cfg.kind
	spec.WorkDir = dir
	spec.CacheDir = s.cfg.CacheDir
	spec.Destinations = []runfile.Destination{cfg.dest}
	if cfg.kind == "restore-meta" {
		spec.Restore.MetaPath = filepath.Join(dir, "meta.json")
	}
	specPath, statePath := filepath.Join(dir, "spec.json"), filepath.Join(dir, "state.json")
	if err := runfile.WriteSpec(specPath, &spec); err != nil {
		return shortRunResult{}, err
	}

	rctx := ctx
	if cfg.timeout > 0 {
		var cancel context.CancelFunc
		rctx, cancel = context.WithTimeout(ctx, cfg.timeout)
		defer cancel()
	}
	_, runErr := s.launchWithCaps(rctx, unit, cfg.desc, specPath, statePath, cfg.write, nil, cfg.caps, true, "--mode", spec.EffectiveMode())
	if cfg.stopOnCancel && rctx.Err() != nil {
		// The unit outlives systemd-run --wait; stop it before its folder goes.
		if err := s.stopUnit(context.WithoutCancel(ctx), unit+".service"); err != nil {
			s.log.Warn("stop the destination probe", "unit", unit, "error", err)
		}
	}
	out := shortRunResult{runErr: runErr}
	out.state, out.readErr = runfile.ReadState(statePath)
	out.ctxErr = rctx.Err()
	if cfg.kind == "restore-meta" && out.readErr == nil && out.state.Restore != nil && out.state.Restore.Status == runfile.StatusOK {
		out.meta, out.metaErr = os.ReadFile(spec.Restore.MetaPath)
	}
	return out, nil
}

func (s *Service) runScheduled(id int64) {
	if _, err := s.Trigger(context.Background(), id, TriggerCron); err != nil {
		s.log.Warn("scheduled backup not started", "backup_id", id, "error", err)
		if errors.Is(err, ErrNotReady) {
			// A scheduled backup that cannot run must not stay silent.
			if b, berr := s.q.GetBackup(context.Background(), id); berr == nil {
				s.notifyResult(context.Background(), b.ID, 0, b.Name, err.Error())
			}
		}
	}
}

// Trigger records a run and starts it in the background. It returns the run
// id as soon as the run is recorded.
func (s *Service) Trigger(ctx context.Context, id int64, trigger string) (int64, error) {
	if s.jobsService() != nil {
		runID, _, err := s.TriggerWithJob(ctx, id, trigger)
		return runID, err
	}
	b, err := s.backupRow(ctx, id)
	if err != nil {
		return 0, err
	}
	// Fail now, where the caller can read why, not in the background.
	if _, err := s.buildPlan(ctx, b); err != nil {
		return 0, err
	}
	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return 0, ErrShuttingDown
	}
	if _, busy := s.running[id]; busy {
		s.mu.Unlock()
		return 0, fmt.Errorf("%w: %s", ErrAlreadyRunning, b.Name)
	}
	s.running[id] = 0
	s.runDone[id] = make(chan struct{})
	base := s.base
	s.mu.Unlock()
	run := store.BackupRun{BackupID: &id, BackupName: b.Name, Trigger: trigger, StartedAt: s.now().UnixMilli(), Result: ResultRunning}
	run.ID, err = s.q.InsertBackupRun(base, store.InsertBackupRunParams{
		BackupID: &id, BackupName: b.Name, Trigger: trigger, StartedAt: run.StartedAt,
	})
	if err != nil {
		s.release(id)
		return 0, fmt.Errorf("record backup run: %w", err)
	}
	s.mu.Lock()
	s.running[id] = run.ID
	s.mu.Unlock()
	// A preview said what this run would do; after it, that is no longer true.
	if err := s.q.DeleteBackupPreview(base, id); err != nil {
		s.log.Warn("remove the backup's preview", "backup", b.Name, "error", err)
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.release(id)
		unlock, ok := s.start(base, run, b)
		if unlock != nil {
			defer unlock()
		}
		if ok {
			s.watch(base, run)
		}
	}()
	return run.ID, nil
}

func (s *Service) release(id int64) {
	s.mu.Lock()
	delete(s.running, id)
	delete(s.startCancel, id)
	delete(s.previewing, id)
	delete(s.cancelled, id)
	if ch, ok := s.runDone[id]; ok {
		close(ch)
		delete(s.runDone, id)
	}
	s.mu.Unlock()
}

// start does the daemon's part of a run (destination locks, healthcheck ping,
// prepare units, database snapshot) and launches the runner. It returns the
// destination lock release function (if acquired) and whether there is a unit
// to watch; when false, the run is already recorded.
func (s *Service) start(ctx context.Context, run store.BackupRun, b store.Backup) (func(), bool) {
	log := s.log.With("backup", b.Name, "run_id", run.ID)
	startCtx, cancelStart := context.WithCancel(ctx)
	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		cancelStart()
		s.finish(ctx, run, ResultCancelled, "the run was stopped", nil)
		return nil, false
	}
	s.startCancel[b.ID] = cancelStart
	s.mu.Unlock()
	defer func() {
		cancelStart()
		s.mu.Lock()
		delete(s.startCancel, b.ID)
		s.mu.Unlock()
	}()
	if b.HealthcheckUrl != "" && s.hc != nil {
		s.hc.Ping(context.WithoutCancel(ctx), b.HealthcheckUrl+"/start")
	}
	p, err := s.buildPlan(startCtx, b)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false
		}
		if startCtx.Err() != nil {
			s.finish(ctx, run, ResultCancelled, "the run was stopped", nil)
			return nil, false
		}
		s.finish(ctx, run, ResultFailure, err.Error(), nil)
		return nil, false
	}
	destIDs := make([]int64, len(p.spec.Destinations))
	for i, d := range p.spec.Destinations {
		destIDs[i] = d.ID
	}
	unlock, err := s.lockDestinations(startCtx, destIDs)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false
		}
		s.finish(ctx, run, ResultCancelled, "the run was stopped", nil)
		return nil, false
	}
	p.spec.RunID = run.ID
	if len(p.afters) > 0 {
		s.mu.Lock()
		s.runAfter[run.ID] = append([]afterHook(nil), p.afters...)
		s.mu.Unlock()
	}
	var steps []BackupRunStep
	if len(p.prepares) > 0 {
		dumpsStart := s.now()
		upsertStep(&steps, BackupRunStep{
			Kind:      BackupStepDumps,
			Result:    BackupStepRunning,
			Count:     len(p.prepares),
			StartedAt: &dumpsStart,
		})
		s.saveSteps(ctx, run.ID, steps)
		ran, skipped, failed := 0, 0, 0
		var firstErr string
		for _, pr := range p.prepares {
			var fail, note string
			switch {
			case !pr.running:
				skipped++
				note = "the stack was stopped, so its prepare step did not run"
			case s.stacks == nil:
				skipped++
			default:
				ran++
				log.Info("running the stack's prepare unit", "stack", pr.stack, "unit", pr.unit)
				if err := s.stacks.RunPrepare(startCtx, pr.stack, pr.unit); err != nil {
					if ctx.Err() != nil {
						return unlock, false // the next daemon closes the run
					}
					if startCtx.Err() != nil {
						dumpsEnd := s.now()
						upsertStep(&steps, BackupRunStep{
							Kind:       BackupStepDumps,
							Result:     BackupStepCancelled,
							Count:      len(p.prepares),
							StartedAt:  &dumpsStart,
							FinishedAt: &dumpsEnd,
						})
						s.saveSteps(ctx, run.ID, steps)
						s.finish(ctx, run, ResultCancelled, "the run was stopped", nil)
						return unlock, false
					}
					failed++
					log.Warn("prepare unit failed", "stack", pr.stack, "unit", pr.unit, "error", err)
					fail = fmt.Sprintf("the prepare step %s failed: %s", pr.unit, err)
					if firstErr == "" {
						firstErr = fail
					}
				}
			}
			for i := range p.spec.Stacks {
				if p.spec.Stacks[i].Name != pr.stack {
					continue
				}
				if fail != "" && p.spec.Stacks[i].Fail == "" {
					p.spec.Stacks[i].Fail = fail
				}
				if note != "" {
					p.spec.Stacks[i].Note = note
				}
			}
		}
		dumpsEnd := s.now()
		dumpsRes := BackupStepSuccess
		switch {
		case failed > 0 && failed == ran:
			dumpsRes = BackupStepFailure
		case failed > 0:
			dumpsRes = BackupStepPartial
		case ran == 0 && skipped > 0:
			dumpsRes = BackupStepSkipped
		}
		upsertStep(&steps, BackupRunStep{
			Kind:       BackupStepDumps,
			Result:     dumpsRes,
			Count:      len(p.prepares),
			StartedAt:  &dumpsStart,
			FinishedAt: &dumpsEnd,
			Error:      firstErr,
		})
		s.saveSteps(ctx, run.ID, steps)
	}
	if ctx.Err() != nil {
		return unlock, false
	}
	s.mu.Lock()
	stopped := s.goingDown || startCtx.Err() != nil
	s.mu.Unlock()
	if stopped {
		s.finish(ctx, run, ResultCancelled, "the run was stopped", nil)
		return unlock, false
	}

	binds, snapSources, liveCount, takenCount, snapCancelled := s.prepareSnapshots(startCtx, run.ID, p, &steps, log)
	if ctx.Err() != nil {
		return unlock, false
	}
	if snapCancelled {
		s.finish(ctx, run, ResultCancelled, "the run was stopped", nil)
		return unlock, false
	}
	s.mu.Lock()
	stopped = s.goingDown || startCtx.Err() != nil
	s.mu.Unlock()
	if stopped {
		s.finish(ctx, run, ResultCancelled, "the run was stopped", nil)
		return unlock, false
	}

	copyStart := s.now()
	upsertStep(&steps, BackupRunStep{
		Kind:      BackupStepCopy,
		Result:    BackupStepRunning,
		Count:     p.copyCount(),
		LiveCount: liveCount,
		StartedAt: &copyStart,
	})
	if takenCount > 0 {
		upsertStep(&steps, BackupRunStep{
			Kind:   BackupStepCleanup,
			Result: BackupStepPending,
			Count:  takenCount,
		})
	}
	s.saveSteps(ctx, run.ID, steps)

	dir := s.runDir(run.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.finish(ctx, run, ResultFailure, "the run could not be prepared: "+err.Error(), nil)
		return unlock, false
	}
	if p.hasRestic {
		stageBinds := s.stageResticMetadata(startCtx, dir, p, snapSources, log)
		binds = dedupeAndSortBinds(append(binds, stageBinds...))
	}
	p.spec.WorkDir = dir
	specPath := filepath.Join(dir, "spec.json")
	if err := runfile.WriteSpec(specPath, p.spec); err != nil {
		s.finish(ctx, run, ResultFailure, "the run could not be prepared: "+err.Error(), nil)
		return unlock, false
	}
	_ = os.Remove(s.statePath(run.ID))
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), launchTimeout)
	defer cancel()
	if _, err := s.launch(lctx, unitName(b.ID), "Homelab backup: "+b.Name, specPath, s.statePath(run.ID), p.write, binds, false); err != nil {
		_ = os.RemoveAll(dir)
		s.finish(ctx, run, ResultFailure, "the run could not be started: "+err.Error(), nil)
		return unlock, false
	}
	// A stop asked for while the unit was starting found no unit to stop.
	s.mu.Lock()
	down := s.goingDown || s.cancelled[b.ID]
	s.mu.Unlock()
	if down {
		_ = s.stopUnit(context.WithoutCancel(ctx), unitName(b.ID))
	}
	log.Info("backup run started", "unit", unitName(b.ID))
	return unlock, true
}

// unitRunning reports whether an ActiveState means the unit is in flight.
func unitRunning(state string) bool {
	switch state {
	case "activating", "active", "deactivating", "reloading":
		return true
	}
	return false
}

// watch follows a launched run to its end and records the outcome. If ctx
// ends first the row stays running for the next daemon to adopt.
func (s *Service) watch(ctx context.Context, run store.BackupRun) {
	if run.BackupID == nil {
		return
	}
	st, interrupted, done := s.await(ctx, unitName(*run.BackupID), s.statePath(run.ID), time.UnixMilli(run.StartedAt))
	switch {
	case !done:
	case st == nil:
		s.finish(ctx, run, ResultUnknown, errDaemonStopped.Error(), nil)
	default:
		s.finishFromState(ctx, run, st, interrupted)
	}
}

// await follows a launched unit until its runner has said how it ended, or
// the unit is gone. It returns what the runner left (nil when nothing can be
// read) and, when the runner did not finish, why. done is false when ctx
// ended first.
func (s *Service) await(ctx context.Context, unit, statePath string, started time.Time) (st *runfile.State, interrupted string, done bool) {
	failedReads := 0
	for {
		st, err := runfile.ReadState(statePath)
		if err == nil && st.Final() {
			return st, "", true
		}
		p := s.sd.PropsUnix(ctx, []string{unit}, "Id", "ActiveState")[unit]
		if ctx.Err() != nil {
			return nil, "", false
		}
		wait := s.pollEvery
		switch {
		case p == nil:
			// A failed read (systemd busy mid-switch) is not an outcome: ask
			// again, slowly, before concluding anything.
			failedReads++
			wait = s.retryEvery
		case unitRunning(p["ActiveState"]):
			failedReads = 0
		default:
			failedReads = unitReadAttempts
		}
		if failedReads >= unitReadAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return nil, "", false
		case <-time.After(wait):
		}
	}
	// The unit is gone. The runner may have written its last word between the
	// two reads above.
	st, err := runfile.ReadState(statePath)
	switch {
	case err == nil && st.Final():
		return st, "", true
	case err == nil:
		reason := "the runner stopped before it finished"
		if outcome, found, oerr := s.sd.LastRunOutcome(ctx, unit, started); oerr == nil && found && outcome != "success" {
			reason += " (unit result " + outcome + ")"
		}
		return st, reason, true
	}
	return nil, "", true
}

// settle turns what the runner left into a result, a message and items.
// interrupted, when set, is why the runner did not finish: the run is then a
// failure, or cancelled when the operator stopped it, and its unfinished
// items are closed.
func (s *Service) settle(backupID int64, st *runfile.State, interrupted string) (result, msg string, items []runfile.Item) {
	result, msg = st.Result, st.Error
	items = make([]runfile.Item, len(st.Items))
	copy(items, st.Items)
	if interrupted != "" {
		s.mu.Lock()
		stopped := s.cancelled[backupID]
		s.mu.Unlock()
		result, msg = ResultFailure, interrupted
		open := runfile.ResultSkipped
		if stopped {
			result, msg, open = ResultCancelled, "the run was stopped", runfile.ResultCancelled
		}
		for i := range items {
			if items[i].Result == runfile.ResultPending || items[i].Result == runfile.ResultRunning {
				items[i].Result = open
			}
		}
	}
	switch result {
	case ResultSuccess, ResultPartial, ResultFailure, ResultCancelled:
	default:
		result = ResultFailure
	}
	if msg == "" && result != ResultSuccess {
		msg = summarize(items)
	}
	return result, msg, items
}

// finishFromState records what the runner left as the run's outcome.
func (s *Service) finishFromState(ctx context.Context, run store.BackupRun, st *runfile.State, interrupted string) {
	var id int64
	if run.BackupID != nil {
		id = *run.BackupID
	}
	result, msg, items := s.settle(id, st, interrupted)
	s.finish(ctx, run, result, msg, items)
}

// summarize names what went wrong in a run that gave no error of its own.
func summarize(items []runfile.Item) string {
	var failed []string
	for _, it := range items {
		if it.Result != runfile.ResultFailure && it.Result != runfile.ResultPartial {
			continue
		}
		name := it.Label
		if it.Kind == runfile.ItemDestination {
			name = it.Destination
		} else {
			name += " to " + it.Destination
		}
		failed = append(failed, name)
	}
	switch len(failed) {
	case 0:
		return "the run did not finish"
	case 1:
		return failed[0] + " failed"
	case 2, 3:
		return strings.Join(failed, ", ") + " failed"
	}
	return fmt.Sprintf("%s and %d more failed", strings.Join(failed[:2], ", "), len(failed)-2)
}

// finish deletes the run's snapshots, writes the run's steps, result and items,
// sweeps leftover snapshots, opens or resolves the backup's problem, sends the
// healthcheck ping and removes the run's files. The poll is over, so a daemon
// stopping now must not cancel any of it.
func (s *Service) finish(ctx context.Context, run store.BackupRun, result, msg string, items []runfile.Item) {
	ctx = context.WithoutCancel(ctx)
	steps := s.loadSteps(ctx, run.ID)
	if cp := findStep(steps, BackupStepCopy); cp != nil && (cp.Result == BackupStepRunning || cp.Result == BackupStepPending) {
		end := s.now()
		cp.FinishedAt = &end
		cp.Result = stepResultFromRun(result)
		if result != ResultSuccess && result != ResultCancelled {
			cp.Error = msg
		}
	}
	snStep := findStep(steps, BackupStepSnapshots)
	hadSnapshots := snStep != nil && snStep.Count > 0
	if cleanup := s.cleanupRunSnapshots(ctx, run.ID, hadSnapshots); cleanup != nil {
		upsertStep(&steps, *cleanup)
	}
	s.runAfterHooks(ctx, run)
	var files, bytes int64
	for _, it := range items {
		if it.Kind == runfile.ItemFolder {
			files += it.Files
			bytes += it.Bytes
		}
	}
	fin := s.now().UnixMilli()
	err := s.st.Tx(ctx, func(q *store.Queries) error {
		if err := q.DeleteBackupRunItems(ctx, run.ID); err != nil {
			return err
		}
		for i, it := range items {
			destID := it.DestinationID
			if err := q.InsertBackupRunItem(ctx, store.InsertBackupRunItemParams{
				RunID: run.ID, Kind: it.Kind, DestinationID: &destID, DestinationName: it.Destination,
				Label: it.Label, Path: it.Path, Position: int64(i), Result: it.Result, Files: it.Files, Bytes: it.Bytes,
				StartedAt: unixMs(it.StartedAt), FinishedAt: unixMs(it.FinishedAt), Error: it.Error, Note: it.Note,
			}); err != nil {
				return err
			}
		}
		if err := q.UpdateBackupRunSteps(ctx, store.UpdateBackupRunStepsParams{
			Steps: encodeSteps(steps), ID: run.ID,
		}); err != nil {
			return err
		}
		return q.FinishBackupRun(ctx, store.FinishBackupRunParams{
			FinishedAt: &fin, Result: result, Error: msg, Files: files, Bytes: bytes, ID: run.ID,
		})
	})
	if err != nil {
		s.log.Error("failed to record backup result", "backup", run.BackupName, "run_id", run.ID, "error", err)
	} else {
		_ = os.Remove(s.statePath(run.ID))
	}
	for _, it := range items {
		if it.Kind == runfile.ItemDestination && it.Summary != nil && it.DestinationID != 0 {
			if serr := s.saveDestinationSummary(ctx, it.DestinationID, serversFromRunfile(*it.Summary)); serr != nil {
				s.log.Warn("save destination summary after run", "destination", it.Destination, "error", serr)
			}
		}
	}
	_ = os.RemoveAll(s.runDir(run.ID))
	s.sweepSnapshots(ctx, run.ID)
	s.log.Info("backup run finished", "backup", run.BackupName, "run_id", run.ID, "result", result, "error", msg)
	if run.BackupID == nil || result == ResultUnknown {
		return // an unknown outcome leaves the problem as it is
	}
	if result == ResultCancelled {
		// Somebody stopped it: that is not a failed backup. The problem stays
		// as it was, the healthcheck gets no ping (it alerts by itself when no
		// later run succeeds in time), and the stop is told once.
		s.notifyStopped(ctx, *run.BackupID, run.ID, run.BackupName)
		return
	}
	problem := ""
	if result != ResultSuccess {
		problem = msg
	}
	s.notifyResult(ctx, *run.BackupID, run.ID, run.BackupName, problem)
	if b, err := s.q.GetBackup(ctx, *run.BackupID); err == nil && b.HealthcheckUrl != "" && s.hc != nil {
		url := b.HealthcheckUrl
		if result != ResultSuccess {
			url += "/fail"
		}
		s.hc.Ping(ctx, url)
	}
}

func unixMs(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	v := t.UnixMilli()
	return &v
}

// notifyResult opens the backup's problem with detail, or resolves it when
// detail is empty. The problem links to the run when there is one (runID 0:
// the backup's page).
func (s *Service) notifyResult(ctx context.Context, id, runID int64, name, detail string) {
	if s.notify == nil || s.jobsService() != nil {
		return
	}
	var err error
	if detail != "" {
		_, err = s.notify.Report(ctx, notifications.Problem{
			Key: problemKey(id), Title: "Backup failed: " + name, Detail: detail, Path: backupPath(id, runID), Event: "backup.failed",
			Code: notifications.CodeBackupFailed, Fields: notifications.Fields{"backup": name, "error": detail},
		})
	} else {
		_, err = s.notify.Resolve(ctx, problemKey(id))
	}
	if err != nil {
		s.log.Warn("failed to send backup notification", "backup", name, "error", err)
	}
}

// notifyStopped tells, as information, that a run was stopped.
func (s *Service) notifyStopped(ctx context.Context, id, runID int64, name string) {
	if s.notify == nil || s.jobsService() != nil {
		return
	}
	if _, err := s.notify.Send(ctx, notifications.Message{
		Severity: notifications.Info, Title: "Backup stopped: " + name,
		Body: "The run was stopped before it finished. Files already copied stay at the destination.",
		Path: backupPath(id, runID), Event: "backup.stopped", Key: fmt.Sprintf("backup-stopped:%d", id),
		Code: notifications.CodeBackupStopped, Fields: notifications.Fields{"backup": name},
	}); err != nil && !errors.Is(err, notifications.ErrNoChannels) {
		s.log.Warn("failed to send backup notification", "backup", name, "error", err)
	}
}

// backupPath is the dashboard page of a backup, opened on one of its runs.
func backupPath(id, runID int64) string {
	if runID == 0 {
		return fmt.Sprintf("/backups/%d", id)
	}
	return fmt.Sprintf("/backups/%d?run=%d", id, runID)
}

func notificationFor(stack, body string, folders int) notifications.Message {
	return notifications.Message{
		Severity: notifications.Info, Title: "Not backed up: " + stack, Body: body,
		Path: "/backups", Event: "backup.coverage", Key: "backup-coverage:" + stack,
		Code: notifications.CodeBackupUncovered, Fields: notifications.Fields{"stack": stack, "folders": fmt.Sprint(folders)},
	}
}

// adoptRunning takes over the runs a previous daemon left running: each
// backup's newest one is watched to its end, the rest are unknown. Then it
// removes the working directories no run owns any more.
func (s *Service) adoptRunning(ctx context.Context) {
	rows, err := s.q.RunningBackupRuns(ctx)
	if err != nil {
		s.log.Warn("read backup runs left running", "error", err)
		return
	}
	live := s.adoptPreviews(ctx)
	for name := range s.adoptChecks(ctx) {
		live[name] = true
	}
	for i, run := range rows {
		if run.BackupID == nil || (i > 0 && rows[i-1].BackupID != nil && *rows[i-1].BackupID == *run.BackupID) {
			s.finish(ctx, run, ResultUnknown, errDaemonStopped.Error(), nil)
			continue
		}
		id := *run.BackupID
		s.mu.Lock()
		if _, busy := s.running[id]; busy {
			s.mu.Unlock()
			live[filepath.Base(s.runDir(run.ID))] = true
			continue
		}
		s.running[id] = run.ID
		s.runDone[id] = make(chan struct{})
		s.mu.Unlock()
		var destIDs []int64
		if targets, err := s.q.ListBackupTargetsOf(ctx, id); err == nil {
			for _, t := range targets {
				destIDs = append(destIDs, t.DestinationID)
			}
		}
		unlock := s.tryLockDestinations(destIDs)
		live[filepath.Base(s.runDir(run.ID))] = true
		s.log.Info("adopting a backup run the previous daemon left running", "backup", run.BackupName, "run_id", run.ID)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.release(id)
			defer unlock()
			s.watch(ctx, run)
		}()
	}
	ents, err := os.ReadDir(s.cfg.RunDir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !live[e.Name()] {
			if id, ok := snapshotRunIDFromName(e.Name()); ok && s.snapshotUnitActive(ctx, id) {
				continue
			}
			_ = os.RemoveAll(filepath.Join(s.cfg.RunDir, e.Name()))
		}
	}
	if ents, err := os.ReadDir(s.cfg.StateDir); err == nil {
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			if id, ok := snapshotRunIDFromName(e.Name()); ok && !s.snapshotUnitActive(ctx, id) {
				_ = os.Remove(filepath.Join(s.cfg.StateDir, e.Name()))
			}
		}
	}
}

func itemView(it runfile.Item) BackupRunItem {
	return BackupRunItem{
		Kind: BackupItemKind(it.Kind), Destination: it.Destination, Label: it.Label, Path: it.Path,
		Result: BackupItemResult(it.Result), Files: it.Files, Bytes: it.Bytes,
		StartedAt: it.StartedAt, FinishedAt: it.FinishedAt, Error: it.Error, Note: it.Note,
	}
}

// Run returns one run with its items. While it is in flight they, and the
// progress, come from the runner's state file.
func (s *Service) RunDetail(ctx context.Context, runID int64) (BackupRunDetail, error) {
	row, err := s.q.GetBackupRun(ctx, runID)
	if errors.Is(err, sql.ErrNoRows) {
		return BackupRunDetail{}, fmt.Errorf("%w: %d", ErrUnknownRun, runID)
	}
	if err != nil {
		return BackupRunDetail{}, err
	}
	out := BackupRunDetail{BackupRun: runView(row), Steps: decodeSteps(row.Steps), Items: []BackupRunItem{}}
	if row.Result == ResultRunning {
		st, err := runfile.ReadState(s.statePath(runID))
		if err != nil {
			return out, nil // preparing: no runner yet
		}
		for _, it := range st.Items {
			out.Items = append(out.Items, itemView(it))
			if it.Kind == runfile.ItemFolder {
				out.Files += it.Files
				out.Bytes += it.Bytes
			}
		}
		if p := st.Progress; p != nil && !st.Final() {
			out.Progress = &BackupProgress{
				Destination: p.Destination, Folder: p.Folder, BytesDone: p.BytesDone, BytesTotal: p.BytesTotal,
				FilesDone: p.FilesDone, FilesTotal: p.FilesTotal, Speed: p.Speed,
			}
		}
		return out, nil
	}
	items, err := s.q.ListBackupRunItems(ctx, runID)
	if err != nil {
		return BackupRunDetail{}, err
	}
	for _, it := range items {
		out.Items = append(out.Items, BackupRunItem{
			Kind: BackupItemKind(it.Kind), Destination: it.DestinationName, Label: it.Label, Path: it.Path,
			Result: BackupItemResult(it.Result), Files: it.Files, Bytes: it.Bytes,
			StartedAt: msPtr(it.StartedAt), FinishedAt: msPtr(it.FinishedAt), Error: it.Error, Note: it.Note,
		})
	}
	return out, nil
}

// Busy names the backups running now, for the operator to see before a
// reboot interrupts them.
func (s *Service) Busy(ctx context.Context) []string {
	rows, err := s.q.RunningBackupRuns(ctx)
	if err != nil {
		s.log.Warn("read running backup runs", "error", err)
		return nil
	}
	var out []string
	for _, r := range rows {
		out = append(out, "backup "+r.BackupName)
	}
	if checks, err := s.runningChecks(ctx); err == nil {
		for _, name := range checks {
			out = append(out, "backup "+name)
		}
	}
	if name := s.runningRestoreName(); name != "" {
		out = append(out, name)
	}
	return out
}

// stageResticMetadata writes /homelab/stack.json for each stack and
// /homelab/server.json for the server source into dir/stage, and returns the
// read-only bind mounts mapping each stack folder (from its bcachefs run
// snapshot or live directory) to its stable /stack/<folder-key> path inside
// the runner unit.
func (s *Service) stageResticMetadata(ctx context.Context, dir string, p *plan, snapSources map[stackFolderKey]snapSource, log *slog.Logger) []bindMount {
	var binds []bindMount
	takenAt := s.now().UTC()

	for i := range p.spec.Stacks {
		sk := &p.spec.Stacks[i]
		if sk.Fail != "" {
			continue
		}
		var meta stackStageMeta
		if i < len(p.stackMeta) {
			meta = p.stackMeta[i]
		}
		snap, err := s.buildStackSnapshot(ctx, sk.Name, meta.folders, meta.skipped, takenAt)
		if err != nil {
			log.Warn("build stack snapshot metadata failed", "stack", sk.Name, "error", err)
			sk.Fail = fmt.Sprintf("prepare stack metadata: %s", err)
			continue
		}
		raw, err := EncodeStackSnapshot(snap)
		if err != nil {
			sk.Fail = fmt.Sprintf("encode stack metadata: %s", err)
			continue
		}
		stageDir := filepath.Join(dir, "stage", "stacks", sk.Name)
		homelabDir := filepath.Join(stageDir, "homelab")
		stackDir := filepath.Join(stageDir, "stack")
		if err := os.MkdirAll(homelabDir, 0o700); err != nil {
			sk.Fail = fmt.Sprintf("stage stack metadata: %s", err)
			continue
		}
		if err := os.MkdirAll(stackDir, 0o700); err != nil {
			sk.Fail = fmt.Sprintf("stage stack directory root: %s", err)
			continue
		}
		if err := os.WriteFile(filepath.Join(homelabDir, "stack.json"), raw, 0o600); err != nil {
			sk.Fail = fmt.Sprintf("write stack metadata: %s", err)
			continue
		}
		sk.StageDir = stageDir

		for j := range sk.Folders {
			sf := &sk.Folders[j]
			if sf.Fail != "" || sf.Path == "" || sf.StageRel == "" {
				continue
			}
			dstDir := filepath.Join(stageDir, filepath.FromSlash(sf.StageRel))
			if ss, ok := snapSources[stackFolderKey{stackIdx: i, folderIdx: j}]; ok {
				if err := os.MkdirAll(dstDir, 0o700); err != nil {
					sf.Fail = fmt.Sprintf("stage directory %s: %s", sf.Key, err)
					continue
				}
				binds = append(binds, bindMount{src: ss.root, dst: dstDir, key: ss.key})
				for _, ns := range ss.nested {
					binds = append(binds, bindMount{
						src: ns.src,
						dst: filepath.Join(dstDir, ns.rel),
						key: ns.key,
					})
				}
				continue
			}
			livePath := filepath.Clean(sf.Path)
			if fi, err := os.Stat(livePath); err == nil && fi.IsDir() {
				if err := os.MkdirAll(dstDir, 0o700); err != nil {
					sf.Fail = fmt.Sprintf("stage directory %s: %s", sf.Key, err)
					continue
				}
				binds = append(binds, bindMount{src: livePath, dst: dstDir})
			}
		}
	}

	if p.spec.Server != nil && p.spec.Server.Fail == "" {
		srvSnap, err := s.buildServerSnapshot(ctx, takenAt)
		if err != nil {
			log.Warn("build server snapshot metadata failed", "error", err)
			p.spec.Server.Fail = fmt.Sprintf("prepare server metadata: %s", err)
		} else if raw, err := EncodeServerSnapshot(srvSnap); err != nil {
			p.spec.Server.Fail = fmt.Sprintf("encode server metadata: %s", err)
		} else {
			stageDir := filepath.Join(dir, "stage", "server")
			homelabDir := filepath.Join(stageDir, "homelab")
			if err := os.MkdirAll(homelabDir, 0o700); err != nil {
				p.spec.Server.Fail = fmt.Sprintf("stage server metadata: %s", err)
			} else if err := os.WriteFile(filepath.Join(homelabDir, "server.json"), raw, 0o600); err != nil {
				p.spec.Server.Fail = fmt.Sprintf("write server metadata: %s", err)
			} else {
				p.spec.Server.StageDir = stageDir
			}
		}
	}

	return binds
}

// runAfterHooks runs backup.after for each running stack in the backup that
// declares it, whether the backup succeeded or failed (D9).
func (s *Service) runAfterHooks(ctx context.Context, run store.BackupRun) {
	s.mu.Lock()
	hooks := s.runAfter[run.ID]
	delete(s.runAfter, run.ID)
	s.mu.Unlock()
	if s.stacks == nil {
		return
	}
	liveStacks, err := s.stacks.BackupFolders(ctx)
	if err != nil {
		s.log.Warn("read stacks for post-backup hooks", "backup", run.BackupName, "run_id", run.ID, "error", err)
		return
	}
	if len(hooks) == 0 && run.BackupID != nil {
		// Adopted run after daemon restart: recover the backup's stack sources.
		sources, err := s.q.ListBackupSourcesOf(ctx, *run.BackupID)
		if err != nil {
			return
		}
		seen := map[string]bool{}
		for _, src := range sources {
			if SourceKind(src.Kind) != SourceStack || seen[src.Stack] {
				continue
			}
			if st, ok := findStack(liveStacks, src.Stack); ok && st.After != "" {
				seen[src.Stack] = true
				hooks = append(hooks, afterHook{stack: st.Stack, unit: st.After})
			}
		}
	}
	for _, h := range hooks {
		st, ok := findStack(liveStacks, h.stack)
		if !ok || !st.Running {
			continue
		}
		s.log.Info("running the stack's post-backup unit", "backup", run.BackupName, "run_id", run.ID, "stack", h.stack, "unit", h.unit)
		if err := s.stacks.RunAfter(ctx, h.stack, h.unit); err != nil {
			s.log.Warn("post-backup unit failed", "backup", run.BackupName, "run_id", run.ID, "stack", h.stack, "unit", h.unit, "error", err)
		}
	}
}

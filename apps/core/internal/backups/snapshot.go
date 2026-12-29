package backups

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/store"
)

// oneOffSnapshotMinID separates one-off stack snapshot run ids from real
// backup run ids (SQLite autoincrement). One-off ids start from the clock.
const oneOffSnapshotMinID int64 = 1 << 60

func snapshotUnitName(runID int64) string {
	return fmt.Sprintf("homelab-backup-snapshot-%d.service", runID)
}

func (s *Service) snapshotRunDir(runID int64) string {
	return filepath.Join(s.cfg.RunDir, fmt.Sprintf("snapshot-%d", runID))
}

func (s *Service) snapshotStatePath(runID int64) string {
	return filepath.Join(s.cfg.StateDir, fmt.Sprintf("snapshot-%d.json", runID))
}

// snapshotRunIDFromName reads snapshot-<id> or snapshot-<id>.json.
func snapshotRunIDFromName(name string) (int64, bool) {
	base := strings.TrimSuffix(name, ".json")
	rest, ok := strings.CutPrefix(base, "snapshot-")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id < oneOffSnapshotMinID {
		return 0, false
	}
	return id, true
}

// snapshotUnitActive reports whether a one-off snapshot's transient unit is
// still running. When systemd cannot be asked, it answers true so cleanup never
// deletes a snapshot the runner may still be reading.
func (s *Service) snapshotUnitActive(ctx context.Context, runID int64) bool {
	if s.sd == nil {
		return true
	}
	unit := snapshotUnitName(runID)
	p := s.sd.PropsUnix(ctx, []string{unit}, "Id", "ActiveState")[unit]
	if p == nil {
		return true
	}
	return unitRunning(p["ActiveState"])
}

// StackSnapshotDestination returns the name of the ready restic destination a
// Reset App Data snapshot would use, or "" when none is configured. An enabled
// backup that includes stack picks its first ready restic destination; else
// the first ready restic destination by name is used.
func (s *Service) StackSnapshotDestination(ctx context.Context, stack string) (string, error) {
	row, err := s.snapshotDestination(ctx, stack)
	if err != nil {
		return "", err
	}
	return row.Name, nil
}

// TakeStackSnapshot makes one restic snapshot of stack's declared data folders
// with the backup runner, without a backup configuration or run record. It
// returns the snapshot id. The snapshot uses the destination chosen by
// StackSnapshotDestination and never prunes older snapshots.
func (s *Service) TakeStackSnapshot(ctx context.Context, stack string) (string, error) {
	row, err := s.snapshotDestination(ctx, stack)
	if err != nil {
		return "", err
	}
	if row.ID == 0 {
		return "", fmt.Errorf("%w: no ready restic backup destination is configured", ErrNotReady)
	}
	// Resolve the stack's folders now rather than from the backup cache.
	s.mu.Lock()
	s.folders = nil
	s.mu.Unlock()
	p, err := s.buildPlanFor(ctx, store.Backup{Name: "reset-app-data"},
		[]store.BackupTarget{{DestinationID: row.ID}},
		[]store.BackupSource{{Kind: string(SourceStack), Stack: stack, SkipFolders: "[]", Excludes: "[]"}})
	if err != nil {
		return "", err
	}
	if len(p.spec.Stacks) != 1 {
		return "", fmt.Errorf("the snapshot plan has %d stack sources, want 1", len(p.spec.Stacks))
	}
	sk := &p.spec.Stacks[0]
	if sk.Fail != "" {
		return "", fmt.Errorf("%w: %s", ErrNotReady, sk.Fail)
	}
	// A one-off snapshot keeps every older snapshot at the destination.
	for i := range p.spec.Destinations {
		p.spec.Destinations[i].Keep = runfile.Keep{}
	}

	unlock, err := s.lockDestinations(ctx, []int64{row.ID})
	if err != nil {
		return "", err
	}
	defer unlock()

	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return "", ErrShuttingDown
	}
	s.snapshotSeq++
	runID := s.snapshotSeq
	s.oneOffRuns[runID] = true
	s.mu.Unlock()
	p.spec.RunID = runID
	var steps []BackupRunStep
	var takenCount int
	defer func() {
		cleanupCtx := context.WithoutCancel(ctx)
		s.cleanupRunSnapshots(cleanupCtx, runID, takenCount > 0)
		s.runOneOffAfterHooks(cleanupCtx, p.afters, stack)
		_ = os.RemoveAll(s.snapshotRunDir(runID))
		_ = os.Remove(s.snapshotStatePath(runID))
		s.mu.Lock()
		delete(s.oneOffRuns, runID)
		s.mu.Unlock()
	}()

	log := s.log.With("stack", stack, "destination", row.Name)
	for _, pr := range p.prepares {
		if !pr.running || s.stacks == nil {
			sk.Note = "the stack was stopped, so its prepare step did not run"
			continue
		}
		log.Info("running the stack's prepare unit", "unit", pr.unit)
		if err := s.stacks.RunPrepare(ctx, pr.stack, pr.unit); err != nil {
			return "", fmt.Errorf("the prepare step %s failed: %w", pr.unit, err)
		}
	}

	binds, snapSources, _, taken, cancelled := s.prepareSnapshots(ctx, runID, p, &steps, log)
	takenCount = taken
	if cancelled || ctx.Err() != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("the snapshot was stopped")
	}
	dir := s.snapshotRunDir(runID)
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if p.hasRestic {
		stageBinds := s.stageResticMetadata(ctx, dir, p, snapSources, log)
		binds = dedupeAndSortBinds(append(binds, stageBinds...))
	}
	if sk.Fail != "" {
		return "", fmt.Errorf("the snapshot could not be prepared: %s", sk.Fail)
	}
	for _, sf := range sk.Folders {
		if sf.Fail != "" {
			return "", fmt.Errorf("the snapshot folder %s failed: %s", sf.Label, sf.Fail)
		}
	}
	p.spec.WorkDir = dir
	specPath := filepath.Join(dir, "spec.json")
	if err := runfile.WriteSpec(specPath, p.spec); err != nil {
		return "", err
	}
	statePath := s.snapshotStatePath(runID)
	_ = os.Remove(statePath)
	unit := snapshotUnitName(runID)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	_, launchErr := s.launchWithCaps(runCtx, unit, "Homelab stack snapshot: "+stack, specPath, statePath,
		p.write, binds, "CAP_DAC_READ_SEARCH", true, "--mode", p.spec.EffectiveMode())
	if runCtx.Err() != nil {
		_ = s.stopUnit(context.WithoutCancel(ctx), unit)
		return "", runCtx.Err()
	}
	st, readErr := runfile.ReadState(statePath)
	if readErr != nil {
		msg := "the snapshot left no result"
		if launchErr != nil {
			msg = "the snapshot could not run: " + launchErr.Error()
		}
		return "", errors.New(msg)
	}
	if st.Result != runfile.ResultSuccess {
		msg := st.Error
		if msg == "" {
			msg = fmt.Sprintf("snapshot ended %s", st.Result)
		}
		return "", fmt.Errorf("the snapshot did not succeed: %s", msg)
	}
	for _, it := range st.Items {
		if it.Kind != runfile.ItemFolder || it.Label != stack || it.SnapshotID == "" {
			continue
		}
		log.Info("stack snapshot taken on demand", "snapshot_id", it.SnapshotID)
		return it.SnapshotID, nil
	}
	return "", errors.New("the snapshot left no snapshot id")
}

// snapshotDestination picks the restic destination a one-off stack snapshot
// uses. Zero ID and nil error means none is configured.
func (s *Service) snapshotDestination(ctx context.Context, stack string) (store.BackupDestination, error) {
	rows, err := s.q.ListBackupDestinations(ctx)
	if err != nil {
		return store.BackupDestination{}, err
	}
	ready := map[int64]store.BackupDestination{}
	for _, row := range rows {
		if row.Kind == string(KindRestic) && destinationReady(row) {
			ready[row.ID] = row
		}
	}
	if len(ready) == 0 {
		return store.BackupDestination{}, nil
	}
	backups, err := s.q.ListBackups(ctx)
	if err != nil {
		return store.BackupDestination{}, err
	}
	sources, err := s.q.ListBackupSources(ctx)
	if err != nil {
		return store.BackupDestination{}, err
	}
	targets, err := s.q.ListBackupTargets(ctx)
	if err != nil {
		return store.BackupDestination{}, err
	}
	hasStack := map[int64]bool{}
	for _, src := range sources {
		if SourceKind(src.Kind) == SourceStack && src.Stack == stack {
			hasStack[src.BackupID] = true
		}
	}
	for _, b := range backups {
		if !b.Enabled || !hasStack[b.ID] {
			continue
		}
		for _, t := range targets {
			if t.BackupID == b.ID {
				if row, ok := ready[t.DestinationID]; ok {
					return row, nil
				}
			}
		}
	}
	// rows are ordered by name.
	for _, row := range rows {
		if _, ok := ready[row.ID]; ok {
			return row, nil
		}
	}
	return store.BackupDestination{}, nil
}

// runOneOffAfterHooks starts the stack's post-snapshot unit, as a backup run
// does, only while the stack is still running.
func (s *Service) runOneOffAfterHooks(ctx context.Context, hooks []afterHook, stack string) {
	if len(hooks) == 0 || s.stacks == nil {
		return
	}
	list, err := s.stacks.BackupFolders(ctx)
	if err != nil {
		s.log.Warn("read stacks for post-snapshot hooks", "stack", stack, "error", err)
		return
	}
	raw, ok := findStack(list, stack)
	if !ok || !raw.Running {
		return
	}
	for _, h := range hooks {
		if err := s.stacks.RunAfter(ctx, h.stack, h.unit); err != nil {
			s.log.Warn("post-snapshot unit failed", "stack", h.stack, "unit", h.unit, "error", err)
		}
	}
}

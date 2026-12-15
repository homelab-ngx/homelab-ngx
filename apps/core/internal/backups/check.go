package backups

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"

	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

// repoCheckEvery is how often each restic destination checks its repository.
const repoCheckEvery = 7 * 24 * time.Hour

func destCheckKey(id int64) string { return fmt.Sprintf("backup-dest-check:%d", id) }

func checkUnitName(destID int64) string {
	return fmt.Sprintf("homelab-backup-check-%d.service", destID)
}

func (s *Service) checkStatePath(destID int64) string {
	return filepath.Join(s.cfg.StateDir, fmt.Sprintf("check-%d.json", destID))
}

func (s *Service) checkDir(destID int64) string {
	return filepath.Join(s.cfg.RunDir, fmt.Sprintf("check-%d", destID))
}

// destLockChan returns the 1-slot semaphore channel guarding destination id.
func (s *Service) destLockChan(id int64) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.destLocks[id]
	if !ok {
		ch = make(chan struct{}, 1)
		s.destLocks[id] = ch
	}
	return ch
}

// lockDestinations acquires the locks for ids in ascending id order so callers
// that share multiple destinations cannot deadlock. The returned unlock
// function is idempotent.
func (s *Service) lockDestinations(ctx context.Context, ids []int64) (func(), error) {
	sorted := uniqueSorted(ids)
	acquired := make([]chan struct{}, 0, len(sorted))
	release := func(chs []chan struct{}) {
		for _, ch := range chs {
			<-ch
		}
	}
	for _, id := range sorted {
		ch := s.destLockChan(id)
		select {
		case ch <- struct{}{}:
			acquired = append(acquired, ch)
		case <-ctx.Done():
			release(acquired)
			return nil, ctx.Err()
		}
	}
	var once sync.Once
	return func() { once.Do(func() { release(acquired) }) }, nil
}

// tryLockDestinations acquires whichever destination locks are currently free
// without blocking. Used when adopting in-flight units at daemon startup so
// startup never stalls even if two legacy units share a destination.
func (s *Service) tryLockDestinations(ids []int64) func() {
	sorted := uniqueSorted(ids)
	acquired := make([]chan struct{}, 0, len(sorted))
	for _, id := range sorted {
		ch := s.destLockChan(id)
		select {
		case ch <- struct{}{}:
			acquired = append(acquired, ch)
		default:
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for _, ch := range acquired {
				<-ch
			}
		})
	}
}

func uniqueSorted(ids []int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}

func checkView(row *store.BackupDestinationCheck) *DestinationCheck {
	if row == nil {
		return nil
	}
	return &DestinationCheck{
		StartedAt:  ms(row.StartedAt),
		FinishedAt: msPtr(row.FinishedAt),
		Result:     DestinationCheckResult(row.Result),
		Error:      row.Error,
	}
}

// CheckDestination starts a repository check (restic check --read-data-subset=5%)
// on a restic destination in the backup slice while holding the destination's lock.
func (s *Service) CheckDestination(ctx context.Context, id int64) (DestinationCheck, error) {
	if s.jobsService() != nil {
		return s.enqueueCheckDestinationJob(ctx, id, false)
	}
	return s.checkDestinationDirect(ctx, id)
}

func (s *Service) checkDestinationDirect(ctx context.Context, id int64) (DestinationCheck, error) {
	row, err := s.destination(ctx, id)
	if err != nil {
		return DestinationCheck{}, err
	}
	if row.Kind != string(KindRestic) {
		return DestinationCheck{}, invalid("invalid_destination", "only a restic destination can be checked")
	}
	if !destinationReady(row) {
		return DestinationCheck{}, fmt.Errorf("%w: confirm that the password of %s is saved first", ErrNotReady, row.Name)
	}
	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return DestinationCheck{}, ErrShuttingDown
	}
	if s.checking[id] {
		s.mu.Unlock()
		return DestinationCheck{}, fmt.Errorf("%w: %s", ErrAlreadyRunning, row.Name)
	}
	s.checking[id] = true
	s.checkDone[id] = make(chan struct{})
	base := s.base
	s.mu.Unlock()

	started := s.now()
	if err := s.q.StartBackupDestinationCheck(base, store.StartBackupDestinationCheckParams{
		DestinationID: id, StartedAt: started.UnixMilli(),
	}); err != nil {
		s.releaseCheck(id)
		return DestinationCheck{}, fmt.Errorf("record destination check: %w", err)
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.releaseCheck(id)
		unlock, name, ok := s.startCheck(base, id, row.Name)
		if unlock != nil {
			defer unlock()
		}
		if ok {
			s.watchCheck(base, id, name, started)
		}
	}()
	return DestinationCheck{StartedAt: started.UTC(), Result: DestinationCheckRunning}, nil
}

func (s *Service) releaseCheck(id int64) {
	s.mu.Lock()
	delete(s.checking, id)
	delete(s.checkCancel, id)
	delete(s.checkStopped, id)
	if ch, ok := s.checkDone[id]; ok {
		close(ch)
		delete(s.checkDone, id)
	}
	s.mu.Unlock()
}

// startCheck acquires the destination's lock and launches the runner in
// check-repo mode. It returns the lock release function, the current
// destination name, and whether a unit was launched to watch.
func (s *Service) startCheck(ctx context.Context, id int64, name string) (func(), string, bool) {
	checkCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	if s.goingDown || s.checkStopped[id] {
		s.mu.Unlock()
		cancel()
		s.finishCheck(ctx, id, name, ResultCancelled, "the check was stopped")
		return nil, name, false
	}
	s.checkCancel[id] = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.checkCancel, id)
		s.mu.Unlock()
	}()

	unlock, err := s.lockDestinations(checkCtx, []int64{id})
	if err != nil {
		if ctx.Err() != nil {
			// Daemon stopping before the unit ever started: leave running or
			// record unknown so adoption does not hunt for a unit that never ran.
			s.finishCheck(ctx, id, name, ResultUnknown, errDaemonStopped.Error())
			return nil, name, false
		}
		s.finishCheck(ctx, id, name, ResultCancelled, "the check was stopped")
		return nil, name, false
	}

	s.mu.Lock()
	stopped := s.goingDown || s.checkStopped[id] || checkCtx.Err() != nil
	s.mu.Unlock()
	if stopped {
		s.finishCheck(ctx, id, name, ResultCancelled, "the check was stopped")
		return unlock, name, false
	}

	row, err := s.destination(checkCtx, id)
	if err != nil {
		if errors.Is(err, ErrUnknownDestination) {
			return unlock, name, false
		}
		s.finishCheck(ctx, id, name, ResultFailure, err.Error())
		return unlock, name, false
	}
	name = row.Name
	d, write, err := s.destinationSpec(row)
	if err != nil {
		s.finishCheck(ctx, id, name, ResultFailure, err.Error())
		return unlock, name, false
	}
	dir := s.checkDir(id)
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.finishCheck(ctx, id, name, ResultFailure, "the check could not be prepared: "+err.Error())
		return unlock, name, false
	}
	spec := &runfile.Spec{
		Version: runfile.Version, Backup: "check", Mode: runfile.ModeCheckRepo, WorkDir: dir, CacheDir: s.cfg.CacheDir,
		Destinations: []runfile.Destination{d},
	}
	specPath := filepath.Join(dir, "spec.json")
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		_ = os.RemoveAll(dir)
		s.finishCheck(ctx, id, name, ResultFailure, "the check could not be prepared: "+err.Error())
		return unlock, name, false
	}
	_ = os.Remove(s.checkStatePath(id))
	lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), launchTimeout)
	defer lcancel()
	unit := checkUnitName(id)
	if _, err := s.launch(lctx, unit, "Homelab backup check: "+name, specPath, s.checkStatePath(id), write, nil, false, "--mode", runfile.ModeCheckRepo); err != nil {
		_ = os.RemoveAll(dir)
		s.finishCheck(ctx, id, name, ResultFailure, "the check could not be started: "+err.Error())
		return unlock, name, false
	}
	s.mu.Lock()
	down := s.goingDown || s.checkStopped[id]
	s.mu.Unlock()
	if down {
		_ = s.stopUnit(context.WithoutCancel(ctx), unit)
	}
	s.log.Info("backup destination check started", "destination", name, "unit", unit)
	return unlock, name, true
}

// watchCheck follows a launched repository check to its end and records the
// outcome. If ctx ends first the row stays running for the next daemon to adopt.
func (s *Service) watchCheck(ctx context.Context, id int64, name string, started time.Time) {
	st, interrupted, done := s.await(ctx, checkUnitName(id), s.checkStatePath(id), started)
	switch {
	case !done:
	case st == nil:
		s.finishCheck(ctx, id, name, ResultUnknown, errDaemonStopped.Error())
	default:
		result, msg := s.settleCheck(id, st, interrupted)
		s.finishCheck(ctx, id, name, result, msg)
	}
}

func (s *Service) settleCheck(id int64, st *runfile.State, interrupted string) (string, string) {
	if interrupted != "" {
		s.mu.Lock()
		stopped := s.checkStopped[id] || s.goingDown
		s.mu.Unlock()
		if stopped {
			return ResultCancelled, "the check was stopped"
		}
		return ResultFailure, interrupted
	}
	switch st.Result {
	case ResultSuccess:
		return ResultSuccess, ""
	case ResultCancelled:
		return ResultCancelled, "the check was stopped"
	default:
		for _, it := range st.Items {
			if it.Kind == runfile.ItemDestination && it.Error != "" {
				return ResultFailure, it.Error
			}
		}
		if st.Error != "" {
			return ResultFailure, st.Error
		}
		return ResultFailure, "the repository check failed"
	}
}

func (s *Service) finishCheck(ctx context.Context, id int64, name, result, msg string) {
	ctx = context.WithoutCancel(ctx)
	fin := s.now().UnixMilli()
	err := s.q.FinishBackupDestinationCheck(ctx, store.FinishBackupDestinationCheckParams{
		FinishedAt: &fin, Result: result, Error: msg, DestinationID: id,
	})
	if err != nil {
		s.log.Error("failed to record destination check", "destination", name, "error", err)
	} else {
		_ = os.Remove(s.checkStatePath(id))
	}
	_ = os.RemoveAll(s.checkDir(id))
	s.log.Info("backup destination check finished", "destination", name, "result", result, "error", msg)
	switch result {
	case ResultSuccess:
		s.notifyCheckResult(ctx, id, name, "")
	case ResultFailure:
		s.notifyCheckResult(ctx, id, name, msg)
	}
}

func (s *Service) notifyCheckResult(ctx context.Context, id int64, name, detail string) {
	if s.notify == nil || s.jobsService() != nil {
		return
	}
	var err error
	if detail != "" {
		_, err = s.notify.Report(ctx, notifications.Problem{
			Key: destCheckKey(id), Title: "Backup repository check failed: " + name, Detail: detail,
			Path: "/backups#destinations", Event: "backup.check_failed",
			Code: notifications.CodeBackupCheckFailed, Fields: notifications.Fields{"destination": name, "error": detail},
		})
	} else {
		_, err = s.notify.Resolve(ctx, destCheckKey(id))
	}
	if err != nil {
		s.log.Warn("failed to send destination check notification", "destination", name, "error", err)
	}
}

// adoptChecks takes over repository checks a previous daemon left running and
// returns the names of their working directories.
func (s *Service) adoptChecks(ctx context.Context) map[string]bool {
	live := map[string]bool{}
	rows, err := s.q.RunningBackupDestinationChecks(ctx)
	if err != nil {
		s.log.Warn("read destination checks left running", "error", err)
		return live
	}
	for _, row := range rows {
		id := row.DestinationID
		dest, err := s.destination(ctx, id)
		if err != nil {
			continue
		}
		live[filepath.Base(s.checkDir(id))] = true
		s.mu.Lock()
		if s.checking[id] {
			s.mu.Unlock()
			continue
		}
		s.checking[id] = true
		s.checkDone[id] = make(chan struct{})
		s.mu.Unlock()
		unlock := s.tryLockDestinations([]int64{id})
		s.log.Info("adopting a backup destination check the previous daemon left running", "destination", dest.Name)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.releaseCheck(id)
			defer unlock()
			s.watchCheck(ctx, id, dest.Name, time.UnixMilli(row.StartedAt))
		}()
	}
	return live
}

// dueCheckDestinations returns the IDs of confirmed restic destinations whose
// last check (or creation/confirmation, if never checked) is at least
// repoCheckEvery old.
func (s *Service) dueCheckDestinations(ctx context.Context) []int64 {
	dests, err := s.q.ListBackupDestinations(ctx)
	if err != nil {
		s.log.Warn("check schedule: read destinations", "error", err)
		return nil
	}
	checks, err := s.q.ListBackupDestinationChecks(ctx)
	if err != nil {
		s.log.Warn("check schedule: read destination checks", "error", err)
		return nil
	}
	byDest := make(map[int64]store.BackupDestinationCheck, len(checks))
	for _, c := range checks {
		byDest[c.DestinationID] = c
	}
	now := s.now()
	var due []int64
	for _, d := range dests {
		if d.Kind != string(KindRestic) || !destinationReady(d) {
			continue
		}
		s.mu.Lock()
		busy := s.checking[d.ID]
		s.mu.Unlock()
		if busy {
			continue
		}
		var ref int64
		if chk, ok := byDest[d.ID]; ok {
			if chk.Result == ResultRunning {
				continue
			}
			ref = chk.StartedAt
			if chk.FinishedAt != nil {
				ref = *chk.FinishedAt
			}
		} else {
			ref = d.CreatedAt
			if d.PasswordConfirmedAt != nil && *d.PasswordConfirmedAt > ref {
				ref = *d.PasswordConfirmedAt
			}
		}
		if now.Sub(time.UnixMilli(ref)) >= repoCheckEvery {
			due = append(due, d.ID)
		}
	}
	return due
}

// checkDueDestinations starts a background sweep that checks each due restic
// destination one after another so scheduled checks do not saturate bandwidth.
func (s *Service) checkDueDestinations(ctx context.Context) {
	due := s.dueCheckDestinations(ctx)
	if len(due) == 0 {
		return
	}
	s.mu.Lock()
	if s.goingDown || s.checkSchedRunning {
		s.mu.Unlock()
		return
	}
	s.checkSchedRunning = true
	base := s.base
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			s.checkSchedRunning = false
			s.mu.Unlock()
		}()
		for _, id := range due {
			if base.Err() != nil {
				return
			}
			s.mu.Lock()
			down := s.goingDown
			s.mu.Unlock()
			if down {
				return
			}
			var err error
			if s.jobsService() != nil {
				_, err = s.enqueueCheckDestinationJob(base, id, true)
			} else {
				_, err = s.checkDestinationDirect(base, id)
			}
			if err != nil {
				if !errors.Is(err, ErrAlreadyRunning) && !errors.Is(err, ErrShuttingDown) {
					s.log.Warn("scheduled destination check not started", "destination_id", id, "error", err)
				}
				continue
			}
			s.mu.Lock()
			done := s.checkDone[id]
			s.mu.Unlock()
			if done != nil {
				select {
				case <-done:
				case <-base.Done():
					return
				}
			}
		}
	}()
}

// runningChecks returns the names of in-flight repository checks as
// "check <destination>" for shutdown orchestration.
func (s *Service) runningChecks(ctx context.Context) ([]string, error) {
	rows, err := s.q.RunningBackupDestinationChecks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		if d, err := s.q.GetBackupDestination(ctx, r.DestinationID); err == nil {
			out = append(out, "check "+d.Name)
		}
	}
	return out, nil
}

// haltCheck stops an in-flight destination check named "check <destination>".
func (s *Service) haltCheck(ctx context.Context, name string) (bool, error) {
	destName, ok := strings.CutPrefix(name, "check ")
	if !ok {
		return false, nil
	}
	rows, err := s.q.RunningBackupDestinationChecks(ctx)
	if err != nil {
		return true, err
	}
	var firstErr error
	for _, r := range rows {
		d, err := s.q.GetBackupDestination(ctx, r.DestinationID)
		if err != nil || d.Name != destName {
			continue
		}
		id := r.DestinationID
		s.mu.Lock()
		s.checkStopped[id] = true
		cancel := s.checkCancel[id]
		done := s.checkDone[id]
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if err := s.stopUnit(ctx, checkUnitName(id)); err != nil && firstErr == nil {
			firstErr = err
		}
		if done != nil {
			t := time.NewTimer(haltWatchWait)
			select {
			case <-done:
			case <-ctx.Done():
			case <-t.C:
			}
			t.Stop()
		}
	}
	return true, firstErr
}

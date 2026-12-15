package stacks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"filippo.io/age"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
)

// LockFile is the lock's name in the stacks state directory, which is inside
// the host's backups.
const LockFile = "stacks.lock.json"

// LockVersion is the lock format this daemon writes and reads.
const LockVersion = 1

// Lock and LockedStack alias the canonical wire/storage lock types in types.go.
type (
	Lock        = StackLock
	LockedStack = StackLockEntry
)

func (s *Service) lockPath() string { return filepath.Join(s.host.StateDir, LockFile) }

// CurrentLock is the lock of the installed stacks.
func (s *Service) CurrentLock(ctx context.Context) (Lock, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return Lock{}, err
	}
	l := Lock{Version: LockVersion, Stacks: []LockedStack{}}
	for _, r := range rows {
		if r.ApprovedRev == "" {
			continue
		}
		disabled, declined := storedEnabled(r)
		l.Stacks = append(l.Stacks, LockedStack{
			Name: r.Name, Label: r.Label, NixpkgsRev: r.NixpkgsRev, Nixpkgs: r.Nixpkgs, Source: r.Source, SSHKey: r.SshKey, Rev: r.ApprovedRev, URL: r.ApprovedUrl,
			Manifest: json.RawMessage(r.ApprovedManifest), MinVersion: r.ApprovedMinVersion, Subnet: r.Subnet, WantRunning: r.WantRunning != 0,
			Autostart: new(r.Autostart != 0), MaskedUnits: disabled, DeclinedGrants: declined, QuietUpdates: r.QuietUpdates,
		})
	}
	return l, nil
}

// writeLock rewrites the lock file when the installed stacks changed. A
// failure is logged, not returned: the operation that changed the stacks
// succeeded, and the next change or monitor pass writes the lock again.
func (s *Service) writeLock(ctx context.Context) {
	l, err := s.CurrentLock(ctx)
	if err == nil {
		var b []byte
		if b, err = json.MarshalIndent(l, "", "  "); err == nil {
			b = append(b, '\n')
			if old, rerr := os.ReadFile(s.lockPath()); rerr == nil && bytes.Equal(old, b) {
				return
			}
			// Readable by the operator's CLI: it names repos and commits,
			// no secrets.
			err = writeFile(s.lockPath(), string(b), 0o644)
		}
	}
	if err != nil {
		s.log.Warn("stack lock not written", "path", s.lockPath(), "error", err)
	}
}

// RestoreLockFile reads stacks.lock.json from the stacks state directory and
// restores the stacks it lists. start is as for Restore.
func (s *Service) RestoreLockFile(ctx context.Context, ageKey string, start []string) (StackRestoreResult, error) {
	b, err := os.ReadFile(s.lockPath())
	if errors.Is(err, fs.ErrNotExist) {
		return StackRestoreResult{}, httpx.NotFound("no_host_lock", "no %s found in the host's stacks state directory", LockFile)
	}
	if err != nil {
		return StackRestoreResult{}, fmt.Errorf("reading %s: %w", s.lockPath(), err)
	}
	var l Lock
	if err := json.Unmarshal(b, &l); err != nil {
		return StackRestoreResult{}, badLock("%v", err)
	}
	return s.Restore(ctx, l, ageKey, start)
}

// Restore puts back every locked stack that is not installed: the approved
// commit and grants as they were, whether it starts at boot and, when it is
// free, its subnet. When ageKey is given, variables.age files sealed to an
// old host's age key are re-sealed to this host's key for both newly
// restored and already installed stacks.
//
// The restored stacks named in start are started, whether or not they start
// at boot; a nil start starts every restored stack. An installed stack whose
// variables were re-sealed is started again when it was meant to run. The
// starts run one at a time, in the lock's order, each after the one before
// it has finished: a start builds the stack's approved commit, and many
// builds at once would starve the host.
func (s *Service) Restore(ctx context.Context, l Lock, ageKey string, start []string) (StackRestoreResult, error) {
	if l.Version != LockVersion {
		return StackRestoreResult{}, badLock("version %d is not supported (this daemon reads version %d)", l.Version, LockVersion)
	}
	var oldIDs []age.Identity
	if ageKey != "" {
		var err error
		oldIDs, err = agefile.ParseIdentities(ageKey)
		if err != nil {
			return StackRestoreResult{}, httpx.Unprocessable("invalid_age_key", "invalid age key: %v", err)
		}
	}
	res := StackRestoreResult{Restored: []string{}, Starting: []string{}, Resealed: []string{}, Skipped: map[string]string{}, Skips: []StackRestoreSkip{}}
	var toStart []string
	for _, e := range l.Stacks {
		if existing, gerr := s.st.Queries().GetStack(ctx, e.Name); gerr == nil {
			if len(oldIDs) > 0 {
				resealed, err := s.resealVarsFile(e.Name, oldIDs)
				if err != nil {
					res.skip(e.Name, SkipFailed, err)
					continue
				}
				if resealed {
					res.Resealed = append(res.Resealed, e.Name)
					if running, err := s.runningManifest(ctx, existing); err == nil && running.Present {
						_ = s.renderVars(ctx, e.Name, running)
					}
					s.refreshHostIDs(ctx, e.Name)
					if existing.WantRunning != 0 && !s.isRunning(ctx, e.Name) {
						toStart = append(toStart, e.Name)
					}
					continue
				}
			}
			res.skip(e.Name, SkipInstalled, nil)
			continue
		} else if !errors.Is(gerr, sql.ErrNoRows) {
			res.skip(e.Name, SkipFailed, gerr)
			continue
		}
		resealed, err := s.restoreOne(ctx, e, oldIDs)
		if err != nil {
			res.skip(e.Name, SkipFailed, err)
			continue
		}
		if resealed {
			res.Resealed = append(res.Resealed, e.Name)
		}
		res.Restored = append(res.Restored, e.Name)
		if start == nil || slices.Contains(start, e.Name) {
			toStart = append(toStart, e.Name)
		}
		s.log.Info("stack restored from the lock", "stack", e.Name, "rev", e.Rev)
	}
	s.writeLock(ctx)
	// Drop any links pointing at stacks that are not installed after the
	// restore, before starting the restored stacks.
	var checkLinks []string
	for _, n := range res.Restored {
		checkLinks = append(checkLinks, n)
	}
	for _, n := range res.Resealed {
		if !slices.Contains(checkLinks, n) {
			checkLinks = append(checkLinks, n)
		}
	}
	if dropped := s.pruneMissingLinks(ctx, checkLinks); len(dropped) > 0 {
		res.DroppedLinks = dropped
	}
	// What cannot start now is reported here; what can is queued.
	for _, name := range toStart {
		r, err := s.row(ctx, name)
		if err == nil {
			err = s.startCheck(ctx, name)(r)
		}
		if err != nil {
			code := SkipNotStarted
			if !slices.Contains(res.Restored, name) {
				code = SkipResealedNotStarted
			} else if werr := s.st.Queries().SetStackWantRunning(ctx, store.SetStackWantRunningParams{Name: name, Want: 1}); werr != nil {
				// It is still meant to run: a later restore that re-seals its
				// variables starts it.
				s.log.Warn("stack not marked to run", "stack", name, "error", werr)
			}
			res.skip(name, code, err)
			continue
		}
		res.Starting = append(res.Starting, name)
	}
	if len(res.Starting) > 0 {
		if len(res.Starting) >= 2 && s.jobsService() != nil {
			if job, jerr := s.enqueueBulkStackJob(ctx, JobActionBulkStart, slices.Clone(res.Starting), jobs.JobInitiator{}); jerr == nil {
				id := job.ID
				res.JobId = &id
				return res, nil
			}
		}
		s.mu.Lock()
		bg := s.ctx
		s.mu.Unlock()
		names := slices.Clone(res.Starting)
		s.restoreStarts.Add(1)
		go func() {
			defer s.restoreStarts.Done()
			s.startInTurn(bg, names)
		}()
	}
	return res, nil
}

// startInTurn starts the stacks one after another for a restore. A stack
// that is already running, or that has an operation of its own, is waited
// for and left as it is; one that does not start is reported the way a
// stack that does not start with the host is.
func (s *Service) startInTurn(ctx context.Context, names []string) {
	s.startsMu.Lock()
	defer s.startsMu.Unlock()
	for _, name := range names {
		if ctx.Err() != nil || s.waitOp(ctx, name) != nil {
			return
		}
		if _, err := s.row(ctx, name); err != nil || s.isRunning(ctx, name) {
			continue // removed, or started since
		}
		o, err := s.begin(name, opStart)
		if err != nil {
			continue
		}
		s.startWanted(ctx, o, name)
	}
}

func (s *Service) restoreOne(ctx context.Context, e LockedStack, oldIDs []age.Identity) (bool, error) {
	// The stack starts at boot as it did; a lock from before autostart has
	// want_running only. It does not want to run until its start comes up
	// in the restore's queue, so the monitor leaves it alone until then.
	auto := e.WantRunning
	if e.Autostart != nil {
		auto = *e.Autostart
	}
	return s.registerRestoredStack(ctx, restoredStackSpec{
		name:           e.Name,
		source:         e.Source,
		rev:            e.Rev,
		url:            e.URL,
		manifest:       e.Manifest,
		minVersion:     e.MinVersion,
		subnet:         e.Subnet,
		autostart:      auto,
		label:          e.Label,
		quietUpdates:   e.QuietUpdates,
		maskedUnits:    e.MaskedUnits,
		declinedGrants: e.DeclinedGrants,
		nixpkgs:        e.Nixpkgs,
		nixpkgsRev:     e.NixpkgsRev,
		sshKey:         e.SSHKey,
		oldIDs:         oldIDs,
	})
}

func badLock(f string, a ...any) *httpx.Problem {
	return httpx.Unprocessable("invalid_lock", "stack lock: "+f, a...)
}

// lockMinVersion is a lock entry's minimum version as the host stores it.
func lockMinVersion(v string) string {
	if v == "" {
		return minorVersion(0)
	}
	return v
}

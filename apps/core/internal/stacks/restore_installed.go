package stacks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/journal"
	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/store"
)

// installedRestoreSession holds the active s.ops[name] lease and the fresh
// staging state directory (<name>.restore) created beside an installed stack's
// resolved state directory, ready for the backup runner to extract data folders
// into <StagingDir>/root/... before Commit swaps it into place.
type installedRestoreSession struct {
	svc            *Service
	name           string
	stateDir       string // active state path (<parent>/<name>)
	stagingDir     string // fresh subvolume or dir (<parent>/<name>.restore)
	previousDir    string // where old state moves (<parent>/<name>.old)
	onSystem       bool
	hadOldState    bool
	wasRunning     bool
	autostart      bool
	spec           stackbackup.InstalledRestoreSpec
	parsedManifest Manifest
	op             *operation
	done           bool
}

func (p *installedRestoreSession) StagingDir() string  { return p.stagingDir }
func (p *installedRestoreSession) PreviousDir() string { return p.previousDir }
func (p *installedRestoreSession) Autostart() bool     { return p.autostart }

// InstalledRestoreInfo inspects whether stack name is installed and gathers
// its current state location, path variable values, previous-copy status and
// newer-commit check for a candidate snapshot.
func (s *Service) InstalledRestoreInfo(ctx context.Context, name, backupCommit string, backupTakenAt time.Time) (stackbackup.InstalledRestoreInfo, error) {
	r, err := s.st.Queries().GetStack(ctx, name)
	if err != nil {
		return stackbackup.InstalledRestoreInfo{}, nil
	}
	loc := s.resolveState(ctx, name)
	_, hasPrev := s.resolvePreviousCopy(ctx, name, loc)
	installedRev, _ := s.installedCommit(ctx, r)
	info := stackbackup.InstalledRestoreInfo{
		Installed:       true,
		StateDir:        loc.Path,
		OnSystem:        loc.OnSystem,
		HasPreviousCopy: hasPrev,
		Autostart:       r.Autostart != 0,
		Running:         s.isRunning(ctx, name),
		InstalledCommit: installedRev,
		PathValues:      map[string]string{},
	}
	if m, merr := s.folderManifest(ctx, r); merr == nil {
		ev := viewEnabledRow(r, m)
		if vars, _, verr := s.loadBinds(name); verr == nil {
			for _, v := range ev.effective.pathVars() {
				if val, src := resolve(v, vars, s.host.StateDir); src != SourceUnset {
					info.PathValues[v.Name] = val
				}
			}
		}
	}
	if err := s.CheckRestoreCommit(ctx, name, backupCommit, backupTakenAt, false); err != nil {
		var p *httpx.Problem
		if errors.As(err, &p) && p.Code == "newer_stack_version" {
			info.NewerCommit = true
		}
	}
	return info, nil
}

// PrepareInstalledRestore acquires the stack's s.ops lease, validates all
// preflight guards (previous copy, newer-commit check, storage availability,
// manifest readability), stops the stack if running, creates a fresh staging
// subvolume/folder beside the stack's resolved state directory, scaffolds its
// container root and prepares variables.age (keeping current settings by
// default or sealing restored ones when RestoreSettings is true).
//
// On any error, the stack's old state is untouched and the operation lease is
// released. Once returned, the caller must finish with Commit or Abort.
func (s *Service) PrepareInstalledRestore(ctx context.Context, spec stackbackup.InstalledRestoreSpec) (stackbackup.RestoreSession, error) {
	r, err := s.row(ctx, spec.Name)
	if err != nil {
		return nil, err
	}
	o, err := s.begin(ctx, spec.Name, opRestore)
	if err != nil {
		return nil, err
	}
	s.phase(o, "preparing restore")

	ok := false
	var retErr error
	defer func() {
		if !ok {
			s.finish(spec.Name, o, retErr)
		}
	}()

	if !spec.RestoreVersion {
		if err := s.invalid(ctx, r); err != nil {
			retErr = err
			return nil, err
		}
	}
	if s.frozen(ctx, spec.Name) {
		retErr = stackFrozen(spec.Name)
		return nil, retErr
	}

	target := s.resolveStateTarget(ctx, spec.Name)
	if target.readOnly {
		retErr = storageReadOnly(spec.Name, target.missingLabel)
		return nil, retErr
	}
	if target.missingArray != "" {
		retErr = storageUnavailable(spec.Name, target.missingLabel)
		return nil, retErr
	}
	stateDir, onSystem, hadOld := target.dir, target.onSystem, target.hadOld

	// D14: a second restore of a stack is refused while a previous copy exists.
	loc := s.resolveState(ctx, spec.Name)
	if _, hasPrev := s.resolvePreviousCopy(ctx, spec.Name, loc); hasPrev {
		retErr = httpx.Conflict("previous_copy_exists",
			"stack %q already has a previous copy; remove or swap it back before restoring again", spec.Name)
		return nil, retErr
	}

	// D13: data from a newer stack commit than installed is refused unless
	// Restore version is ticked.
	if err := s.CheckRestoreCommit(ctx, spec.Name, spec.Commit, spec.TakenAt, spec.RestoreVersion); err != nil {
		retErr = err
		return nil, err
	}

	// Validate restored version metadata before stopping or touching disk.
	var parsedManifest Manifest
	if spec.RestoreVersion {
		if strings.TrimSpace(spec.Commit) == "" || strings.TrimSpace(spec.URL) == "" {
			retErr = httpx.Unprocessable("invalid_snapshot",
				"snapshot for stack %q is missing commit or source URL needed for Restore version", spec.Name)
			return nil, retErr
		}
		m, merr := s.readStored(string(spec.Manifest), spec.MinVersion)
		if merr != nil {
			retErr = httpx.Unprocessable("manifest_too_new", "stack %q snapshot manifest: %v", spec.Name, merr)
			return nil, retErr
		}
		if err := hostUnitsClash(spec.Name, m); err != nil {
			retErr = err
			return nil, err
		}
		if spec.Nixpkgs != "" && !ValidNixpkgs(spec.Nixpkgs) {
			retErr = httpx.Unprocessable("invalid_snapshot", "nixpkgs %q is not a valid nixpkgs choice", spec.Nixpkgs)
			return nil, retErr
		}
		if spec.NixpkgsRev != "" && !commitRE.MatchString(spec.NixpkgsRev) {
			retErr = httpx.Unprocessable("invalid_snapshot", "nixpkgs_rev %q is not a valid commit", spec.NixpkgsRev)
			return nil, retErr
		}
		ev := viewEnabledRow(r, m)
		if err := s.grantClash(ctx, spec.Name, ev.effective.GrantEntries()); err != nil {
			retErr = err
			return nil, err
		}
		parsedManifest = m
	}

	wasRunning := s.isRunning(ctx, spec.Name)
	if wasRunning {
		if err := s.stop(ctx, o, spec.Name); err != nil {
			retErr = fmt.Errorf("stopping stack %q before restore: %w", spec.Name, err)
			return nil, retErr
		}
		if !s.isStopped(ctx, spec.Name) {
			retErr = httpx.Conflict("stop_failed", "stack %q did not stop before restore", spec.Name)
			return nil, retErr
		}
	}

	parent := filepath.Dir(stateDir)
	stagingDir := filepath.Join(parent, spec.Name+".restore")
	prevDir := filepath.Join(parent, spec.Name+".old")
	if exists(stagingDir) {
		if err := s.deleteStateDir(ctx, stagingDir, onSystem); err != nil {
			retErr = fmt.Errorf("cleaning stale staging folder %s: %w", stagingDir, err)
			return nil, retErr
		}
	}
	if err := s.createFreshStateDir(ctx, stagingDir, onSystem); err != nil {
		retErr = err
		return nil, err
	}
	cleanupStaging := true
	defer func() {
		if cleanupStaging {
			_ = s.deleteStateDir(context.WithoutCancel(ctx), stagingDir, onSystem)
		}
	}()

	if err := scaffoldContainerRoot(stagingDir); err != nil {
		retErr = fmt.Errorf("preparing restored container root: %w", err)
		return nil, retErr
	}

	// Prepare variables.age in the staging directory.
	if spec.RestoreSettings {
		vf := buildRestoredVarsFile(s.now().UnixMilli(), spec.Variables, spec.AddedFolders, spec.Egress, spec.PathOverrides)
		if len(vf.Variables) > 0 || len(vf.Folders) > 0 || len(vf.Egress) > 0 {
			s.varsMu.Lock()
			sealErr := s.sealVarsFileToDir(stagingDir, vf)
			s.varsMu.Unlock()
			if sealErr != nil {
				retErr = fmt.Errorf("writing restored variables for stack %q: %w", spec.Name, sealErr)
				return nil, retErr
			}
		}
	} else if hadOld {
		s.varsMu.Lock()
		copyErr := copyVarsFileIfExists(varsFileAt(stateDir), varsFileAt(stagingDir))
		s.varsMu.Unlock()
		if copyErr != nil {
			retErr = fmt.Errorf("preserving variables for stack %q: %w", spec.Name, copyErr)
			return nil, retErr
		}
	}

	s.phase(o, "restoring data")
	cleanupStaging = false
	ok = true
	return &installedRestoreSession{
		svc:            s,
		name:           spec.Name,
		stateDir:       stateDir,
		stagingDir:     stagingDir,
		previousDir:    prevDir,
		onSystem:       onSystem,
		hadOldState:    hadOld,
		wasRunning:     wasRunning,
		autostart:      r.Autostart != 0,
		spec:           spec,
		parsedManifest: parsedManifest,
		op:             o,
	}, nil
}

// Abort cleans up the staging directory after a failed or cancelled restore,
// leaving the old state directory untouched, and releases the s.ops lease.
func (p *installedRestoreSession) Abort(ctx context.Context) {
	if p == nil || p.done {
		return
	}
	p.done = true
	s := p.svc
	if err := s.deleteStateDir(context.WithoutCancel(ctx), p.stagingDir, p.onSystem); err != nil {
		s.log.Warn("failed to clean up restore staging directory", "stack", p.name, "path", p.stagingDir, "error", err)
	}
	s.phase(p.op, "cancelled")
	s.finish(p.name, p.op, errors.New("restore aborted"))
}

// Commit swaps the populated staging directory into place, keeps the old state
// as <name>.old, optionally applies restored settings and version, starts the
// stack if Start at Boot is on, and runs backup.restored when declared and
// running. Any failure rolls back so the old state stays in place.
func (p *installedRestoreSession) Commit(ctx context.Context) (retErr error) {
	if p == nil {
		return errors.New("nil restore session")
	}
	if p.done {
		return errors.New("restore already finalized")
	}
	p.done = true
	s := p.svc
	defer func() {
		if retErr == nil {
			s.phase(p.op, "restored")
		}
		s.finish(p.name, p.op, retErr)
	}()

	s.phase(p.op, "activating restored state")

	origRow, err := s.row(ctx, p.name)
	if err != nil {
		_ = s.deleteStateDir(context.WithoutCancel(ctx), p.stagingDir, p.onSystem)
		return err
	}
	var origLinks []linkRecord
	var hadOrigLinks bool
	if p.spec.RestoreSettings {
		if recs, lerr := s.loadLinkRecords(ctx); lerr == nil {
			origLinks = recs
			hadOrigLinks = true
		}
	}

	// Ensure container OS tree scaffold still exists after extraction.
	if err := scaffoldContainerRoot(p.stagingDir); err != nil {
		_ = s.deleteStateDir(context.WithoutCancel(ctx), p.stagingDir, p.onSystem)
		return fmt.Errorf("checking restored container root: %w", err)
	}

	// 1. Atomic swap: <name> -> <name>.old, <name>.restore -> <name>.
	if p.hadOldState {
		if err := os.Rename(p.stateDir, p.previousDir); err != nil {
			_ = s.deleteStateDir(context.WithoutCancel(ctx), p.stagingDir, p.onSystem)
			return fmt.Errorf("moving existing state aside: %w", err)
		}
		if err := os.Rename(p.stagingDir, p.stateDir); err != nil {
			_ = os.Rename(p.previousDir, p.stateDir)
			_ = s.deleteStateDir(context.WithoutCancel(ctx), p.stagingDir, p.onSystem)
			return fmt.Errorf("moving restored state into place: %w", err)
		}
		if _, merr := writePreviousMeta(p.previousDir, s.now()); merr != nil {
			s.log.Warn("previous copy metadata not written after restore", "stack", p.name, "error", merr)
		}
		s.invalidatePreviousCopyCache(p.previousDir)
	} else {
		if err := os.Rename(p.stagingDir, p.stateDir); err != nil {
			_ = s.deleteStateDir(context.WithoutCancel(ctx), p.stagingDir, p.onSystem)
			return fmt.Errorf("moving restored state into place: %w", err)
		}
	}

	versionChanged := false
	linksChanged := false
	genBuilt := false

	rollbackAll := func(cause error) error {
		bg := context.WithoutCancel(ctx)
		if s.isRunning(bg, p.name) {
			_ = s.stop(bg, p.op, p.name)
		}
		if versionChanged {
			_ = s.st.Queries().SetStackRestoredVersion(bg, store.SetStackRestoredVersionParams{
				Name:               p.name,
				FetchedRev:         origRow.FetchedRev,
				FetchedUrl:         origRow.FetchedUrl,
				FetchedManifest:    origRow.FetchedManifest,
				FetchedMinVersion:  origRow.FetchedMinVersion,
				ApprovedRev:        origRow.ApprovedRev,
				ApprovedUrl:        origRow.ApprovedUrl,
				ApprovedManifest:   origRow.ApprovedManifest,
				ApprovedMinVersion: origRow.ApprovedMinVersion,
				Nixpkgs:            origRow.Nixpkgs,
				NixpkgsRev:         origRow.NixpkgsRev,
			})
			if genBuilt {
				_ = s.st.Queries().SetStackGeneration(bg, store.SetStackGenerationParams{
					Name: p.name, Generation: origRow.Generation,
				})
				if origRow.Generation > 0 {
					_ = s.switchProfile(bg, p.name, origRow.Generation)
				}
			}
		}
		if linksChanged && hadOrigLinks {
			s.linksMu.Lock()
			_ = s.saveLinkRecordsLocked(origLinks)
			s.linksMu.Unlock()
		}
		if p.hadOldState {
			_ = s.deleteStateDir(bg, p.stateDir, p.onSystem)
			_ = os.Rename(p.previousDir, p.stateDir)
			clearPreviousMeta(p.stateDir)
			s.invalidatePreviousCopyCache(p.previousDir)
		} else {
			_ = s.deleteStateDir(bg, p.stateDir, p.onSystem)
		}
		s.writeLock(bg)
		s.CheckStateProblems(bg)
		return cause
	}

	// 2. Restore settings (links + host IDs; variables/folders/egress are already in variables.age).
	if p.spec.RestoreSettings {
		if err := s.replaceStackLinks(ctx, p.name, p.spec.Links); err != nil {
			return rollbackAll(fmt.Errorf("restoring links for stack %q: %w", p.name, err))
		}
		linksChanged = true
		s.refreshHostIDs(ctx, p.name)
	}

	// 3. Restore version (stack commit, manifest, nixpkgs rev) and build it.
	if p.spec.RestoreVersion {
		if err := s.st.Queries().SetStackRestoredVersion(ctx, store.SetStackRestoredVersionParams{
			Name:               p.name,
			FetchedRev:         p.spec.Commit,
			FetchedUrl:         p.spec.URL,
			FetchedManifest:    encode(p.parsedManifest),
			FetchedMinVersion:  lockMinVersion(p.spec.MinVersion),
			ApprovedRev:        p.spec.Commit,
			ApprovedUrl:        p.spec.URL,
			ApprovedManifest:   encode(p.parsedManifest),
			ApprovedMinVersion: lockMinVersion(p.spec.MinVersion),
			Nixpkgs:            p.spec.Nixpkgs,
			NixpkgsRev:         p.spec.NixpkgsRev,
		}); err != nil {
			return rollbackAll(fmt.Errorf("updating stack %q version: %w", p.name, err))
		}
		versionChanged = true

		updatedRow, err := s.row(ctx, p.name)
		if err != nil {
			return rollbackAll(err)
		}
		s.plan(p.op, StackStepFetch, StackStepBuild)
		if _, buildErr := s.buildApproved(ctx, p.op, updatedRow); buildErr != nil {
			return rollbackAll(fmt.Errorf("building restored version for stack %q: %w", p.name, buildErr))
		}
		genBuilt = true
	}

	s.writeLock(ctx)

	// 4. Follow Start at Boot: start when autostart is on, stay stopped when off.
	if p.autostart {
		cur, err := s.row(ctx, p.name)
		if err != nil {
			return rollbackAll(err)
		}
		if err := s.startCheck(ctx, p.name)(cur); err != nil {
			return rollbackAll(err)
		}
		if err := s.start(ctx, p.op, p.name); err != nil {
			return rollbackAll(err)
		}
		// Run backup.restored once the stack is running (D9, D13).
		if hooks, herr := s.BackupHooks(ctx, p.name); herr == nil && hooks.Restored != "" {
			if err := s.RunRestored(ctx, p.name, hooks.Restored); err != nil {
				return rollbackAll(err)
			}
		}
	} else {
		if err := s.st.Queries().SetStackWantRunning(ctx, store.SetStackWantRunningParams{Name: p.name, Want: 0}); err != nil {
			s.log.Warn("stack want_running not cleared after stopped restore", "stack", p.name, "error", err)
		}
		if cur, rerr := s.row(ctx, p.name); rerr == nil {
			if running, merr := s.runningManifest(ctx, cur); merr == nil && running.Present {
				_ = s.renderVars(ctx, p.name, running)
			}
		}
	}

	s.CheckStateProblems(ctx)
	s.log.Info("restored installed stack from backup", "stack", p.name,
		"restore_settings", p.spec.RestoreSettings, "restore_version", p.spec.RestoreVersion,
		"autostart", p.autostart)
	s.event(p.name, journal.Info, "restored from backup (previous copy kept at %s)", p.previousDir)
	return nil
}

func copyVarsFileIfExists(src, dst string) error {
	b, err := os.ReadFile(src)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return writeAtomic(dst, b, 0o600)
}

// replaceStackLinks replaces all links involving name in links.json with the
// snapshot's links whose peer stack is currently installed.
func (s *Service) replaceStackLinks(ctx context.Context, name string, snapLinks []stackbackup.Link) error {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return err
	}
	installed := make(map[string]bool, len(rows))
	for _, r := range rows {
		installed[r.Name] = true
	}

	s.linksMu.Lock()
	existing, err := s.loadLinkRecordsLocked(ctx)
	if err != nil {
		s.linksMu.Unlock()
		return err
	}
	next := make([]linkRecord, 0, len(existing)+len(snapLinks))
	affectedPeers := map[string]bool{}
	for _, r := range existing {
		if r.From == name || r.To == name {
			if r.From != name {
				affectedPeers[r.From] = true
			}
			if r.To != name {
				affectedPeers[r.To] = true
			}
			continue
		}
		next = append(next, r)
	}
	for _, l := range snapLinks {
		if l.From != name && l.To != name {
			continue
		}
		if !installed[l.From] || !installed[l.To] || l.From == l.To {
			continue
		}
		next = mergeLinkRecord(next, linkRecord{
			From:      l.From,
			To:        l.To,
			TwoWay:    l.TwoWay,
			UpdatedAt: l.UpdatedAt,
		})
		if l.From != name {
			affectedPeers[l.From] = true
		}
		if l.To != name {
			affectedPeers[l.To] = true
		}
	}
	err = s.saveLinkRecordsLocked(next)
	s.linksMu.Unlock()
	if err != nil {
		return err
	}
	for peer := range affectedPeers {
		if err := s.applyLinkPairChanges(ctx, peer, ""); err != nil {
			s.log.Warn("restored stack link could not be applied live to peer", "stack", name, "peer", peer, "error", err)
		}
	}
	return nil
}

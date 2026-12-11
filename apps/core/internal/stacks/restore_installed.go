package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/journal"
	"homelab-ngx.com/core/internal/store"
)

// InstalledRestoreSpec describes what to restore onto an already-installed
// stack from a backup snapshot (D13, D14).
type InstalledRestoreSpec struct {
	Name            string
	RestoreSettings bool // variables, links, added folders, egress
	RestoreVersion  bool // stack commit, manifest, and nixpkgs rev

	Source       string
	URL          string
	Commit       string
	Manifest     json.RawMessage
	MinVersion   string
	Nixpkgs      string
	NixpkgsRev   string
	Variables    []BackupStackVar
	Links        []BackupStackLink
	AddedFolders []BackupStackAddedFolder
	Egress       []BackupStackEgress
	TakenAt      time.Time

	// PathOverrides maps a path-variable name to the host path chosen in the
	// restore checklist. Applied to restored variables when RestoreSettings is
	// true.
	PathOverrides map[string]string
}

// PreparedInstalledRestore holds the fresh staging state directory
// (<name>.restore) created beside an installed stack's resolved state
// directory, ready for the backup runner to extract data folders into
// <StagingDir>/root/... before CommitInstalledRestore swaps it into place.
type PreparedInstalledRestore struct {
	Name        string
	StateDir    string // active state path (<parent>/<name>)
	StagingDir  string // fresh subvolume or dir (<parent>/<name>.restore)
	PreviousDir string // where old state moves (<parent>/<name>.old)
	OnSystem    bool
	HadOldState bool
	WasRunning  bool
	Autostart   bool

	spec           InstalledRestoreSpec
	parsedManifest Manifest
	unlock         func()
	done           bool
}

// InstalledStackInfo reports what backup restore needs about an installed
// stack: whether it is installed, its resolved state directory, its current
// path-variable folders, whether a previous copy exists, and whether a
// snapshot commit is newer than the installed commit.
type InstalledStackInfo struct {
	Installed       bool
	StateDir        string
	OnSystem        bool
	HasPreviousCopy bool
	Autostart       bool
	Running         bool
	InstalledCommit string
	PathValues      map[string]string // path variable name -> current resolved host path
	NewerCommit     bool
}

// InstalledRestoreInfo inspects whether stack name is installed and gathers
// its current state location, path variable values, previous-copy status and
// newer-commit check for a candidate snapshot.
func (s *Service) InstalledRestoreInfo(ctx context.Context, name, backupCommit string, backupTakenAt time.Time) (InstalledStackInfo, error) {
	r, err := s.st.Queries().GetStack(ctx, name)
	if err != nil {
		return InstalledStackInfo{}, nil
	}
	loc := s.resolveState(ctx, name)
	_, hasPrev := s.resolvePreviousCopy(ctx, name, loc)
	installedRev, _ := s.installedCommit(ctx, r)
	info := InstalledStackInfo{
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

// PrepareInstalledRestore validates all preflight guards (previous copy,
// newer-commit check, storage availability, manifest readability), stops the
// stack if running, creates a fresh staging subvolume/folder beside the
// stack's resolved state directory, scaffolds its container root and prepares
// variables.age (keeping current settings by default or sealing restored ones
// when RestoreSettings is true).
//
// On any error, the stack's old state is untouched. Once returned, the caller
// must finish with either CommitInstalledRestore or AbortInstalledRestore.
func (s *Service) PrepareInstalledRestore(ctx context.Context, spec InstalledRestoreSpec) (*PreparedInstalledRestore, error) {
	r, err := s.row(ctx, spec.Name)
	if err != nil {
		return nil, err
	}
	unlock, err := s.lockPrevCopyOp(spec.Name)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			unlock()
		}
	}()

	if !spec.RestoreVersion {
		if err := s.invalid(ctx, r); err != nil {
			return nil, err
		}
	}
	if s.frozen(ctx, spec.Name) {
		return nil, stackFrozen(spec.Name)
	}

	loc := s.resolveState(ctx, spec.Name)
	var stateDir string
	var onSystem, hadOld bool
	switch loc.Status {
	case stateUnavailable:
		return nil, storageUnavailable(spec.Name, loc.Array)
	case stateReadOnly:
		return nil, storageReadOnly(spec.Name, loc.Array)
	case stateOK:
		stateDir = loc.Path
		onSystem = loc.OnSystem
		hadOld = true
	case stateMissing:
		ad := s.appDataInfo(ctx)
		if ad.Path != "" {
			if !ad.Mounted {
				return nil, storageUnavailable(spec.Name, ad.PoolLabel)
			}
			if ad.ReadOnly {
				return nil, storageReadOnly(spec.Name, ad.PoolLabel)
			}
			stateDir = filepath.Join(ad.Path, spec.Name)
			onSystem = false
		} else {
			stateDir = filepath.Join(s.host.StateDir, spec.Name)
			onSystem = true
		}
		hadOld = false
	}

	// D14: a second restore of a stack is refused while a previous copy exists.
	if _, hasPrev := s.resolvePreviousCopy(ctx, spec.Name, loc); hasPrev {
		return nil, httpx.Conflict("previous_copy_exists",
			"stack %q already has a previous copy; remove or swap it back before restoring again", spec.Name)
	}

	// D13: data from a newer stack commit than installed is refused unless
	// Restore version is ticked.
	if err := s.CheckRestoreCommit(ctx, spec.Name, spec.Commit, spec.TakenAt, spec.RestoreVersion); err != nil {
		return nil, err
	}

	// Validate restored version metadata before stopping or touching disk.
	var parsedManifest Manifest
	if spec.RestoreVersion {
		if strings.TrimSpace(spec.Commit) == "" || strings.TrimSpace(spec.URL) == "" {
			return nil, httpx.Unprocessable("invalid_snapshot",
				"snapshot for stack %q is missing commit or source URL needed for Restore version", spec.Name)
		}
		m, merr := s.readStored(string(spec.Manifest), spec.MinVersion)
		if merr != nil {
			return nil, httpx.Unprocessable("manifest_too_new", "stack %q snapshot manifest: %v", spec.Name, merr)
		}
		if err := hostUnitsClash(spec.Name, m); err != nil {
			return nil, err
		}
		if spec.Nixpkgs != "" && !ValidNixpkgs(spec.Nixpkgs) {
			return nil, httpx.Unprocessable("invalid_snapshot", "nixpkgs %q is not a valid nixpkgs choice", spec.Nixpkgs)
		}
		if spec.NixpkgsRev != "" && !commitRE.MatchString(spec.NixpkgsRev) {
			return nil, httpx.Unprocessable("invalid_snapshot", "nixpkgs_rev %q is not a valid commit", spec.NixpkgsRev)
		}
		ev := viewEnabledRow(r, m)
		if err := s.grantClash(ctx, spec.Name, ev.effective.GrantEntries()); err != nil {
			return nil, err
		}
		parsedManifest = m
	}

	wasRunning := s.isRunning(ctx, spec.Name)
	if wasRunning {
		if err := s.stopSync(ctx, spec.Name); err != nil {
			return nil, fmt.Errorf("stopping stack %q before restore: %w", spec.Name, err)
		}
		if !s.isStopped(ctx, spec.Name) {
			return nil, httpx.Conflict("stop_failed", "stack %q did not stop before restore", spec.Name)
		}
	}

	parent := filepath.Dir(stateDir)
	stagingDir := filepath.Join(parent, spec.Name+".restore")
	prevDir := filepath.Join(parent, spec.Name+".old")
	if exists(stagingDir) {
		if err := s.deleteStateDir(ctx, stagingDir, onSystem); err != nil {
			return nil, fmt.Errorf("cleaning stale staging folder %s: %w", stagingDir, err)
		}
	}
	if err := s.createFreshStateDir(ctx, stagingDir, onSystem); err != nil {
		return nil, err
	}
	cleanupStaging := true
	defer func() {
		if cleanupStaging {
			_ = s.deleteStateDir(context.WithoutCancel(ctx), stagingDir, onSystem)
		}
	}()

	if err := scaffoldContainerRoot(stagingDir); err != nil {
		return nil, fmt.Errorf("preparing restored container root: %w", err)
	}

	// Prepare variables.age in the staging directory.
	if spec.RestoreSettings {
		if err := s.writeRestoredVarsFile(stagingDir, spec); err != nil {
			return nil, fmt.Errorf("writing restored variables for stack %q: %w", spec.Name, err)
		}
	} else if hadOld {
		if err := copyVarsFileIfExists(varsFileAt(stateDir), varsFileAt(stagingDir)); err != nil {
			return nil, fmt.Errorf("preserving variables for stack %q: %w", spec.Name, err)
		}
	}

	cleanupStaging = false
	ok = true
	return &PreparedInstalledRestore{
		Name:           spec.Name,
		StateDir:       stateDir,
		StagingDir:     stagingDir,
		PreviousDir:    prevDir,
		OnSystem:       onSystem,
		HadOldState:    hadOld,
		WasRunning:     wasRunning,
		Autostart:      r.Autostart != 0,
		spec:           spec,
		parsedManifest: parsedManifest,
		unlock:         unlock,
	}, nil
}

// AbortInstalledRestore cleans up the staging directory after a failed or
// cancelled restore, leaving the old state directory untouched.
func (s *Service) AbortInstalledRestore(ctx context.Context, prep *PreparedInstalledRestore) {
	if prep == nil || prep.done {
		return
	}
	prep.done = true
	defer prep.unlock()
	if err := s.deleteStateDir(context.WithoutCancel(ctx), prep.StagingDir, prep.OnSystem); err != nil {
		s.log.Warn("failed to clean up restore staging directory", "stack", prep.Name, "path", prep.StagingDir, "error", err)
	}
}

// CommitInstalledRestore swaps the populated staging directory into place,
// keeps the old state as <name>.old, optionally applies restored settings and
// version, starts the stack if Start at Boot is on, and runs backup.restored
// when declared and running. Any failure rolls back so the old state stays in
// place.
func (s *Service) CommitInstalledRestore(ctx context.Context, prep *PreparedInstalledRestore) error {
	if prep == nil {
		return errors.New("nil restore preparation")
	}
	if prep.done {
		return errors.New("restore already finalized")
	}
	prep.done = true
	defer prep.unlock()

	origRow, err := s.row(ctx, prep.Name)
	if err != nil {
		_ = s.deleteStateDir(context.WithoutCancel(ctx), prep.StagingDir, prep.OnSystem)
		return err
	}
	var origLinks []linkRecord
	var hadOrigLinks bool
	if prep.spec.RestoreSettings {
		if recs, lerr := s.loadLinkRecords(ctx); lerr == nil {
			origLinks = recs
			hadOrigLinks = true
		}
	}

	// Ensure container OS tree scaffold still exists after extraction.
	if err := scaffoldContainerRoot(prep.StagingDir); err != nil {
		_ = s.deleteStateDir(context.WithoutCancel(ctx), prep.StagingDir, prep.OnSystem)
		return fmt.Errorf("checking restored container root: %w", err)
	}

	// 1. Atomic swap: <name> -> <name>.old, <name>.restore -> <name>.
	if prep.HadOldState {
		if err := os.Rename(prep.StateDir, prep.PreviousDir); err != nil {
			_ = s.deleteStateDir(context.WithoutCancel(ctx), prep.StagingDir, prep.OnSystem)
			return fmt.Errorf("moving existing state aside: %w", err)
		}
		if err := os.Rename(prep.StagingDir, prep.StateDir); err != nil {
			_ = os.Rename(prep.PreviousDir, prep.StateDir)
			_ = s.deleteStateDir(context.WithoutCancel(ctx), prep.StagingDir, prep.OnSystem)
			return fmt.Errorf("moving restored state into place: %w", err)
		}
		if _, merr := writePreviousMeta(prep.PreviousDir, s.now()); merr != nil {
			s.log.Warn("previous copy metadata not written after restore", "stack", prep.Name, "error", merr)
		}
		s.invalidatePreviousCopyCache(prep.PreviousDir)
	} else {
		if err := os.Rename(prep.StagingDir, prep.StateDir); err != nil {
			_ = s.deleteStateDir(context.WithoutCancel(ctx), prep.StagingDir, prep.OnSystem)
			return fmt.Errorf("moving restored state into place: %w", err)
		}
	}

	versionChanged := false
	linksChanged := false
	genBuilt := false

	rollbackAll := func(cause error) error {
		bg := context.WithoutCancel(ctx)
		if s.isRunning(bg, prep.Name) {
			_ = s.stopSync(bg, prep.Name)
		}
		if versionChanged {
			_ = s.st.Queries().SetStackRestoredVersion(bg, store.SetStackRestoredVersionParams{
				Name:               prep.Name,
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
					Name: prep.Name, Generation: origRow.Generation,
				})
				if origRow.Generation > 0 {
					_ = s.switchProfile(bg, prep.Name, origRow.Generation)
				}
			}
		}
		if linksChanged && hadOrigLinks {
			s.linksMu.Lock()
			_ = s.saveLinkRecordsLocked(origLinks)
			s.linksMu.Unlock()
		}
		if prep.HadOldState {
			_ = s.deleteStateDir(bg, prep.StateDir, prep.OnSystem)
			_ = os.Rename(prep.PreviousDir, prep.StateDir)
			clearPreviousMeta(prep.StateDir)
			s.invalidatePreviousCopyCache(prep.PreviousDir)
		} else {
			_ = s.deleteStateDir(bg, prep.StateDir, prep.OnSystem)
		}
		s.writeLock(bg)
		s.CheckStateProblems(bg)
		return cause
	}

	// 2. Restore settings (links + host IDs; variables/folders/egress are already in variables.age).
	if prep.spec.RestoreSettings {
		if err := s.replaceStackLinks(ctx, prep.Name, prep.spec.Links); err != nil {
			return rollbackAll(fmt.Errorf("restoring links for stack %q: %w", prep.Name, err))
		}
		linksChanged = true
		s.refreshHostIDs(ctx, prep.Name)
	}

	// 3. Restore version (stack commit, manifest, nixpkgs rev) and build it.
	if prep.spec.RestoreVersion {
		if err := s.st.Queries().SetStackRestoredVersion(ctx, store.SetStackRestoredVersionParams{
			Name:               prep.Name,
			FetchedRev:         prep.spec.Commit,
			FetchedUrl:         prep.spec.URL,
			FetchedManifest:    encode(prep.parsedManifest),
			FetchedMinVersion:  lockMinVersion(prep.spec.MinVersion),
			ApprovedRev:        prep.spec.Commit,
			ApprovedUrl:        prep.spec.URL,
			ApprovedManifest:   encode(prep.parsedManifest),
			ApprovedMinVersion: lockMinVersion(prep.spec.MinVersion),
			Nixpkgs:            prep.spec.Nixpkgs,
			NixpkgsRev:         prep.spec.NixpkgsRev,
		}); err != nil {
			return rollbackAll(fmt.Errorf("updating stack %q version: %w", prep.Name, err))
		}
		versionChanged = true

		updatedRow, err := s.row(ctx, prep.Name)
		if err != nil {
			return rollbackAll(err)
		}
		o, err := s.begin(prep.Name, opUpdate)
		if err != nil {
			return rollbackAll(err)
		}
		s.plan(o, StackStepFetch, StackStepBuild)
		_, buildErr := s.buildApproved(ctx, o, updatedRow)
		s.finish(prep.Name, o, buildErr)
		if buildErr != nil {
			return rollbackAll(fmt.Errorf("building restored version for stack %q: %w", prep.Name, buildErr))
		}
		genBuilt = true
	}

	s.writeLock(ctx)

	// 4. Follow Start at Boot: start when autostart is on, stay stopped when off.
	if prep.Autostart {
		if err := s.startSyncForRestore(ctx, prep.Name); err != nil {
			return rollbackAll(err)
		}
		// Run backup.restored once the stack is running (D9, D13).
		if hooks, herr := s.BackupHooks(ctx, prep.Name); herr == nil && hooks.Restored != "" {
			if err := s.RunRestored(ctx, prep.Name, hooks.Restored); err != nil {
				return rollbackAll(err)
			}
		}
	} else {
		if err := s.st.Queries().SetStackWantRunning(ctx, store.SetStackWantRunningParams{Name: prep.Name, Want: 0}); err != nil {
			s.log.Warn("stack want_running not cleared after stopped restore", "stack", prep.Name, "error", err)
		}
		if cur, rerr := s.row(ctx, prep.Name); rerr == nil {
			if running, merr := s.runningManifest(ctx, cur); merr == nil && running.Present {
				_ = s.renderVars(ctx, prep.Name, running)
			}
		}
	}

	s.CheckStateProblems(ctx)
	s.log.Info("restored installed stack from backup", "stack", prep.Name,
		"restore_settings", prep.spec.RestoreSettings, "restore_version", prep.spec.RestoreVersion,
		"autostart", prep.Autostart)
	s.event(prep.Name, journal.Info, "restored from backup (previous copy kept at %s)", prep.PreviousDir)
	return nil
}

func (s *Service) startSyncForRestore(ctx context.Context, name string) error {
	r, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	if err := s.startCheck(ctx, name)(r); err != nil {
		return err
	}
	o, err := s.begin(name, opStart)
	if err != nil {
		return err
	}
	err = s.start(ctx, o, name)
	s.finish(name, o, err)
	return err
}

func (s *Service) writeRestoredVarsFile(stagingDir string, spec InstalledRestoreSpec) error {
	vf := varsFile{
		Version:   varsFormat,
		Variables: make([]storedVar, 0, len(spec.Variables)),
		Folders:   make([]storedFolder, 0, len(spec.AddedFolders)),
		Egress:    make([]storedEgress, 0, len(spec.Egress)),
	}
	seenVar := map[string]bool{}
	for _, v := range spec.Variables {
		val := v.Value
		if ov, ok := spec.PathOverrides[v.Name]; ok && ov != "" {
			val = ov
		}
		seenVar[v.Name] = true
		vf.Variables = append(vf.Variables, storedVar{
			Name:      v.Name,
			Value:     val,
			Secret:    v.Secret,
			ReadOnly:  v.ReadOnly,
			UpdatedAt: v.UpdatedAt,
		})
	}
	now := s.now().UnixMilli()
	for k, ov := range spec.PathOverrides {
		if ov != "" && !seenVar[k] {
			vf.Variables = append(vf.Variables, storedVar{
				Name:      k,
				Value:     ov,
				UpdatedAt: now,
			})
		}
	}
	for _, f := range spec.AddedFolders {
		vf.Folders = append(vf.Folders, storedFolder{
			Host:      f.Host,
			Mount:     f.Mount,
			ReadOnly:  f.ReadOnly,
			UpdatedAt: f.UpdatedAt,
		})
	}
	for _, eg := range spec.Egress {
		vf.Egress = append(vf.Egress, storedEgress{
			To:        eg.To,
			Port:      eg.Port,
			PortEnd:   eg.PortEnd,
			Proto:     eg.Proto,
			UpdatedAt: eg.UpdatedAt,
		})
	}
	if len(vf.Variables) == 0 && len(vf.Folders) == 0 && len(vf.Egress) == 0 {
		return nil
	}
	plain, err := json.Marshal(vf)
	if err != nil {
		return err
	}
	sealed, err := agefile.Seal(s.host.AgeKeyFile, plain)
	if err != nil {
		return err
	}
	return writeAtomic(varsFileAt(stagingDir), sealed, 0o600)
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
func (s *Service) replaceStackLinks(ctx context.Context, name string, snapLinks []BackupStackLink) error {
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
		s.refreshPeerLive(ctx, peer)
	}
	return nil
}

func (s *Service) refreshPeerLive(ctx context.Context, name string) {
	if !s.isRunning(ctx, name) {
		return
	}
	r, err := s.row(ctx, name)
	if err != nil || r.Subnet == "" {
		return
	}
	m, err := s.runningManifest(ctx, r)
	if err != nil || !m.Present {
		return
	}
	_ = s.writeHosts(ctx, name, r.Subnet)
	_ = s.applyRules(ctx, r, r.Subnet, viewEnabledRow(r, m))
}

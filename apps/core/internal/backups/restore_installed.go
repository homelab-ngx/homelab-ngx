package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

const (
	restoreMetaTimeout   = 2 * time.Minute
	restoreRunnerCaps    = "CAP_DAC_READ_SEARCH CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE"
	maxInstalledRestores = 50
)

var restoreSeq atomic.Int64

// ErrUnknownRestore means no installed-stack restore job has that id.
var ErrUnknownRestore = errors.New("unknown restore job")

// InstalledStackRestoreInfo is what backups reads from the stacks service
// about an already-installed stack before restoring onto it.
type InstalledStackRestoreInfo struct {
	Installed       bool
	StateDir        string
	OnSystem        bool
	HasPreviousCopy bool
	Autostart       bool
	Running         bool
	InstalledCommit string
	PathValues      map[string]string
	NewerCommit     bool
}

// InstalledStackRestoreSpec is what backups passes to the stacks service to
// prepare an installed-stack restore.
type InstalledStackRestoreSpec struct {
	Name            string
	RestoreSettings bool
	RestoreVersion  bool
	Source          string
	URL             string
	Commit          string
	Manifest        json.RawMessage
	MinVersion      string
	Nixpkgs         string
	NixpkgsRev      string
	Variables       []StackSnapshotVar
	Links           []StackSnapshotLink
	AddedFolders    []StackSnapshotAddedFolder
	Egress          []StackSnapshotEgress
	TakenAt         time.Time
	PathOverrides   map[string]string
}

// PreparedInstalledRestore is the handle returned by PrepareInstalledRestore.
type PreparedInstalledRestore struct {
	Name        string
	StateDir    string
	StagingDir  string
	PreviousDir string
	OnSystem    bool
	Autostart   bool
	// Raw carries the stacks package's opaque handle back to Commit/Abort.
	Raw any
}

// InstalledStackRestorer is an optional capability on Stacks that supports
// restoring a backup snapshot onto an already-installed stack (D13, D14).
type InstalledStackRestorer interface {
	InstalledRestoreInfo(ctx context.Context, name, backupCommit string, backupTakenAt time.Time) (InstalledStackRestoreInfo, error)
	PrepareInstalledRestore(ctx context.Context, spec InstalledStackRestoreSpec) (*PreparedInstalledRestore, error)
	CommitInstalledRestore(ctx context.Context, prep *PreparedInstalledRestore) error
	AbortInstalledRestore(ctx context.Context, prep *PreparedInstalledRestore)
}

type installedRestoreRun struct {
	job    InstalledRestoreJob
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *Service) installedRestorer() (InstalledStackRestorer, error) {
	if s.stacks == nil {
		return nil, invalid("stacks_unavailable", "stacks service is not available")
	}
	r, ok := s.stacks.(InstalledStackRestorer)
	if !ok {
		return nil, invalid("stacks_unavailable", "installed-stack restore is not available")
	}
	return r, nil
}

func (s *Service) runningInstalledRestores() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.installedRestores {
		if r.job.Status == InstalledRestoreRunning {
			out = append(out, "restore "+r.job.Stack)
		}
	}
	return out
}

// InstalledRestorePlan inspects a stack snapshot against the host's installed
// stack (if any) and returns default folder targets and guards (D13, D14, D17).
func (s *Service) InstalledRestorePlan(ctx context.Context, destID int64, snapshotID string) (InstalledRestorePlan, error) {
	restorer, err := s.installedRestorer()
	if err != nil {
		return InstalledRestorePlan{}, err
	}
	snap, err := s.BrowseSnapshot(ctx, destID, snapshotID)
	if err != nil {
		return InstalledRestorePlan{}, err
	}
	if snap.Kind != BrowseSnapshotStack {
		return InstalledRestorePlan{}, invalid("invalid_snapshot", "snapshot %s is not a stack snapshot", snap.ShortId)
	}
	info, err := restorer.InstalledRestoreInfo(ctx, snap.Stack, snap.Commit, snap.Time)
	if err != nil {
		return InstalledRestorePlan{}, err
	}
	plan := InstalledRestorePlan{
		DestinationId:   destID,
		SnapshotId:      snap.Id,
		Stack:           snap.Stack,
		Installed:       info.Installed,
		StateDir:        info.StateDir,
		OnSystem:        info.OnSystem,
		HasPreviousCopy: info.HasPreviousCopy,
		Autostart:       info.Autostart,
		Running:         info.Running,
		InstalledCommit: info.InstalledCommit,
		SnapshotCommit:  snap.Commit,
		NewerCommit:     info.NewerCommit,
		NewerFormat:     snap.NewerFormat,
		CoreVersion:     snap.CoreVersion,
		Folders:         make([]InstalledRestorePlanFolder, 0, len(snap.Folders)),
	}
	for _, f := range snap.Folders {
		pf := InstalledRestorePlanFolder{
			Key:           f.Key,
			Label:         f.Label,
			Kind:          f.Kind,
			Variable:      f.Variable,
			ContainerPath: f.ContainerPath,
			SnapshotPath:  f.SnapshotPath,
			Size:          f.Size,
			Files:         f.Files,
		}
		if f.Kind == FolderKindPathVariable {
			target := ""
			if info.PathValues != nil {
				target = info.PathValues[f.Variable]
			}
			if target == "" {
				target = f.HostPath
			}
			pf.DefaultTarget = target
			pf.TargetMissingArray = s.pathOnMissingPool(target)
		} else if info.StateDir != "" {
			rel := strings.TrimPrefix(path.Clean("/"+f.ContainerPath), "/")
			pf.DefaultTarget = filepath.Join(info.StateDir, "root", filepath.FromSlash(rel))
		} else {
			pf.DefaultTarget = f.HostPath
		}
		plan.Folders = append(plan.Folders, pf)
	}
	return plan, nil
}

// StartInstalledRestore validates preflight guards and launches an async
// installed-stack restore job (D13, D14, D17).
func (s *Service) StartInstalledRestore(ctx context.Context, destID int64, req InstalledRestoreRequest) (InstalledRestoreJob, error) {
	restorer, err := s.installedRestorer()
	if err != nil {
		return InstalledRestoreJob{}, err
	}
	snapshotID := strings.TrimSpace(req.Snapshot)
	if !validBrowseSnapshotID(snapshotID) {
		return InstalledRestoreJob{}, invalid("invalid_snapshot", "snapshot id must be 6 to 64 hexadecimal characters")
	}
	row, err := s.destination(ctx, destID)
	if err != nil {
		return InstalledRestoreJob{}, err
	}
	if row.Kind != string(KindRestic) {
		return InstalledRestoreJob{}, invalid("invalid_destination", "only a restic destination can be restored")
	}
	destSpec, _, err := s.destinationSpec(row)
	if err != nil {
		return InstalledRestoreJob{}, &BrowseUnreachableError{Msg: err.Error()}
	}

	// Read /homelab/stack.json inside the runner sandbox before stopping or touching anything.
	snap, err := s.readStackSnapshotMeta(ctx, row, destSpec, snapshotID)
	if err != nil {
		return InstalledRestoreJob{}, err
	}

	stackName := strings.TrimSpace(req.Stack)
	if stackName == "" {
		stackName = snap.Stack
	}
	if stackName == "" {
		return InstalledRestoreJob{}, invalid("invalid_snapshot", "snapshot %s does not name a stack", snapshotID)
	}

	info, err := restorer.InstalledRestoreInfo(ctx, stackName, snap.Commit, snap.TakenAt)
	if err != nil {
		return InstalledRestoreJob{}, err
	}
	if !info.Installed {
		return InstalledRestoreJob{}, httpx.NotFound("unknown_stack", "stack %q is not installed", stackName)
	}
	if info.HasPreviousCopy {
		return InstalledRestoreJob{}, httpx.Conflict("previous_copy_exists",
			"stack %q already has a previous copy; remove or swap it back before restoring again", stackName)
	}
	if info.NewerCommit && !req.RestoreVersion {
		return InstalledRestoreJob{}, httpx.Conflict("newer_stack_version",
			"backup data for stack %q is from a newer commit than installed; tick Restore version to restore it", stackName)
	}

	// Validate per-folder choices before starting the job.
	choices := map[string]InstalledRestoreFolderChoice{}
	for _, fc := range req.Folders {
		choices[fc.Key] = fc
	}
	pathOverrides := map[string]string{}
	type plannedFolder struct {
		folder     StackSnapshotFolder
		targetPath string // empty for state folders (computed against StagingDir once created)
	}
	var toRestore []plannedFolder
	var skipped []string
	for _, f := range snap.Folders {
		ch := choices[f.Key]
		if ch.Skip {
			skipped = append(skipped, f.Key)
			continue
		}
		if f.Kind == FolderKindPathVariable {
			target := strings.TrimSpace(ch.Target)
			if target == "" {
				if req.RestoreSettings {
					target = f.HostPath
				} else if info.PathValues != nil && info.PathValues[f.Variable] != "" {
					target = info.PathValues[f.Variable]
				} else {
					target = f.HostPath
				}
			}
			clean := filepath.Clean(target)
			if !filepath.IsAbs(clean) || clean == "/" {
				return InstalledRestoreJob{}, invalid("invalid_target", "folder %q target %q must be an absolute path", f.Key, target)
			}
			if s.pathOnMissingPool(clean) {
				return InstalledRestoreJob{}, invalid("invalid_target", "folder %q target %s is on an unmounted array; choose another path or skip it", f.Key, clean)
			}
			if strings.TrimSpace(ch.Target) != "" && f.Variable != "" {
				pathOverrides[f.Variable] = clean
			}
			toRestore = append(toRestore, plannedFolder{folder: f, targetPath: clean})
		} else {
			rel := path.Clean("/" + f.ContainerPath)
			if rel == "/" || strings.Contains(rel, "..") {
				return InstalledRestoreJob{}, invalid("invalid_snapshot", "folder %q has invalid container path %q", f.Key, f.ContainerPath)
			}
			toRestore = append(toRestore, plannedFolder{folder: f})
		}
	}

	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return InstalledRestoreJob{}, ErrShuttingDown
	}
	for _, existing := range s.installedRestores {
		if existing.job.Stack == stackName && existing.job.Status == InstalledRestoreRunning {
			s.mu.Unlock()
			return InstalledRestoreJob{}, fmt.Errorf("%w: restore of %s", ErrAlreadyRunning, stackName)
		}
	}
	seq := restoreSeq.Add(1)
	jobID := fmt.Sprintf("restore-%d-%d", s.now().Unix(), seq)
	base := s.base
	if base == nil {
		base = context.Background()
	}
	rctx, cancel := context.WithCancel(base)
	run := &installedRestoreRun{
		job: InstalledRestoreJob{
			Id:              jobID,
			DestinationId:   destID,
			SnapshotId:      snapshotID,
			Stack:           stackName,
			Status:          InstalledRestoreRunning,
			Phase:           "waiting for destination",
			StartedAt:       s.now().UTC(),
			RestoredFolders: []string{},
			SkippedFolders:  skipped,
		},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	s.pruneInstalledRestoresLocked()
	s.installedRestores[jobID] = run
	initial := cloneInstalledRestoreJob(run.job)
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(run.done)
		defer cancel()

		setPhase := func(phase string) {
			s.mu.Lock()
			run.job.Phase = phase
			s.mu.Unlock()
		}
		finish := func(status InstalledRestoreStatus, phase, errMsg, prevPath string, started bool, restored []string) {
			now := s.now().UTC()
			s.mu.Lock()
			run.job.Status = status
			run.job.Phase = phase
			run.job.Error = errMsg
			run.job.FinishedAt = &now
			run.job.PreviousCopyPath = prevPath
			run.job.Started = started
			if restored != nil {
				run.job.RestoredFolders = restored
			}
			s.mu.Unlock()
		}

		unlockDest, lerr := s.lockDestinations(rctx, []int64{destID})
		if lerr != nil {
			finish(InstalledRestoreCancelled, "cancelled", "restore cancelled", "", false, nil)
			return
		}
		defer unlockDest()

		setPhase("stopping stack and preparing staging folder")
		prep, perr := restorer.PrepareInstalledRestore(rctx, InstalledStackRestoreSpec{
			Name:            stackName,
			RestoreSettings: req.RestoreSettings,
			RestoreVersion:  req.RestoreVersion,
			Source:          snap.Source,
			URL:             snap.URL,
			Commit:          snap.Commit,
			Manifest:        snap.Manifest,
			MinVersion:      snap.MinVersion,
			Nixpkgs:         snap.Nixpkgs,
			NixpkgsRev:      snap.NixpkgsRev,
			Variables:       snap.Variables,
			Links:           snap.Links,
			AddedFolders:    snap.AddedFolders,
			Egress:          snap.Egress,
			TakenAt:         snap.TakenAt,
			PathOverrides:   pathOverrides,
		})
		if perr != nil {
			st := InstalledRestoreFailure
			if rctx.Err() != nil {
				st = InstalledRestoreCancelled
			}
			finish(st, "failed", perr.Error(), "", false, nil)
			return
		}

		restoredKeys := make([]string, 0, len(toRestore))
		if len(toRestore) > 0 {
			setPhase("restoring data folders")
			rfFolders := make([]runfile.RestoreFolder, 0, len(toRestore))
			rwPaths := []string{prep.StagingDir}
			seenRW := map[string]bool{prep.StagingDir: true}
			for _, pf := range toRestore {
				target := pf.targetPath
				if target == "" {
					rel := strings.TrimPrefix(path.Clean("/"+pf.folder.ContainerPath), "/")
					target = filepath.Join(prep.StagingDir, "root", filepath.FromSlash(rel))
				} else if !seenRW[target] {
					seenRW[target] = true
					rwPaths = append(rwPaths, target)
				}
				rfFolders = append(rfFolders, runfile.RestoreFolder{
					Key:          pf.folder.Key,
					SnapshotPath: pf.folder.SnapshotPath,
					TargetPath:   target,
				})
				restoredKeys = append(restoredKeys, pf.folder.Key)
			}
			if rerr := s.runRestoreFolders(rctx, row, destSpec, snapshotID, rfFolders, rwPaths); rerr != nil {
				restorer.AbortInstalledRestore(context.WithoutCancel(rctx), prep)
				st := InstalledRestoreFailure
				if rctx.Err() != nil {
					st = InstalledRestoreCancelled
				}
				finish(st, "failed", rerr.Error(), "", false, nil)
				return
			}
		}

		if rctx.Err() != nil {
			restorer.AbortInstalledRestore(context.WithoutCancel(rctx), prep)
			finish(InstalledRestoreCancelled, "cancelled", "restore cancelled", "", false, nil)
			return
		}

		setPhase("activating restored state")
		if cerr := restorer.CommitInstalledRestore(rctx, prep); cerr != nil {
			st := InstalledRestoreFailure
			if rctx.Err() != nil {
				st = InstalledRestoreCancelled
			}
			finish(st, "failed", cerr.Error(), "", false, nil)
			return
		}

		finish(InstalledRestoreSuccess, "restored", "", prep.PreviousDir, prep.Autostart, restoredKeys)
	}()

	return initial, nil
}

// GetInstalledRestore returns the current status of an installed-stack restore job.
func (s *Service) GetInstalledRestore(_ context.Context, jobID string) (InstalledRestoreJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.installedRestores[jobID]
	if !ok {
		return InstalledRestoreJob{}, fmt.Errorf("%w: %s", ErrUnknownRestore, jobID)
	}
	return cloneInstalledRestoreJob(r.job), nil
}

// CancelInstalledRestore cancels an in-flight installed-stack restore job.
func (s *Service) CancelInstalledRestore(_ context.Context, jobID string) (InstalledRestoreJob, error) {
	s.mu.Lock()
	r, ok := s.installedRestores[jobID]
	if !ok {
		s.mu.Unlock()
		return InstalledRestoreJob{}, fmt.Errorf("%w: %s", ErrUnknownRestore, jobID)
	}
	if r.job.Status != InstalledRestoreRunning {
		out := cloneInstalledRestoreJob(r.job)
		s.mu.Unlock()
		return out, nil
	}
	cancel := r.cancel
	out := cloneInstalledRestoreJob(r.job)
	s.mu.Unlock()
	cancel()
	return out, nil
}

func cloneInstalledRestoreJob(j InstalledRestoreJob) InstalledRestoreJob {
	out := j
	out.RestoredFolders = append([]string(nil), j.RestoredFolders...)
	out.SkippedFolders = append([]string(nil), j.SkippedFolders...)
	if j.FinishedAt != nil {
		t := *j.FinishedAt
		out.FinishedAt = &t
	}
	return out
}

func (s *Service) pruneInstalledRestoresLocked() {
	if len(s.installedRestores) < maxInstalledRestores {
		return
	}
	var oldestID string
	var oldestTime time.Time
	for id, r := range s.installedRestores {
		if r.job.Status == InstalledRestoreRunning {
			continue
		}
		if oldestID == "" || r.job.StartedAt.Before(oldestTime) {
			oldestID = id
			oldestTime = r.job.StartedAt
		}
	}
	if oldestID != "" {
		delete(s.installedRestores, oldestID)
	}
}

func (s *Service) pathOnMissingPool(p string) bool {
	if p == "" || s.cfg.PoolMounts == nil {
		return false
	}
	clean := filepath.Clean(p)
	for _, mp := range s.cfg.PoolMounts() {
		mp = filepath.Clean(mp)
		if mp == "" || mp == "/" {
			continue
		}
		if clean == mp || strings.HasPrefix(clean, mp+"/") {
			// Check whether the pool mountpoint actually has a filesystem mounted.
			if s.cfg.Snapshots != nil && s.cfg.Snapshots.BcachefsMount(mp) != "" {
				return false
			}
			if fi, err := os.Stat(mp); err != nil || !fi.IsDir() {
				return true
			}
			if ents, err := os.ReadDir(mp); err == nil && len(ents) == 0 && s.cfg.Snapshots != nil {
				return true
			}
		}
	}
	return false
}

func (s *Service) readStackSnapshotMeta(ctx context.Context, row store.BackupDestination, d runfile.Destination, snapshotID string) (StackSnapshot, error) {
	raw, err := s.readSnapshotMetaFile(ctx, row, d, snapshotID, runfile.MetaStackFile)
	if err != nil {
		return StackSnapshot{}, err
	}
	snap, err := DecodeStackSnapshot(raw)
	if err != nil {
		var nf *NewerFormatError
		if errors.As(err, &nf) {
			return StackSnapshot{}, invalid("unsupported_snapshot_format", "%s", nf.Error())
		}
		return StackSnapshot{}, invalid("invalid_snapshot", "%v", err)
	}
	return snap, nil
}

// readSnapshotMetaFile reads one metadata file (runfile.MetaStackFile or
// runfile.MetaServerFile) of a snapshot inside the runner's sandbox.
func (s *Service) readSnapshotMetaFile(ctx context.Context, row store.BackupDestination, d runfile.Destination, snapshotID, file string) ([]byte, error) {
	seq := restoreSeq.Add(1)
	dir := filepath.Join(s.cfg.RunDir, fmt.Sprintf("restore-meta-%d-%d-%d", row.ID, s.now().UnixNano(), seq))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	metaPath := filepath.Join(dir, "meta.json")
	spec := &runfile.Spec{
		Version:  runfile.Version,
		Backup:   "restore-meta",
		WorkDir:  dir,
		CacheDir: s.cfg.CacheDir,
		Restore: &runfile.RestoreSpec{
			Snapshot: snapshotID,
			MetaPath: metaPath,
			MetaFile: file,
		},
		Destinations: []runfile.Destination{d},
	}
	specPath, statePath := filepath.Join(dir, "spec.json"), filepath.Join(dir, "state.json")
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		return nil, err
	}
	rctx, cancel := context.WithTimeout(ctx, restoreMetaTimeout)
	defer cancel()
	unit := fmt.Sprintf("homelab-backup-restore-meta-%d-%d", row.ID, seq)
	_, runErr := s.launch(rctx, unit, "Homelab backup restore metadata: "+row.Name, specPath, statePath, nil, nil, true, "--restore")
	st, err := runfile.ReadState(statePath)
	if err != nil {
		msg := "reading snapshot metadata left no result"
		if runErr != nil {
			msg = "reading snapshot metadata failed: " + runErr.Error()
		}
		return nil, &BrowseUnreachableError{Msg: msg}
	}
	if st.Restore == nil {
		msg := st.Error
		if msg == "" {
			msg = "reading snapshot metadata left no result"
		}
		return nil, &BrowseUnreachableError{Msg: msg}
	}
	if st.Restore.Status != runfile.RestoreStatusOK {
		return nil, restoreStatusError(*st.Restore)
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, fmt.Errorf("read restored %s: %w", path.Base(file), err)
	}
	return raw, nil
}

func (s *Service) runRestoreFolders(ctx context.Context, row store.BackupDestination, d runfile.Destination, snapshotID string, folders []runfile.RestoreFolder, rwPaths []string) error {
	seq := restoreSeq.Add(1)
	dir := filepath.Join(s.cfg.RunDir, fmt.Sprintf("restore-%d-%d-%d", row.ID, s.now().UnixNano(), seq))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	spec := &runfile.Spec{
		Version:  runfile.Version,
		Backup:   "restore",
		WorkDir:  dir,
		CacheDir: s.cfg.CacheDir,
		Restore: &runfile.RestoreSpec{
			Snapshot: snapshotID,
			Folders:  folders,
		},
		Destinations: []runfile.Destination{d},
	}
	specPath, statePath := filepath.Join(dir, "spec.json"), filepath.Join(dir, "state.json")
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		return err
	}
	unit := fmt.Sprintf("homelab-backup-restore-%d-%d", row.ID, seq)
	_, runErr := s.launchWithCaps(ctx, unit, "Homelab backup restore: "+row.Name, specPath, statePath, rwPaths, nil, restoreRunnerCaps, true, "--restore")
	st, err := runfile.ReadState(statePath)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if runErr != nil {
			return fmt.Errorf("restore runner failed: %w", runErr)
		}
		return errors.New("restore runner left no state")
	}
	if st.Restore == nil {
		if st.Error != "" {
			return errors.New(st.Error)
		}
		return errors.New("restore runner left no result")
	}
	if st.Restore.Status != runfile.RestoreStatusOK {
		return restoreStatusError(*st.Restore)
	}
	return nil
}

func restoreStatusError(res runfile.RestoreResult) error {
	msg := res.Error
	if msg == "" {
		msg = "could not restore from the backup repository"
	}
	switch res.Status {
	case runfile.RestoreStatusNotFound:
		return &BrowseNotFoundError{Code: "unknown_snapshot", Msg: msg}
	case runfile.RestoreStatusRepoNotFound:
		return invalid("repository_not_found", "%s", msg)
	case runfile.RestoreStatusWrongPass:
		return invalid("wrong_password", "%s", msg)
	case runfile.RestoreStatusOldFormat:
		return invalid("unsupported_repository_format", "%s", msg)
	case runfile.RestoreStatusUnreachable:
		return &BrowseUnreachableError{Msg: msg}
	default:
		return errors.New(msg)
	}
}

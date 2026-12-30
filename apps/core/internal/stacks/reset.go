package stacks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"syscall"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/journal"
	"homelab-ngx.com/core/internal/store"
)

// StackSnapshotter takes a one-off backup snapshot of a stack's declared data
// directories. The backups service provides it in the daemon; nil in tests.
type StackSnapshotter interface {
	// StackSnapshotDestination names the restic destination a snapshot uses,
	// or "" when none is ready.
	StackSnapshotDestination(ctx context.Context, stack string) (string, error)
	// TakeStackSnapshot takes the snapshot and returns its restic id.
	TakeStackSnapshot(ctx context.Context, stack string) (string, error)
}

// UseStackSnapshotter connects stacks to the backup snapshotter.
func (s *Service) UseStackSnapshotter(sn StackSnapshotter) {
	s.mu.Lock()
	s.snapshotter = sn
	s.mu.Unlock()
}

// resetAppDataView builds the StackResetAppData field of a stack's view.
func (s *Service) resetAppDataView(ctx context.Context, r store.Stack, m Manifest, running bool) *StackResetAppData {
	var prepare, after, restored string
	if m.Backup != nil {
		prepare, after, restored = m.Backup.Prepare, m.Backup.After, m.Backup.Restored
	}
	bs := s.backupFoldersFor(ctx, r, m, running, prepare, after, restored)
	info := &StackResetAppData{Folders: make([]StackResetFolder, 0, len(bs))}
	for _, f := range bs {
		info.Folders = append(info.Folders, StackResetFolder{
			Key: f.Key, Label: f.Label, Path: f.HostPath, Error: f.Error,
		})
	}
	if len(bs) == 0 {
		return info
	}
	s.mu.Lock()
	snap := s.snapshotter
	s.mu.Unlock()
	if snap != nil {
		dest, err := snap.StackSnapshotDestination(ctx, r.Name)
		if err == nil {
			info.BackupDestination = dest
		} else {
			s.log.Warn("backup destination for reset app data not read", "stack", r.Name, "error", err)
		}
	}
	return info
}

// resetFolders checks that stack may have its app data reset and returns the
// manifest's declared data directories resolved to host paths.
func (s *Service) resetFolders(ctx context.Context, r store.Stack) ([]BackupFolder, error) {
	if err := s.readyToRun(ctx, r); err != nil {
		return nil, err
	}
	if r.Generation == 0 {
		return nil, httpx.Conflict("not_installed", "stack %q is not installed yet", r.Name)
	}
	bs, err := s.backupStackFor(ctx, r)
	if err != nil {
		return nil, err
	}
	if len(bs.Folders) == 0 {
		return nil, httpx.Conflict("no_data_folders",
			"stack %q declares no data folders; use Browse Stack Directories to manage its files", r.Name)
	}
	for _, f := range bs.Folders {
		if f.Error != "" || f.HostPath == "" {
			why := f.Error
			if why == "" {
				why = "its host directory could not be resolved"
			}
			return nil, httpx.Conflict("data_folder_unavailable",
				"stack %q's data folder %s cannot be cleared: %s", r.Name, f.Label, why)
		}
	}
	return bs.Folders, nil
}

// ResetAppData optionally takes a backup snapshot, stops the stack, clears the
// contents of each manifest data directory and starts the stack again. It
// returns the cleared host paths and the snapshot id when one was taken.
func (s *Service) ResetAppData(ctx context.Context, name string, takeBackup bool) (StackResetAppDataResult, error) {
	if _, err := s.row(ctx, name); err != nil {
		return StackResetAppDataResult{}, err
	}
	o, err := s.begin(ctx, name, opResetAppData)
	if err != nil {
		return StackResetAppDataResult{}, err
	}
	finished := false
	var opErr error
	res := StackResetAppDataResult{ClearedPaths: []string{}}
	defer func() {
		if !finished {
			s.finish(name, o, opErr)
		}
	}()
	s.mu.Lock()
	bg := s.ctx
	s.mu.Unlock()
	opErr = s.resetAppData(bg, o, name, takeBackup, &res)
	s.finish(name, o, opErr)
	finished = true
	if opErr != nil {
		return StackResetAppDataResult{}, opErr
	}
	return res, nil
}

func (s *Service) resetAppData(ctx context.Context, o *operation, name string, takeBackup bool, res *StackResetAppDataResult) error {
	r, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	folders, err := s.resetFolders(ctx, r)
	if err != nil {
		return err
	}
	var snap StackSnapshotter
	if takeBackup {
		s.mu.Lock()
		snap = s.snapshotter
		s.mu.Unlock()
		if snap == nil {
			return httpx.Conflict("no_backup_destination", "no backup destination is configured to take a snapshot")
		}
		dest, err := snap.StackSnapshotDestination(ctx, name)
		if err != nil {
			return err
		}
		if dest == "" {
			return httpx.Conflict("no_backup_destination", "no ready backup destination is configured to take a snapshot")
		}
	}
	// Check every start gate before anything is stopped or cleared.
	if err := s.startCheck(ctx, name)(r); err != nil {
		return err
	}
	g, err := s.generation(ctx, r)
	if err != nil {
		return err
	}
	m, err := s.genManifest(g)
	if err != nil {
		return err
	}
	if _, err := s.reconcileForStart(ctx, r, g, m, o); err != nil {
		return err
	}

	if takeBackup {
		s.phase(o, "taking a backup snapshot")
		id, err := snap.TakeStackSnapshot(ctx, name)
		if err != nil {
			return httpx.BadGateway("snapshot_failed", "the backup snapshot could not be taken: %v", err)
		}
		res.SnapshotId = id
	}
	s.phase(o, "stopping the container")
	if err := s.stop(ctx, o, name); err != nil {
		return fmt.Errorf("stopping the stack: %w", err)
	}
	// Resolve the folders again after the stop: while the container ran, the
	// stack could have changed its own links.
	r, err = s.row(ctx, name)
	if err != nil {
		return err
	}
	folders, err = s.resetFolders(ctx, r)
	if err != nil {
		return err
	}
	s.phase(o, "clearing app data")
	cleared, err := clearDataFolders(ctx, folders, s.chown)
	if err != nil {
		return err
	}
	res.ClearedPaths = cleared
	s.phase(o, "starting the container")
	if err := s.start(ctx, o, name); err != nil {
		return fmt.Errorf("starting the stack: %w", err)
	}
	if res.SnapshotId != "" {
		s.event(name, journal.Info, "reset app data: cleared %d paths, snapshot %s", len(res.ClearedPaths), res.SnapshotId)
	} else {
		s.event(name, journal.Info, "reset app data: cleared %d paths", len(res.ClearedPaths))
	}
	s.log.Info("stack app data reset", "stack", name, "paths", res.ClearedPaths, "snapshot_id", res.SnapshotId)
	return nil
}

type clearedDir struct {
	path     string
	mode     os.FileMode
	uid, gid int
}

// clearDataFolders deletes everything inside each declared host path and leaves
// every directory empty with its original mode and owner. Duplicate paths are
// cleared once; nested declared directories are captured first, then recreated
// after their parent is cleared. A path that does not exist is left alone.
func clearDataFolders(ctx context.Context, folders []BackupFolder, chown func(context.Context, string, int, int, bool) error) ([]string, error) {
	seen := map[string]bool{}
	paths := make([]string, 0, len(folders))
	for _, f := range folders {
		if f.HostPath == "" || seen[f.HostPath] {
			continue
		}
		seen[f.HostPath] = true
		paths = append(paths, f.HostPath)
	}
	metas := make([]clearedDir, 0, len(paths))
	cleared := make([]string, 0, len(paths))
	for _, path := range paths {
		fi, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", path)
		}
		mode := fi.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
		uid, gid := -1, -1
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			uid, gid = int(st.Uid), int(st.Gid)
		}
		metas = append(metas, clearedDir{path: path, mode: mode, uid: uid, gid: gid})
		cleared = append(cleared, path)
	}
	for _, m := range metas {
		entries, err := os.ReadDir(m.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			child := filepath.Join(m.path, e.Name())
			if err := os.RemoveAll(child); err != nil {
				return nil, fmt.Errorf("removing %s: %w", child, err)
			}
		}
	}
	order := append([]clearedDir(nil), metas...)
	sort.SliceStable(order, func(i, j int) bool {
		if len(order[i].path) != len(order[j].path) {
			return len(order[i].path) < len(order[j].path)
		}
		return order[i].path < order[j].path
	})
	for _, m := range order {
		if _, err := os.Stat(m.path); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(m.path, m.mode.Perm()); err != nil {
				return nil, fmt.Errorf("recreating %s: %w", m.path, err)
			}
		} else if err != nil {
			return nil, err
		}
		if err := os.Chmod(m.path, m.mode); err != nil {
			return nil, fmt.Errorf("restoring mode of %s: %w", m.path, err)
		}
		if m.uid >= 0 && m.gid >= 0 {
			if err := chown(ctx, m.path, m.uid, m.gid, false); err != nil {
				return nil, fmt.Errorf("restoring owner of %s: %w", m.path, err)
			}
		}
	}
	return cleared, nil
}

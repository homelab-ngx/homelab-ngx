package stacks

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/journal"
)

const previousMetaFile = ".homelab-previous.json"

type previousCopyMeta struct {
	CreatedAt time.Time `json:"created_at"`
	SizeBytes int64     `json:"size_bytes"`
}

type cachedPreviousCopy struct {
	modUnixNano int64
	copy        StackPreviousCopy
}

type previousCopyLocation struct {
	Path     string
	OnSystem bool
}

func (s *Service) lockPrevCopyOp(name string) (func(), error) {
	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return nil, shuttingDown()
	}
	if o := s.ops[name]; o != nil && o.finished.IsZero() {
		err := httpx.Conflict("busy", "stack %q is busy with a %s (%s)", name, o.kind, o.phase)
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()

	s.prevCopyMu.Lock()
	if s.prevCopyBusy == nil {
		s.prevCopyBusy = map[string]bool{}
	}
	if s.prevCopyBusy[name] {
		s.prevCopyMu.Unlock()
		return nil, httpx.Conflict("busy", "stack %q is busy with a restore or previous-copy change", name)
	}
	s.prevCopyBusy[name] = true
	s.prevCopyMu.Unlock()

	return func() {
		s.prevCopyMu.Lock()
		delete(s.prevCopyBusy, name)
		s.prevCopyMu.Unlock()
	}, nil
}

// resolvePreviousCopy finds <name>.old beside the stack's resolved state
// directory, falling back to the configured app-data folder or /var so a
// previous copy is never hidden if the active state moved.
func (s *Service) resolvePreviousCopy(ctx context.Context, name string, loc stateLocation) (previousCopyLocation, bool) {
	oldName := name + ".old"
	seen := map[string]bool{}
	check := func(dir string, onSystem bool) (previousCopyLocation, bool) {
		if dir == "" {
			return previousCopyLocation{}, false
		}
		p := filepath.Join(dir, oldName)
		if seen[p] {
			return previousCopyLocation{}, false
		}
		seen[p] = true
		if isDirExact(p) {
			return previousCopyLocation{Path: p, OnSystem: onSystem}, true
		}
		return previousCopyLocation{}, false
	}
	if loc.Path != "" {
		if found, ok := check(filepath.Dir(loc.Path), loc.OnSystem); ok {
			return found, true
		}
	}
	ad := s.appDataInfo(ctx)
	if ad.Path != "" && ad.Mounted {
		if found, ok := check(ad.Path, false); ok {
			return found, true
		}
	}
	if found, ok := check(s.host.StateDir, true); ok {
		return found, true
	}
	return previousCopyLocation{}, false
}

// HasPreviousCopy reports whether stack name currently has a <name>.old copy.
func (s *Service) HasPreviousCopy(ctx context.Context, name string) (bool, error) {
	loc := s.resolveState(ctx, name)
	if loc.Status == stateUnavailable {
		return false, storageUnavailable(name, loc.Array)
	}
	_, ok := s.resolvePreviousCopy(ctx, name, loc)
	return ok, nil
}

func (s *Service) previousCopyView(ctx context.Context, name string, loc stateLocation) *StackPreviousCopy {
	prev, ok := s.resolvePreviousCopy(ctx, name, loc)
	if !ok {
		return nil
	}
	if meta, err := readPreviousMeta(prev.Path); err == nil && !meta.CreatedAt.IsZero() {
		return &StackPreviousCopy{
			CreatedAt: meta.CreatedAt.UTC(),
			SizeBytes: meta.SizeBytes,
			Path:      prev.Path,
			OnSystem:  prev.OnSystem,
		}
	}
	fi, err := os.Stat(prev.Path)
	if err != nil {
		return nil
	}
	modNano := fi.ModTime().UnixNano()
	s.prevCopyMu.Lock()
	if s.prevCopyCache != nil {
		if cached, hit := s.prevCopyCache[prev.Path]; hit && cached.modUnixNano == modNano {
			cp := cached.copy
			s.prevCopyMu.Unlock()
			return &cp
		}
	}
	s.prevCopyMu.Unlock()

	cp := StackPreviousCopy{
		CreatedAt: fi.ModTime().UTC(),
		SizeBytes: dirSizeBytes(prev.Path),
		Path:      prev.Path,
		OnSystem:  prev.OnSystem,
	}
	s.prevCopyMu.Lock()
	if s.prevCopyCache == nil {
		s.prevCopyCache = map[string]cachedPreviousCopy{}
	}
	s.prevCopyCache[prev.Path] = cachedPreviousCopy{modUnixNano: modNano, copy: cp}
	s.prevCopyMu.Unlock()
	return &cp
}

func (s *Service) invalidatePreviousCopyCache(path string) {
	s.prevCopyMu.Lock()
	if s.prevCopyCache != nil {
		delete(s.prevCopyCache, path)
	}
	s.prevCopyMu.Unlock()
}

func readPreviousMeta(dir string) (previousCopyMeta, error) {
	b, err := os.ReadFile(filepath.Join(dir, previousMetaFile))
	if err != nil {
		return previousCopyMeta{}, err
	}
	var meta previousCopyMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		return previousCopyMeta{}, err
	}
	return meta, nil
}

func writePreviousMeta(dir string, createdAt time.Time) (int64, error) {
	size := dirSizeBytes(dir)
	meta := previousCopyMeta{
		CreatedAt: createdAt.UTC(),
		SizeBytes: size,
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return size, err
	}
	b = append(b, '\n')
	if err := writeAtomic(filepath.Join(dir, previousMetaFile), b, 0o600); err != nil {
		return size, err
	}
	_ = os.Chtimes(dir, createdAt, createdAt)
	return size, nil
}

func clearPreviousMeta(dir string) {
	_ = os.Remove(filepath.Join(dir, previousMetaFile))
}

// dirSizeBytes computes the disk space used under root on the same filesystem,
// counting hard-linked files once and skipping previousMetaFile.
func dirSizeBytes(root string) int64 {
	fi, err := os.Lstat(root)
	if err != nil {
		return 0
	}
	top, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	dev := uint64(top.Dev)
	seen := map[uint64]bool{}
	var total int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p != root && filepath.Dir(p) == root && d.Name() == previousMetaFile {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return nil
		}
		if uint64(st.Dev) != dev {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if uint64(st.Nlink) > 1 {
			if seen[uint64(st.Ino)] {
				return nil
			}
			seen[uint64(st.Ino)] = true
		}
		if st.Blocks > 0 {
			total += int64(st.Blocks) * 512
		} else if info.Size() > 0 {
			total += info.Size()
		}
		return nil
	})
	return total
}

// createFreshStateDir creates a new stack state directory (subvolume on
// app-data bcachefs, or plain 0700 directory on /var) at target.
func (s *Service) createFreshStateDir(ctx context.Context, target string, onSystem bool) error {
	if !onSystem && s.appData != nil {
		if err := s.appData.CreateAppDataSubvolume(ctx, target); err != nil {
			return fmt.Errorf("creating stack state subvolume %s: %w", target, err)
		}
		return nil
	}
	if err := mkdirs(0o700, target); err != nil {
		return fmt.Errorf("creating stack state directory %s: %w", target, err)
	}
	return nil
}

// deleteStateDir deletes a stack state directory or subvolume (such as
// <name>.old or <name>.restore).
func (s *Service) deleteStateDir(ctx context.Context, target string, onSystem bool) error {
	if !onSystem && s.appData != nil {
		return s.appData.DeleteAppDataSubvolume(ctx, target)
	}
	return os.RemoveAll(target)
}

// scaffoldContainerRoot creates the minimal OS tree nspawn requires inside
// stateDir/root so restoring state folders into root/ still boots cleanly.
func scaffoldContainerRoot(stateDir string) error {
	root := filepath.Join(stateDir, "root")
	if err := mkdirs(0o755, root, filepath.Join(root, "etc"), filepath.Join(root, "usr"),
		filepath.Join(root, "var"), filepath.Join(root, "var/lib")); err != nil {
		return err
	}
	osRelease := filepath.Join(root, "etc", "os-release")
	if !exists(osRelease) {
		if err := writeFile(osRelease, "", 0o644); err != nil {
			return err
		}
	}
	return nil
}

// RemovePreviousCopy deletes stack name's <name>.old previous state copy.
func (s *Service) RemovePreviousCopy(ctx context.Context, name string) (Stack, error) {
	if _, err := s.row(ctx, name); err != nil {
		return Stack{}, err
	}
	unlock, err := s.lockPrevCopyOp(name)
	if err != nil {
		return Stack{}, err
	}
	defer unlock()

	loc := s.resolveState(ctx, name)
	if loc.Status == stateUnavailable {
		return Stack{}, storageUnavailable(name, loc.Array)
	}
	if loc.Status == stateReadOnly {
		return Stack{}, storageReadOnly(name, loc.Array)
	}
	prev, ok := s.resolvePreviousCopy(ctx, name, loc)
	if !ok {
		return Stack{}, httpx.NotFound("no_previous_copy", "stack %q has no previous copy", name)
	}
	if !prev.OnSystem {
		ad := s.appDataInfo(ctx)
		if ad.Path != "" && !ad.Mounted {
			return Stack{}, storageUnavailable(name, ad.PoolLabel)
		}
		if ad.Path != "" && ad.ReadOnly {
			return Stack{}, storageReadOnly(name, ad.PoolLabel)
		}
	}
	if err := s.deleteStateDir(ctx, prev.Path, prev.OnSystem); err != nil {
		return Stack{}, fmt.Errorf("removing previous copy %s: %w", prev.Path, err)
	}
	s.invalidatePreviousCopyCache(prev.Path)
	s.log.Info("removed stack previous copy", "stack", name, "path", prev.Path)
	s.event(name, journal.Info, "removed previous copy (%s)", prev.Path)
	return s.Get(ctx, name)
}

// SwapPreviousCopy swaps stack name's active state directory with its
// <name>.old previous copy. If the stack is running, it is stopped for the swap
// and started again afterwards.
func (s *Service) SwapPreviousCopy(ctx context.Context, name string) (Stack, error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	unlock, err := s.lockPrevCopyOp(name)
	if err != nil {
		return Stack{}, err
	}
	defer unlock()

	if s.frozen(ctx, name) {
		return Stack{}, stackFrozen(name)
	}
	loc := s.resolveState(ctx, name)
	switch loc.Status {
	case stateUnavailable:
		return Stack{}, storageUnavailable(name, loc.Array)
	case stateReadOnly:
		return Stack{}, storageReadOnly(name, loc.Array)
	case stateMissing:
		return Stack{}, stateMissingErr(name)
	}
	prev, ok := s.resolvePreviousCopy(ctx, name, loc)
	if !ok {
		return Stack{}, httpx.NotFound("no_previous_copy", "stack %q has no previous copy", name)
	}
	parent := filepath.Dir(loc.Path)
	if filepath.Dir(prev.Path) != parent {
		return Stack{}, httpx.Conflict("storage_mismatch",
			"stack %q's previous copy (%s) is not in the same folder as its current state (%s)", name, prev.Path, loc.Path)
	}

	swapPath := filepath.Join(parent, name+".swap")
	if exists(swapPath) {
		return Stack{}, httpx.Conflict("swap_in_progress", "temporary swap folder %s already exists", swapPath)
	}

	wasRunning := s.isRunning(ctx, name)
	if wasRunning {
		if err := s.stopSync(ctx, name); err != nil {
			return Stack{}, fmt.Errorf("stopping stack %q before swap: %w", name, err)
		}
		if !s.isStopped(ctx, name) {
			return Stack{}, httpx.Conflict("stop_failed", "stack %q did not stop before swap", name)
		}
	}

	if err := os.Rename(loc.Path, swapPath); err != nil {
		return Stack{}, fmt.Errorf("moving current state aside: %w", err)
	}
	if err := os.Rename(prev.Path, loc.Path); err != nil {
		_ = os.Rename(swapPath, loc.Path)
		return Stack{}, fmt.Errorf("moving previous copy into place: %w", err)
	}
	if err := os.Rename(swapPath, prev.Path); err != nil {
		_ = os.Rename(loc.Path, prev.Path)
		_ = os.Rename(swapPath, loc.Path)
		return Stack{}, fmt.Errorf("saving previous state as %s: %w", prev.Path, err)
	}

	clearPreviousMeta(loc.Path)
	if _, err := writePreviousMeta(prev.Path, s.now()); err != nil {
		s.log.Warn("previous copy metadata not written after swap", "stack", name, "error", err)
	}
	s.invalidatePreviousCopyCache(prev.Path)
	if err := scaffoldContainerRoot(loc.Path); err != nil {
		s.log.Warn("container root scaffold check failed after swap", "stack", name, "error", err)
	}
	if running, merr := s.runningManifest(ctx, r); merr == nil && running.Present {
		_ = s.renderVars(ctx, name, running)
	}
	s.refreshHostIDs(ctx, name)

	s.log.Info("swapped stack state with previous copy", "stack", name, "path", loc.Path)
	s.event(name, journal.Info, "swapped state with previous copy")

	if wasRunning {
		sk, serr := s.Start(ctx, name)
		if serr != nil {
			s.log.Warn("stack swapped back but could not start automatically", "stack", name, "error", serr)
			return s.Get(ctx, name)
		}
		return sk, nil
	}
	return s.Get(ctx, name)
}

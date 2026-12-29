package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

// bindMount is one BindReadOnlyPaths=src:dst entry for the runner unit.
type bindMount struct {
	src string
	dst string
	key snapKey
}

type snapKey struct {
	mount string
	id    string
}

type snapTarget struct {
	path      string
	fail      *string
	excludes  *[]string
	stackIdx  int // -1 for custom path folders
	folderIdx int
}

type stackFolderKey struct {
	stackIdx  int
	folderIdx int
}

type nestedSnap struct {
	src string
	rel string
	key snapKey
}

// snapSource holds the bcachefs snapshot source(s) for one folder so a stack
// folder can bind the same snapshot at its stable /stack/<key> path too.
type snapSource struct {
	root   string
	key    snapKey
	nested []nestedSnap
}

type plannedSnap struct {
	key        snapKey
	path       string
	targetIdxs []int
}

type bindCandidate struct {
	src       string
	dst       string
	key       snapKey
	targetIdx int
}

type runSnapshotEntry struct {
	array string
	path  string
	runID int64
}

func arrayKey(mountpoint string) string {
	return filepath.Base(filepath.Clean(mountpoint))
}

func snapshotLeftKey(mountpoint string) string {
	return "snapshot-left:" + arrayKey(mountpoint)
}

func snapshotPath(arrayMount, subvolID string, runID int64) string {
	return filepath.Join(arrayMount, storage.SnapshotsDir, fmt.Sprintf("%s@run-%d", subvolID, runID))
}

func stageSnapshotPath(arrayMount, subvolID string, runID int64) string {
	return filepath.Join(arrayMount, storage.SnapshotsDir, fmt.Sprintf("%s-stage@run-%d", subvolID, runID))
}

// parseRunSnapshot parses a snapshot directory name of the form
// `<id>@run-<run-id>` (or `<id>-stage@run-<run-id>`).
func parseRunSnapshot(name string) (int64, bool) {
	idx := strings.LastIndex(name, "@run-")
	if idx <= 0 {
		return 0, false
	}
	id, err := strconv.ParseInt(name[idx+len("@run-"):], 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// formatBindReadOnly formats a BindReadOnlyPaths=src:dst value for systemd-run,
// escaping characters that systemd treats as separators.
func formatBindReadOnly(src, dst string) string {
	return escapeSystemdBindPath(src) + ":" + escapeSystemdBindPath(dst)
}

func escapeSystemdBindPath(p string) string {
	if !strings.ContainsAny(p, " \t\n\r:\\\"'") {
		return p
	}
	var b strings.Builder
	b.Grow(len(p) + 4)
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case ' ', '\t', ':', '\\', '"', '\'':
			b.WriteByte('\\')
		}
		b.WriteByte(p[i])
	}
	return b.String()
}

// encodeSteps marshals run steps for SQLite storage.
func encodeSteps(steps []BackupRunStep) string {
	if len(steps) == 0 {
		return "[]"
	}
	b, err := json.Marshal(steps)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// decodeSteps unmarshals run steps from SQLite storage. Always returns a
// non-nil slice so JSON responses emit [] instead of null.
func decodeSteps(raw string) []BackupRunStep {
	if raw == "" || raw == "[]" {
		return []BackupRunStep{}
	}
	var steps []BackupRunStep
	if err := json.Unmarshal([]byte(raw), &steps); err != nil || steps == nil {
		return []BackupRunStep{}
	}
	return steps
}

func (s *Service) saveSteps(ctx context.Context, runID int64, steps []BackupRunStep) {
	if err := s.q.UpdateBackupRunSteps(context.WithoutCancel(ctx), store.UpdateBackupRunStepsParams{
		Steps: encodeSteps(steps),
		ID:    runID,
	}); err != nil {
		s.log.Warn("save backup run steps", "run_id", runID, "error", err)
	}
}

func (s *Service) loadSteps(ctx context.Context, runID int64) []BackupRunStep {
	row, err := s.q.GetBackupRun(ctx, runID)
	if err != nil {
		return []BackupRunStep{}
	}
	return decodeSteps(row.Steps)
}

func upsertStep(steps *[]BackupRunStep, step BackupRunStep) {
	for i := range *steps {
		if (*steps)[i].Kind == step.Kind {
			(*steps)[i] = step
			return
		}
	}
	*steps = append(*steps, step)
}

func findStep(steps []BackupRunStep, kind BackupStepKind) *BackupRunStep {
	for i := range steps {
		if steps[i].Kind == kind {
			return &steps[i]
		}
	}
	return nil
}

// prepareSnapshots finds every bcachefs subvolume holding or nested under a
// source folder (both custom paths and stack folders), snapshots each distinct
// subvolume read-only to `/<array>/.snapshots/<subvol-id>@run-<run-id>`, and
// returns the live-path bind mounts, per-stack-folder snapshot sources (for
// binding at /stack/<key>), and the count of folders read live (e.g. ext4).
func (s *Service) prepareSnapshots(ctx context.Context, runID int64, p *plan, steps *[]BackupRunStep, log *slog.Logger) (binds []bindMount, snapSources map[stackFolderKey]snapSource, liveCount int, takenCount int, cancelled bool) {
	var targets []snapTarget
	for i := range p.spec.Folders {
		f := &p.spec.Folders[i]
		if f.Fail != "" || f.Path == "" {
			continue
		}
		targets = append(targets, snapTarget{
			path: f.Path, fail: &f.Fail, excludes: &f.Excludes, stackIdx: -1, folderIdx: i,
		})
	}
	for si := range p.spec.Stacks {
		sk := &p.spec.Stacks[si]
		if sk.Fail != "" {
			continue
		}
		for fi := range sk.Folders {
			sf := &sk.Folders[fi]
			if sf.Fail != "" || sf.Path == "" {
				continue
			}
			targets = append(targets, snapTarget{
				path: sf.Path, fail: &sf.Fail, excludes: &sf.Excludes, stackIdx: si, folderIdx: fi,
			})
		}
	}

	sn := s.snapshots()
	if sn == nil {
		return nil, nil, len(targets), 0, false
	}

	arraysByMount := map[string]MountedArray{}
	for _, a := range sn.MountedArrays(ctx) {
		arraysByMount[filepath.Clean(a.Mountpoint)] = a
	}

	subsByMount := map[string][]Subvolume{}
	listErrByMount := map[string]error{}
	planned := map[snapKey]*plannedSnap{}
	stubs := map[snapKey]map[string]bool{}
	var candidates []bindCandidate
	plannedSources := map[stackFolderKey]struct {
		targetIdx int
		source    snapSource
	}{}

	addPlanned := func(mp string, sv Subvolume, targetIdx int) {
		k := snapKey{mount: mp, id: sv.ID}
		ps, ok := planned[k]
		if !ok {
			ps = &plannedSnap{key: k, path: sv.Path}
			planned[k] = ps
		}
		if !slices.Contains(ps.targetIdxs, targetIdx) {
			ps.targetIdxs = append(ps.targetIdxs, targetIdx)
		}
	}

	for i := range targets {
		t := &targets[i]
		livePath := filepath.Clean(t.path)
		canonPath := storage.Canonical(livePath)
		mp := sn.BcachefsMount(canonPath)
		if mp == "" {
			liveCount++
			continue
		}
		mp = filepath.Clean(mp)
		if fi, err := os.Stat(canonPath); err != nil || !fi.IsDir() {
			// Let the runner report the missing or non-directory source.
			continue
		}
		if canonPath == mp && !slices.Contains(*t.excludes, "/"+storage.SnapshotsDir) {
			*t.excludes = append(*t.excludes, "/"+storage.SnapshotsDir)
		}

		subs, loaded := subsByMount[mp]
		lerr, hadErr := listErrByMount[mp]
		if !loaded && !hadErr {
			raw, err := sn.ListSubvolumesRecursive(ctx, mp)
			if err != nil {
				listErrByMount[mp] = err
				lerr, hadErr = err, true
			} else {
				subs = normalizeSubvolumes(mp, raw)
				subsByMount[mp] = subs
			}
		}
		if hadErr {
			*t.fail = fmt.Sprintf("list subvolumes on %s: %s", mp, lerr)
			continue
		}

		hold := holdingSubvolume(mp, canonPath, subs)
		nested := nestedSubvolumes(canonPath, subs)
		addPlanned(mp, hold, i)
		for _, child := range nested {
			addPlanned(mp, child, i)
		}

		// Record bind mount for the source folder itself.
		holdKey := snapKey{mount: mp, id: hold.ID}
		holdSnap := snapshotPath(mp, hold.ID, runID)
		rel, err := filepath.Rel(hold.Path, canonPath)
		if err != nil {
			rel = "."
		}
		srcPath := holdSnap
		if rel != "." {
			srcPath = filepath.Join(holdSnap, rel)
		}
		candidates = append(candidates, bindCandidate{
			src: srcPath, dst: livePath, key: holdKey, targetIdx: i,
		})

		ss := snapSource{root: srcPath, key: holdKey}

		// Record bind mounts for nested subvolumes under this source, and
		// record which ancestor snapshot needs a mountpoint stub directory so
		// systemd can mount the nested snapshot inside a read-only parent
		// snapshot (bcachefs parent snapshots omit nested subvolume dirents).
		scopeSubs := make([]Subvolume, 0, 1+len(nested))
		scopeSubs = append(scopeSubs, hold)
		scopeSubs = append(scopeSubs, nested...)
		for _, child := range nested {
			childKey := snapKey{mount: mp, id: child.ID}
			childRelFromFolder, err := filepath.Rel(canonPath, child.Path)
			if err != nil || childRelFromFolder == "." {
				continue
			}
			childSnap := snapshotPath(mp, child.ID, runID)
			candidates = append(candidates, bindCandidate{
				src:       childSnap,
				dst:       filepath.Join(livePath, childRelFromFolder),
				key:       childKey,
				targetIdx: i,
			})
			ss.nested = append(ss.nested, nestedSnap{src: childSnap, rel: childRelFromFolder, key: childKey})
			anc := nearestAncestorSubvol(child.Path, scopeSubs)
			if anc.ID != "" {
				ancKey := snapKey{mount: mp, id: anc.ID}
				if stubRel, err := filepath.Rel(anc.Path, child.Path); err == nil && stubRel != "." {
					if stubs[ancKey] == nil {
						stubs[ancKey] = map[string]bool{}
					}
					stubs[ancKey][stubRel] = true
				}
			}
		}
		if t.stackIdx >= 0 {
			plannedSources[stackFolderKey{stackIdx: t.stackIdx, folderIdx: t.folderIdx}] = struct {
				targetIdx int
				source    snapSource
			}{targetIdx: i, source: ss}
		}
	}

	if len(planned) == 0 && len(listErrByMount) == 0 {
		return nil, nil, liveCount, 0, false
	}

	snapStarted := s.now()
	upsertStep(steps, BackupRunStep{
		Kind:      BackupStepSnapshots,
		Result:    BackupStepRunning,
		StartedAt: &snapStarted,
	})
	s.saveSteps(ctx, runID, *steps)

	// Warn in the run's log when a Cache array is past 90% full (decision 17).
	warnedArray := map[string]bool{}
	ordered := make([]*plannedSnap, 0, len(planned))
	for _, ps := range planned {
		ordered = append(ordered, ps)
		if !warnedArray[ps.key.mount] {
			warnedArray[ps.key.mount] = true
			if arr, ok := arraysByMount[ps.key.mount]; ok && arr.Role == storage.RoleCache && arr.UsedPercent >= 90 {
				log.Warn("cache array is past 90% full before backup snapshot",
					"array", arr.Label, "path", ps.key.mount, "used_percent", fmt.Sprintf("%.1f", arr.UsedPercent))
			}
		}
	}
	slices.SortFunc(ordered, func(a, b *plannedSnap) int {
		if a.key.mount != b.key.mount {
			return strings.Compare(a.key.mount, b.key.mount)
		}
		if a.path != b.path {
			return strings.Compare(a.path, b.path)
		}
		return strings.Compare(a.key.id, b.key.id)
	})

	madeDirs := map[string]bool{}
	taken := map[snapKey]bool{}
	var firstErr string
	if len(listErrByMount) > 0 {
		for mp, err := range listErrByMount {
			firstErr = fmt.Sprintf("list subvolumes on %s: %s", mp, err)
			break
		}
	}
	snapFailures := len(listErrByMount)

	for _, ps := range ordered {
		if ctx.Err() != nil {
			snapEnd := s.now()
			upsertStep(steps, BackupRunStep{
				Kind:       BackupStepSnapshots,
				Result:     BackupStepCancelled,
				Count:      len(taken),
				StartedAt:  &snapStarted,
				FinishedAt: &snapEnd,
			})
			s.saveSteps(ctx, runID, *steps)
			return nil, nil, liveCount, len(taken), true
		}
		if !madeDirs[ps.key.mount] {
			madeDirs[ps.key.mount] = true
			if fi, err := os.Stat(ps.key.mount); err == nil && fi.IsDir() {
				if err := os.MkdirAll(filepath.Join(ps.key.mount, storage.SnapshotsDir), 0o700); err != nil {
					log.Warn("create .snapshots directory", "array", ps.key.mount, "error", err)
				}
			}
		}
		dst := snapshotPath(ps.key.mount, ps.key.id, runID)
		stubSet := stubs[ps.key]
		err := takeSubvolSnapshot(ctx, sn, ps.key.mount, ps.key.id, ps.path, dst, runID, stubSet)
		if err != nil {
			if ctx.Err() != nil {
				snapEnd := s.now()
				upsertStep(steps, BackupRunStep{
					Kind:       BackupStepSnapshots,
					Result:     BackupStepCancelled,
					Count:      len(taken),
					StartedAt:  &snapStarted,
					FinishedAt: &snapEnd,
				})
				s.saveSteps(ctx, runID, *steps)
				return nil, nil, liveCount, len(taken), true
			}
			snapFailures++
			msg := fmt.Sprintf("snapshot of %s failed: %s", ps.path, err)
			if firstErr == "" {
				firstErr = msg
			}
			log.Warn("backup snapshot failed", "subvolume", ps.path, "dest", dst, "error", err)
			for _, idx := range ps.targetIdxs {
				if *targets[idx].fail == "" {
					*targets[idx].fail = msg
				}
			}
			continue
		}
		taken[ps.key] = true
	}

	// Only bind folders whose snapshots all succeeded.
	var valid []bindMount
	for _, c := range candidates {
		if *targets[c.targetIdx].fail != "" || !taken[c.key] {
			continue
		}
		valid = append(valid, bindMount{src: c.src, dst: c.dst, key: c.key})
	}
	binds = dedupeAndSortBinds(valid)

	snapSources = map[stackFolderKey]snapSource{}
	for k, ps := range plannedSources {
		if *targets[ps.targetIdx].fail != "" || !taken[ps.source.key] {
			continue
		}
		var nested []nestedSnap
		for _, n := range ps.source.nested {
			if taken[n.key] {
				nested = append(nested, n)
			}
		}
		snapSources[k] = snapSource{root: ps.source.root, key: ps.source.key, nested: nested}
	}

	snapEnd := s.now()
	res := BackupStepSuccess
	switch {
	case snapFailures > 0 && len(taken) == 0:
		res = BackupStepFailure
	case snapFailures > 0:
		res = BackupStepPartial
	}
	upsertStep(steps, BackupRunStep{
		Kind:       BackupStepSnapshots,
		Result:     res,
		Count:      len(taken),
		StartedAt:  &snapStarted,
		FinishedAt: &snapEnd,
		Error:      firstErr,
	})
	s.saveSteps(ctx, runID, *steps)
	return binds, snapSources, liveCount, len(taken), false
}

// takeSubvolSnapshot snapshots src to dst read-only. When nested subvolumes
// need to be bind-mounted inside this snapshot, bcachefs omits their dirents
// from a parent snapshot, so we stage a writable snapshot, create the empty
// mountpoint stub directories (preserving parent mtime), take the final
// read-only snapshot from the stage, and delete the stage.
func takeSubvolSnapshot(ctx context.Context, sn Snapshots, mp, id, src, dst string, runID int64, stubSet map[string]bool) error {
	if len(stubSet) == 0 {
		return sn.SnapshotSubvolume(ctx, src, dst, true)
	}
	stage := stageSnapshotPath(mp, id, runID)
	if err := sn.SnapshotSubvolume(ctx, src, stage, false); err != nil {
		return err
	}
	defer func() {
		_ = sn.DeleteSnapshot(context.WithoutCancel(ctx), stage)
	}()
	if err := ensureStubDirs(stage, stubSet); err != nil {
		return err
	}
	return sn.SnapshotSubvolume(ctx, stage, dst, true)
}

func ensureStubDirs(stage string, stubSet map[string]bool) error {
	if fi, err := os.Stat(stage); err != nil || !fi.IsDir() {
		return nil
	}
	rels := make([]string, 0, len(stubSet))
	for r := range stubSet {
		rels = append(rels, r)
	}
	slices.Sort(rels)
	for _, rel := range rels {
		target := filepath.Join(stage, rel)
		if _, err := os.Stat(target); err == nil {
			continue
		}
		parent := filepath.Dir(target)
		parentInfo, hadParent := os.Stat(parent)
		if err := os.MkdirAll(target, 0o755); err != nil {
			return fmt.Errorf("create mountpoint stub %s: %w", rel, err)
		}
		if hadParent == nil {
			_ = os.Chtimes(parent, parentInfo.ModTime(), parentInfo.ModTime())
		}
	}
	return nil
}

// normalizeSubvolumes filters out anything under .snapshots and guarantees the
// array's root subvolume (ID "1") is included.
func normalizeSubvolumes(mp string, raw []Subvolume) []Subvolume {
	snapsRoot := filepath.Join(mp, storage.SnapshotsDir)
	out := make([]Subvolume, 0, len(raw)+1)
	hasRoot := false
	for _, sv := range raw {
		p := filepath.Clean(sv.Path)
		if _, under := storage.Rebase(p, snapsRoot, ""); under {
			continue
		}
		if p == mp {
			hasRoot = true
		}
		out = append(out, Subvolume{ID: sv.ID, Path: p})
	}
	if !hasRoot {
		out = append(out, Subvolume{ID: "1", Path: mp})
	}
	return out
}

// holdingSubvolume returns the deepest subvolume in subs that contains path.
func holdingSubvolume(mp, path string, subs []Subvolume) Subvolume {
	best := Subvolume{ID: "1", Path: mp}
	bestLen := -1
	for _, sv := range subs {
		if path == sv.Path || strings.HasPrefix(path, sv.Path+"/") {
			if len(sv.Path) > bestLen {
				best = sv
				bestLen = len(sv.Path)
			}
		}
	}
	return best
}

// nestedSubvolumes returns every subvolume strictly under path.
func nestedSubvolumes(path string, subs []Subvolume) []Subvolume {
	prefix := path + "/"
	var out []Subvolume
	for _, sv := range subs {
		if strings.HasPrefix(sv.Path, prefix) {
			out = append(out, sv)
		}
	}
	slices.SortFunc(out, func(a, b Subvolume) int {
		if len(a.Path) != len(b.Path) {
			return len(a.Path) - len(b.Path)
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out
}

// nearestAncestorSubvol returns the deepest subvolume in subs that is a strict
// ancestor of path.
func nearestAncestorSubvol(path string, subs []Subvolume) Subvolume {
	var best Subvolume
	for _, sv := range subs {
		if strings.HasPrefix(path, sv.Path+"/") && len(sv.Path) > len(best.Path) {
			best = sv
		}
	}
	return best
}

// dedupeAndSortBinds orders binds shortest destination path first (so parent
// mounts always precede nested child mounts) and drops duplicate or redundant
// binds from the same snapshot.
func dedupeAndSortBinds(in []bindMount) []bindMount {
	slices.SortFunc(in, func(a, b bindMount) int {
		if len(a.dst) != len(b.dst) {
			return len(a.dst) - len(b.dst)
		}
		return strings.Compare(a.dst, b.dst)
	})
	var out []bindMount
	for _, b := range in {
		redundant := false
		for _, prev := range out {
			if prev.dst == b.dst {
				redundant = true
				break
			}
			// If an earlier bind from the exact same snapshot already covers
			// b.dst, b is already visible at the same relative path.
			if prev.key.id != "" && prev.key == b.key && strings.HasPrefix(b.dst, prev.dst+"/") {
				rel, err := filepath.Rel(prev.dst, b.dst)
				if err == nil && filepath.Join(prev.src, rel) == b.src {
					redundant = true
					break
				}
			}
		}
		if !redundant {
			out = append(out, b)
		}
	}
	return out
}

func listRunSnapshotsOn(mountpoint string) ([]runSnapshotEntry, error) {
	dir := filepath.Join(mountpoint, storage.SnapshotsDir)
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []runSnapshotEntry
	for _, e := range ents {
		if id, ok := parseRunSnapshot(e.Name()); ok {
			out = append(out, runSnapshotEntry{
				array: mountpoint,
				path:  filepath.Join(dir, e.Name()),
				runID: id,
			})
		}
	}
	slices.SortFunc(out, func(a, b runSnapshotEntry) int {
		return strings.Compare(a.path, b.path)
	})
	return out, nil
}

// cleanupRunSnapshots deletes every `*@run-<runID>` snapshot across mounted
// bcachefs arrays and returns the completed cleanup step (or nil when the run
// had no snapshots).
func (s *Service) cleanupRunSnapshots(ctx context.Context, runID int64, hadSnapshots bool) *BackupRunStep {
	sn := s.snapshots()
	if sn == nil {
		return nil
	}
	var ours []runSnapshotEntry
	for _, arr := range sn.MountedArrays(ctx) {
		ents, err := listRunSnapshotsOn(filepath.Clean(arr.Mountpoint))
		if err != nil {
			s.log.Warn("list run snapshots for cleanup", "array", arr.Mountpoint, "error", err)
			continue
		}
		for _, e := range ents {
			if e.runID == runID {
				ours = append(ours, e)
			}
		}
	}
	if !hadSnapshots && len(ours) == 0 {
		return nil
	}
	started := s.now()
	deleted := 0
	failed := 0
	firstErr := ""
	for _, e := range ours {
		if err := sn.DeleteSnapshot(ctx, e.path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				deleted++
				continue
			}
			failed++
			if firstErr == "" {
				firstErr = fmt.Sprintf("%s: %s", e.path, err)
			}
			s.log.Warn("delete backup run snapshot failed", "run_id", runID, "path", e.path, "error", err)
			continue
		}
		deleted++
	}
	finished := s.now()
	res := BackupStepSuccess
	switch {
	case failed > 0 && deleted == 0:
		res = BackupStepFailure
	case failed > 0:
		res = BackupStepPartial
	}
	return &BackupRunStep{
		Kind:       BackupStepCleanup,
		Result:     res,
		Count:      deleted,
		StartedAt:  &started,
		FinishedAt: &finished,
		Error:      firstErr,
	}
}

func (s *Service) activeRunIDs(exclude int64) map[int64]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	active := make(map[int64]bool, len(s.running)+len(s.oneOffRuns))
	for _, runID := range s.running {
		if runID > 0 && runID != exclude {
			active[runID] = true
		}
	}
	for runID := range s.oneOffRuns {
		if runID != exclude {
			active[runID] = true
		}
	}
	return active
}

// cleanupOneOffRunFiles removes a finished one-off snapshot's files; real backup
// runs leave theirs to finish and adoption.
func (s *Service) cleanupOneOffRunFiles(runID int64) {
	if runID < oneOffSnapshotMinID {
		return
	}
	_ = os.RemoveAll(s.snapshotRunDir(runID))
	_ = os.Remove(s.snapshotStatePath(runID))
}

// sweepSnapshots deletes every leftover `*@run-*` snapshot on every mounted
// bcachefs array whose run is no longer running. Any snapshot that cannot be
// deleted raises `snapshot-left:<array>`; arrays swept cleanly resolve it.
func (s *Service) sweepSnapshots(ctx context.Context, excludeRunID int64) {
	sn := s.snapshots()
	if sn == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	active := s.activeRunIDs(excludeRunID)
	for _, arr := range sn.MountedArrays(ctx) {
		mp := filepath.Clean(arr.Mountpoint)
		ents, err := listRunSnapshotsOn(mp)
		if err != nil {
			s.log.Warn("sweep run snapshots: read directory failed", "array", mp, "error", err)
			continue
		}
		var firstErr string
		for _, e := range ents {
			if active[e.runID] {
				continue
			}
			if e.runID >= oneOffSnapshotMinID && s.snapshotUnitActive(ctx, e.runID) {
				continue
			}
			if err := sn.DeleteSnapshot(ctx, e.path); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					s.cleanupOneOffRunFiles(e.runID)
					continue
				}
				if firstErr == "" {
					firstErr = fmt.Sprintf("%s: %s", e.path, err)
				}
				s.log.Warn("leftover run snapshot could not be deleted", "array", mp, "path", e.path, "error", err)
				continue
			}
			s.cleanupOneOffRunFiles(e.runID)
		}
		s.reportSnapshotLeft(ctx, arr, mp, firstErr)
	}
}

func (s *Service) reportSnapshotLeft(ctx context.Context, arr MountedArray, mp, detail string) {
	if s.notify == nil {
		return
	}
	key := snapshotLeftKey(mp)
	label := arr.Label
	if label == "" {
		label = arrayKey(mp)
	}
	if detail != "" {
		if _, err := s.notify.Report(ctx, notifications.Problem{
			Key:    key,
			Title:  "Backup snapshot left on " + label,
			Detail: detail,
			Path:   "/storage",
			Event:  "backup.snapshot_left",
			Code:   notifications.CodeSnapshotLeft,
			Fields: notifications.Fields{"array": label, "path": mp, "error": detail},
		}); err != nil {
			s.log.Warn("failed to report leftover snapshot problem", "key", key, "error", err)
		}
		return
	}
	if _, err := s.notify.Resolve(ctx, key); err != nil {
		s.log.Warn("failed to resolve leftover snapshot problem", "key", key, "error", err)
	}
}

func stepResultFromRun(result string) BackupStepResult {
	switch result {
	case ResultSuccess:
		return BackupStepSuccess
	case ResultPartial:
		return BackupStepPartial
	case ResultCancelled:
		return BackupStepCancelled
	default:
		return BackupStepFailure
	}
}

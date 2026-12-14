package backups

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/store"
)

const (
	restorePlanTimeout = 5 * time.Minute
	maxRetainedRestore = 20
)

type subvolumeCreator interface {
	CreateSubvolume(ctx context.Context, path string) error
}

type restoreOp struct {
	view      BackupRestoreOperation
	cancel    context.CancelFunc
	done      chan struct{}
	unit      string // currently running systemd runner unit, if any
	cancelled bool
}

type preparedRestoreFolder struct {
	spec         StackSnapshotFolder
	targetPath   string
	skip         bool
	overridden   bool
	snapshotPath string
}

type preparedRestoreStack struct {
	stack      string
	snapshotID string
	snap       StackSnapshot
	folders    []preparedRestoreFolder
	preErr     string
}

func updateRequiredMessage(coreVersion string) string {
	if strings.TrimSpace(coreVersion) != "" {
		return fmt.Sprintf("Update this server to core %s or later first", strings.TrimSpace(coreVersion))
	}
	return "Update this server first"
}

func restoreUnitName(opID int64, stackIdx int) string {
	return fmt.Sprintf("homelab-backup-restore-%d-%d.service", opID, stackIdx)
}

func (s *Service) restoreDir(opID int64, stackIdx int) string {
	return filepath.Join(s.cfg.RunDir, fmt.Sprintf("restore-%d-%d", opID, stackIdx))
}

func (s *Service) restoreStatePath(opID int64, stackIdx int) string {
	return filepath.Join(s.cfg.StateDir, fmt.Sprintf("restore-%d-%d.json", opID, stackIdx))
}

// runningRestoreName returns a label for an active restore operation, or ""
// when none is running.
func (s *Service) runningRestoreName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeRestore == 0 {
		return ""
	}
	op := s.restores[s.activeRestore]
	if op == nil {
		return ""
	}
	return "restore " + op.view.DestinationName
}

// haltRestore stops an active restore if name matches its runningRestoreName.
func (s *Service) haltRestore(ctx context.Context, name string) (bool, error) {
	s.mu.Lock()
	id := s.activeRestore
	op := s.restores[id]
	if id == 0 || op == nil || "restore "+op.view.DestinationName != name {
		s.mu.Unlock()
		return false, nil
	}
	done := op.done
	s.mu.Unlock()

	err := s.CancelRestore(ctx, id)
	if errors.Is(err, ErrRestoreNotRunning) {
		err = nil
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
	return true, err
}

func (s *Service) mountedArrayPaths(ctx context.Context) []string {
	var out []string
	if sn := s.snapshots(); sn != nil {
		for _, a := range sn.MountedArrays(ctx) {
			if a.Mountpoint != "" {
				out = append(out, filepath.Clean(a.Mountpoint))
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (s *Service) knownPoolMounts() []string {
	if s.cfg.PoolMounts == nil {
		return nil
	}
	raw := s.cfg.PoolMounts()
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			out = append(out, filepath.Clean(p))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

var stdArrayPrefixRE = regexp.MustCompile(`^/(pool|cache)([2-9])?(/|$)`)

func pathUnder(target, base string) bool {
	target = filepath.Clean(target)
	base = filepath.Clean(base)
	return target == base || strings.HasPrefix(target, base+"/")
}

// resolveExistingPath resolves symlinks of the deepest existing ancestor of p.
func resolveExistingPath(p string) string {
	cur := filepath.Clean(p)
	rest := ""
	for {
		if _, err := os.Lstat(cur); err == nil {
			if real, err := filepath.EvalSymlinks(cur); err == nil {
				if rest == "" {
					return filepath.Clean(real)
				}
				return filepath.Join(real, rest)
			}
			return p
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		if rest == "" {
			rest = filepath.Base(cur)
		} else {
			rest = filepath.Join(filepath.Base(cur), rest)
		}
		cur = parent
	}
}

// missingArrayMount returns the unmounted array mountpoint that target sits
// under, or "" when target is on a mounted array or not an array path.
func missingArrayMount(target string, mounted, knownPools []string) string {
	clean := filepath.Clean(target)
	if !filepath.IsAbs(clean) {
		return ""
	}
	resolved := resolveExistingPath(clean)
	for _, m := range mounted {
		if pathUnder(clean, m) || pathUnder(resolved, m) {
			return ""
		}
	}
	for _, kp := range knownPools {
		if pathUnder(clean, kp) || pathUnder(resolved, kp) {
			return kp
		}
	}
	if m := stdArrayPrefixRE.FindStringSubmatch(clean); m != nil {
		return "/" + m[1] + m[2]
	}
	if strings.HasPrefix(clean, "/var/mnt/") {
		rest := strings.TrimPrefix(clean, "/var/mnt/")
		seg, _, _ := strings.Cut(rest, "/")
		if seg != "" {
			return "/var/mnt/" + seg
		}
	}
	return ""
}

func (s *Service) runRestorePlanRunner(ctx context.Context, row store.BackupDestination, req runfile.RestorePlanSpec) (runfile.RestorePlanResult, error) {
	if row.Kind != string(KindRestic) {
		return runfile.RestorePlanResult{}, invalid("invalid_destination", "only a restic destination can be restored")
	}
	unlock, err := s.lockDestinations(ctx, []int64{row.ID})
	if err != nil {
		return runfile.RestorePlanResult{}, err
	}
	defer unlock()

	// Re-read after taking the lock in case settings changed while waiting.
	row, err = s.destination(ctx, row.ID)
	if err != nil {
		return runfile.RestorePlanResult{}, err
	}
	d, _, err := s.destinationSpec(row)
	if err != nil {
		return runfile.RestorePlanResult{}, err
	}

	out, err := s.runShort(ctx, shortRun{
		kind: "restore-plan", desc: "Homelab backup restore plan: " + row.Name, dest: d,
		spec: runfile.Spec{RestorePlan: &req}, timeout: restorePlanTimeout, runnerArgs: []string{"--restore-plan"},
	})
	if err != nil {
		return runfile.RestorePlanResult{}, err
	}
	if out.readErr != nil {
		detail := "could not inspect backup snapshots"
		if out.runErr != nil {
			detail += ": " + out.runErr.Error()
		}
		return runfile.RestorePlanResult{}, invalid("destination_unreachable", "%s", detail)
	}
	st := out.state
	if st.RestorePlan == nil {
		detail := st.Error
		if detail == "" {
			detail = "the restore inspection left no result"
		}
		return runfile.RestorePlanResult{}, invalid("destination_unreachable", "%s", detail)
	}
	if st.RestorePlan.Error != "" {
		return runfile.RestorePlanResult{}, invalid("invalid_restore", "%s", st.RestorePlan.Error)
	}
	return *st.RestorePlan, nil
}

// PlanRestore inspects the selected stack snapshots on restic destination id
// and builds the folder checklist with sizes, default targets, missing-array
// flags and D17 core-version compatibility checks.
func (s *Service) PlanRestore(ctx context.Context, destID int64, in RestorePlanInput) (RestorePlan, error) {
	row, err := s.destination(ctx, destID)
	if err != nil {
		return RestorePlan{}, err
	}
	if row.Kind != string(KindRestic) {
		return RestorePlan{}, invalid("invalid_destination", "only a restic destination can be restored")
	}
	if !in.AllStacks && len(in.Stacks) == 0 {
		return RestorePlan{}, invalid("invalid_restore", "pick at least one stack to restore, or select all stacks")
	}
	req := runfile.RestorePlanSpec{
		ServerID:  strings.TrimSpace(in.ServerId),
		AllStacks: in.AllStacks,
		Stacks:    make([]runfile.RestorePlanStackReq, 0, len(in.Stacks)),
	}
	for _, st := range in.Stacks {
		req.Stacks = append(req.Stacks, runfile.RestorePlanStackReq{
			Stack:      strings.TrimSpace(st.Stack),
			SnapshotID: strings.TrimSpace(st.SnapshotId),
		})
	}

	raw, err := s.runRestorePlanRunner(ctx, row, req)
	if err != nil {
		return RestorePlan{}, err
	}

	mounted := s.mountedArrayPaths(ctx)
	knownPools := s.knownPoolMounts()
	if mounted == nil {
		mounted = []string{}
	}
	appDataPath := ""
	if s.stacks != nil {
		if dir, _, derr := s.stacks.DefaultRestoreStateDir(ctx, "example"); derr == nil && dir != "" {
			appDataPath = filepath.Dir(dir)
		}
	}

	plan := RestorePlan{
		DestinationId:   row.ID,
		DestinationName: row.Name,
		ServerId:        raw.ServerID,
		AppDataPath:     appDataPath,
		Arrays:          mounted,
		Stacks:          make([]RestorePlanStack, 0, len(raw.Stacks)),
	}
	for _, rsk := range raw.Stacks {
		ps := s.evaluatePlanStack(ctx, rsk, mounted, knownPools)
		plan.Stacks = append(plan.Stacks, ps)
	}
	return plan, nil
}

func (s *Service) evaluatePlanStack(ctx context.Context, rsk runfile.RestorePlanStack, mounted, knownPools []string) RestorePlanStack {
	ps := RestorePlanStack{
		Stack:      rsk.Stack,
		SnapshotId: rsk.SnapshotID,
		ShortId:    rsk.ShortID,
		TakenAt:    rsk.TakenAt.UTC(),
		Folders:    []RestorePlanFolder{},
	}
	if rsk.Error != "" {
		ps.ErrorCode = RestorePlanErrNotFound
		ps.Error = rsk.Error
		return ps
	}
	snap, err := DecodeStackSnapshot(rsk.StackJSON)
	if err != nil {
		var nf *NewerFormatError
		if errors.As(err, &nf) {
			ps.CoreVersion = nf.CoreVersion
			ps.UpdateRequired = nf.CoreVersion
			ps.ErrorCode = RestorePlanErrUpdateRequired
			ps.Error = updateRequiredMessage(nf.CoreVersion)
			return ps
		}
		ps.ErrorCode = RestorePlanErrInvalidSnapshot
		ps.Error = err.Error()
		return ps
	}
	if snap.Stack != "" {
		ps.Stack = snap.Stack
	}
	ps.CoreVersion = snap.CoreVersion
	ps.Commit = snap.Commit
	ps.NixpkgsRev = snap.NixpkgsRev
	if !snap.TakenAt.IsZero() {
		ps.TakenAt = snap.TakenAt.UTC()
	}

	if s.stacks != nil {
		if err := s.stacks.CheckRestoreManifest(snap.Manifest, snap.MinVersion, snap.CoreVersion); err != nil {
			if strings.HasPrefix(err.Error(), "Update this server") {
				ps.UpdateRequired = snap.CoreVersion
				ps.ErrorCode = RestorePlanErrUpdateRequired
				ps.Error = err.Error()
			} else {
				ps.ErrorCode = RestorePlanErrInvalidSnapshot
				ps.Error = err.Error()
			}
		}
		if installed, err := s.stacks.IsInstalled(ctx, ps.Stack); err == nil && installed {
			ps.Installed = true
			if ps.ErrorCode == RestorePlanErrNone {
				ps.ErrorCode = RestorePlanErrAlreadyInstalled
				ps.Error = fmt.Sprintf("stack %q is already installed", ps.Stack)
			}
		}
	}

	var defaultStateDir, stateMissing string
	if s.stacks != nil {
		defaultStateDir, stateMissing, _ = s.stacks.DefaultRestoreStateDir(ctx, ps.Stack)
	}
	for _, f := range snap.Folders {
		defTarget, miss := defaultFolderTarget(f, defaultStateDir, stateMissing, mounted, knownPools)
		ps.Folders = append(ps.Folders, RestorePlanFolder{
			Key:              f.Key,
			Label:            f.Label,
			Kind:             f.Kind,
			Variable:         f.Variable,
			OriginalPath:     f.HostPath,
			DefaultTarget:    defTarget,
			SizeBytes:        rsk.FolderSizes[f.SnapshotPath],
			MissingArray:     miss != "",
			MissingArrayPath: miss,
		})
	}
	return ps
}

func defaultFolderTarget(f StackSnapshotFolder, defaultStateDir, stateMissing string, mounted, knownPools []string) (target, missingArray string) {
	if f.Kind == FolderKindState {
		if defaultStateDir != "" {
			rel := f.ContainerPath
			if rel == "" {
				rel = f.Key
			}
			rel = strings.TrimPrefix(rel, "/")
			target = filepath.Join(defaultStateDir, "root", filepath.FromSlash(rel))
			return target, missingArrayMount(target, mounted, knownPools)
		}
		if stateMissing != "" {
			return f.HostPath, stateMissing
		}
		return f.HostPath, missingArrayMount(f.HostPath, mounted, knownPools)
	}
	target = f.HostPath
	return target, missingArrayMount(target, mounted, knownPools)
}

// StartRestore validates the selected stacks and folder targets, then launches
// a single background operation that restores each stack in turn (D11, D12).
func (s *Service) StartRestore(ctx context.Context, destID int64, in RestoreStartInput) (BackupRestoreOperation, error) {
	if s.stacks == nil {
		return BackupRestoreOperation{}, invalid("invalid_restore", "stacks service is not available")
	}
	row, err := s.destination(ctx, destID)
	if err != nil {
		return BackupRestoreOperation{}, err
	}
	if row.Kind != string(KindRestic) {
		return BackupRestoreOperation{}, invalid("invalid_destination", "only a restic destination can be restored")
	}
	if !in.AllStacks && len(in.Stacks) == 0 {
		return BackupRestoreOperation{}, invalid("invalid_restore", "pick at least one stack to restore, or select all stacks")
	}

	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return BackupRestoreOperation{}, ErrShuttingDown
	}
	if s.activeRestore != 0 {
		s.mu.Unlock()
		return BackupRestoreOperation{}, ErrRestoreRunning
	}
	s.mu.Unlock()

	overridesByStack := map[string]map[string]RestoreFolderOverride{}
	planReq := runfile.RestorePlanSpec{
		ServerID:  strings.TrimSpace(in.ServerId),
		AllStacks: in.AllStacks,
		Stacks:    make([]runfile.RestorePlanStackReq, 0, len(in.Stacks)),
	}
	for _, st := range in.Stacks {
		name := strings.TrimSpace(st.Stack)
		planReq.Stacks = append(planReq.Stacks, runfile.RestorePlanStackReq{
			Stack:      name,
			SnapshotID: strings.TrimSpace(st.SnapshotId),
		})
		if len(st.Folders) > 0 {
			m := map[string]RestoreFolderOverride{}
			for _, ov := range st.Folders {
				m[ov.Key] = ov
			}
			overridesByStack[name] = m
		}
	}

	raw, err := s.runRestorePlanRunner(ctx, row, planReq)
	if err != nil {
		return BackupRestoreOperation{}, err
	}

	mounted := s.mountedArrayPaths(ctx)
	knownPools := s.knownPoolMounts()

	prepared := make([]preparedRestoreStack, 0, len(raw.Stacks))
	for _, rsk := range raw.Stacks {
		if rsk.Error != "" {
			if len(raw.Stacks) == 1 {
				return BackupRestoreOperation{}, invalid("snapshot_not_found", "%s", rsk.Error)
			}
			prepared = append(prepared, preparedRestoreStack{
				stack:      rsk.Stack,
				snapshotID: rsk.SnapshotID,
				preErr:     rsk.Error,
			})
			continue
		}
		snap, err := DecodeStackSnapshot(rsk.StackJSON)
		if err != nil {
			var nf *NewerFormatError
			if errors.As(err, &nf) {
				return BackupRestoreOperation{}, invalid("update_required", "%s", updateRequiredMessage(nf.CoreVersion))
			}
			return BackupRestoreOperation{}, invalid("invalid_snapshot", "%s: %v", rsk.Stack, err)
		}
		if snap.Stack == "" {
			snap.Stack = rsk.Stack
		}
		if err := s.stacks.CheckRestoreManifest(snap.Manifest, snap.MinVersion, snap.CoreVersion); err != nil {
			if strings.HasPrefix(err.Error(), "Update this server") {
				return BackupRestoreOperation{}, invalid("update_required", "%s", err.Error())
			}
			return BackupRestoreOperation{}, invalid("invalid_snapshot", "%s: %v", snap.Stack, err)
		}

		defaultStateDir, stateMissing, stateErr := s.stacks.DefaultRestoreStateDir(ctx, snap.Stack)
		if stateErr != nil {
			return BackupRestoreOperation{}, invalid("storage_unavailable", "%s: %v", snap.Stack, stateErr)
		}
		if stateMissing != "" {
			return BackupRestoreOperation{}, invalid("missing_array",
				"stack %q's app-data array %s is not mounted", snap.Stack, stateMissing)
		}

		ovs := overridesByStack[snap.Stack]
		folders := make([]preparedRestoreFolder, 0, len(snap.Folders))
		for _, f := range snap.Folders {
			defTarget, _ := defaultFolderTarget(f, defaultStateDir, stateMissing, mounted, knownPools)
			ov, hasOv := ovs[f.Key]
			target := defTarget
			overridden := false
			if hasOv && strings.TrimSpace(ov.Target) != "" {
				target = filepath.Clean(strings.TrimSpace(ov.Target))
				overridden = target != filepath.Clean(defTarget)
			}
			skip := hasOv && ov.Skip
			if !skip {
				if !filepath.IsAbs(target) || target == "/" {
					return BackupRestoreOperation{}, invalid("invalid_target",
						"folder %q of stack %q has an invalid target path %q", f.Key, snap.Stack, target)
				}
				if miss := missingArrayMount(target, mounted, knownPools); miss != "" {
					return BackupRestoreOperation{}, invalid("missing_array",
						"folder %q of stack %q targets %s on missing array %s; change its target or skip it", f.Key, snap.Stack, target, miss)
				}
			}
			folders = append(folders, preparedRestoreFolder{
				spec:         f,
				targetPath:   target,
				skip:         skip,
				overridden:   overridden,
				snapshotPath: f.SnapshotPath,
			})
		}

		prepared = append(prepared, preparedRestoreStack{
			stack:      snap.Stack,
			snapshotID: rsk.SnapshotID,
			snap:       snap,
			folders:    folders,
		})
	}

	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return BackupRestoreOperation{}, ErrShuttingDown
	}
	if s.activeRestore != 0 {
		s.mu.Unlock()
		return BackupRestoreOperation{}, ErrRestoreRunning
	}
	s.restoreSeq++
	opID := s.restoreSeq
	base := s.base
	opCtx, cancel := context.WithCancel(base)
	items := make([]BackupRestoreStackItem, len(prepared))
	for i, ps := range prepared {
		fItems := make([]BackupRestoreFolderItem, len(ps.folders))
		for j, pf := range ps.folders {
			res := BackupItemResult(runfile.ResultPending)
			if pf.skip {
				res = BackupItemResult(runfile.ResultSkipped)
			}
			fItems[j] = BackupRestoreFolderItem{
				Key:        pf.spec.Key,
				Label:      pf.spec.Label,
				TargetPath: pf.targetPath,
				Skipped:    pf.skip,
				Result:     res,
			}
		}
		items[i] = BackupRestoreStackItem{
			Stack:      ps.stack,
			SnapshotId: ps.snapshotID,
			Result:     RestoreItemPending,
			Phase:      RestorePhaseNone,
			Folders:    fItems,
		}
	}
	op := &restoreOp{
		view: BackupRestoreOperation{
			Id:              opID,
			DestinationId:   row.ID,
			DestinationName: row.Name,
			ServerId:        raw.ServerID,
			StartedAt:       s.now().UTC(),
			Result:          RestoreResultRunning,
			Stacks:          items,
		},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	s.restores[opID] = op
	s.restoreOrder = append(s.restoreOrder, opID)
	s.activeRestore = opID
	s.trimRestoresLocked()
	snapView := cloneRestoreOp(op.view)
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runRestoreOp(opCtx, op, row, prepared)
	}()

	return snapView, nil
}

func (s *Service) trimRestoresLocked() {
	for len(s.restoreOrder) > maxRetainedRestore {
		oldest := s.restoreOrder[0]
		if oldest == s.activeRestore {
			break
		}
		delete(s.restores, oldest)
		s.restoreOrder = s.restoreOrder[1:]
	}
}

func cloneRestoreOp(in BackupRestoreOperation) BackupRestoreOperation {
	out := in
	if in.FinishedAt != nil {
		t := *in.FinishedAt
		out.FinishedAt = &t
	}
	out.Stacks = make([]BackupRestoreStackItem, len(in.Stacks))
	for i, st := range in.Stacks {
		c := st
		if st.StartedAt != nil {
			t := *st.StartedAt
			c.StartedAt = &t
		}
		if st.FinishedAt != nil {
			t := *st.FinishedAt
			c.FinishedAt = &t
		}
		if st.Progress != nil {
			p := *st.Progress
			c.Progress = &p
		}
		c.Folders = slices.Clone(st.Folders)
		out.Stacks[i] = c
	}
	return out
}

// ListRestores returns active and recent restore operations, newest first.
func (s *Service) ListRestores(_ context.Context) []BackupRestoreOperation {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]BackupRestoreOperation, 0, len(s.restoreOrder))
	for i := len(s.restoreOrder) - 1; i >= 0; i-- {
		if op := s.restores[s.restoreOrder[i]]; op != nil {
			out = append(out, cloneRestoreOp(op.view))
		}
	}
	return out
}

// GetRestore returns one restore operation by id.
func (s *Service) GetRestore(_ context.Context, id int64) (BackupRestoreOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op := s.restores[id]
	if op == nil {
		return BackupRestoreOperation{}, ErrUnknownRestore
	}
	return cloneRestoreOp(op.view), nil
}

// CancelRestore stops a running restore operation. Remaining stacks are marked
// cancelled; stacks already restored stay installed.
func (s *Service) CancelRestore(ctx context.Context, id int64) error {
	s.mu.Lock()
	op := s.restores[id]
	if op == nil {
		s.mu.Unlock()
		return ErrUnknownRestore
	}
	if op.view.Result != RestoreResultRunning {
		s.mu.Unlock()
		return ErrRestoreNotRunning
	}
	op.cancelled = true
	cancel := op.cancel
	unit := op.unit
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if unit != "" {
		_ = s.stopUnit(ctx, unit)
	}
	return nil
}

func (s *Service) runRestoreOp(ctx context.Context, op *restoreOp, destRow store.BackupDestination, stacks []preparedRestoreStack) {
	defer func() {
		s.mu.Lock()
		if s.activeRestore == op.view.Id {
			s.activeRestore = 0
		}
		s.mu.Unlock()
		close(op.done)
	}()

	var allLinks []stackbackup.Link
	succeeded, failed := 0, 0

	for i, ps := range stacks {
		if ctx.Err() != nil {
			break
		}
		now := s.now().UTC()
		s.mu.Lock()
		op.view.Stacks[i].Result = RestoreItemRunning
		op.view.Stacks[i].Phase = RestorePhasePreparing
		op.view.Stacks[i].StartedAt = &now
		s.mu.Unlock()

		var err error
		if ps.preErr != "" {
			err = errors.New(ps.preErr)
		} else {
			err = s.restoreOneStack(ctx, op, i, destRow, ps)
		}
		end := s.now().UTC()
		s.mu.Lock()
		op.view.Stacks[i].Progress = nil
		op.view.Stacks[i].FinishedAt = &end
		switch {
		case err == nil:
			op.view.Stacks[i].Result = RestoreItemSuccess
			op.view.Stacks[i].Phase = RestorePhaseDone
			succeeded++
			allLinks = append(allLinks, ps.snap.Links...)
		case ctx.Err() != nil || op.cancelled:
			op.view.Stacks[i].Result = RestoreItemCancelled
			op.view.Stacks[i].Error = "the restore was stopped"
		default:
			op.view.Stacks[i].Result = RestoreItemFailure
			op.view.Stacks[i].Error = err.Error()
			failed++
		}
		s.mu.Unlock()
	}

	if len(allLinks) > 0 && ctx.Err() == nil {
		if err := s.stacks.RestoreLinks(ctx, allLinks); err != nil {
			s.log.Warn("restored stack links could not be saved", "restore_id", op.view.Id, "error", err)
		}
	}

	finished := s.now().UTC()
	s.mu.Lock()
	cancelled := op.cancelled || ctx.Err() != nil
	var firstErr string
	for i := range op.view.Stacks {
		st := &op.view.Stacks[i]
		if st.Result == RestoreItemPending || st.Result == RestoreItemRunning {
			st.Result = RestoreItemCancelled
			st.Error = "the restore was stopped"
			if st.StartedAt != nil && st.FinishedAt == nil {
				st.FinishedAt = &finished
			}
		}
		if firstErr == "" && st.Result == RestoreItemFailure && st.Error != "" {
			firstErr = st.Stack + ": " + st.Error
		}
	}
	op.view.FinishedAt = &finished
	switch {
	case cancelled:
		op.view.Result = RestoreResultCancelled
		op.view.Error = "the restore was stopped"
	case failed == 0:
		op.view.Result = RestoreResultSuccess
	case succeeded > 0:
		op.view.Result = RestoreResultPartial
		op.view.Error = fmt.Sprintf("%d of %d stacks failed; first: %s", failed, len(op.view.Stacks), firstErr)
	default:
		op.view.Result = RestoreResultFailure
		op.view.Error = firstErr
	}
	s.mu.Unlock()
}

func (s *Service) setRestorePhase(op *restoreOp, idx int, phase BackupRestorePhase) {
	s.mu.Lock()
	op.view.Stacks[idx].Phase = phase
	s.mu.Unlock()
}

func (s *Service) restoreOneStack(ctx context.Context, op *restoreOp, idx int, destRow store.BackupDestination, ps preparedRestoreStack) error {
	name := ps.stack
	installed, err := s.stacks.IsInstalled(ctx, name)
	if err != nil {
		return err
	}
	if installed {
		return fmt.Errorf("stack %q is already installed", name)
	}

	stateDir, createdStateDir, err := s.stacks.PrepareRestoreStateDir(ctx, name)
	if err != nil {
		return err
	}
	registered := false
	defer func() {
		if !registered && createdStateDir && stateDir != "" {
			// Best-effort cleanup of an empty/unused state dir if restore failed
			// before the stack was registered in the database.
			_ = os.RemoveAll(stateDir)
		}
	}()

	// Prepare target directories (bcachefs subvolumes for path variables on a
	// mounted bcachefs array, plain directories otherwise).
	var toExtract []runfile.RestoreStackFolderSpec
	var writePaths []string
	folderIdxByTarget := map[string]int{}
	sn := s.snapshots()
	creator, hasCreator := sn.(subvolumeCreator)
	for j, pf := range ps.folders {
		if pf.skip {
			continue
		}
		if err := ensureRestoreTarget(ctx, pf, sn, creator, hasCreator); err != nil {
			s.mu.Lock()
			op.view.Stacks[idx].Folders[j].Result = BackupItemResult(runfile.ResultFailure)
			op.view.Stacks[idx].Folders[j].Error = err.Error()
			s.mu.Unlock()
			return err
		}
		toExtract = append(toExtract, runfile.RestoreStackFolderSpec{
			Key:          pf.spec.Key,
			Label:        pf.spec.Label,
			SnapshotPath: pf.snapshotPath,
			TargetPath:   pf.targetPath,
		})
		writePaths = append(writePaths, pf.targetPath)
		folderIdxByTarget[pf.targetPath] = j
	}

	// Extract data before the stack's first start (D12).
	if len(toExtract) > 0 {
		s.setRestorePhase(op, idx, RestorePhaseRestoringData)
		if err := s.extractStackFolders(ctx, op, idx, destRow, ps, toExtract, writePaths, folderIdxByTarget); err != nil {
			return err
		}
	}

	// Install the stack from stack.json at the backup's commit & nixpkgs rev,
	// with variables updated for any overridden path-variable targets and sealed
	// to this host's age key.
	s.setRestorePhase(op, idx, RestorePhaseInstalling)
	in := restoreInputFromSnapshot(ps.snap, ps.folders)
	if err := s.stacks.InstallFromBackup(ctx, in); err != nil {
		return err
	}
	registered = true

	// Build and start the stack, waiting for health.
	s.setRestorePhase(op, idx, RestorePhaseStarting)
	if err := s.stacks.StartAndWait(ctx, name); err != nil {
		return err
	}

	// Run backup.restored hook if declared (D9, D12).
	hooks, herr := s.stacks.BackupHooks(ctx, name)
	if herr == nil && hooks.Restored != "" {
		s.setRestorePhase(op, idx, RestorePhaseRunningHook)
		if err := s.stacks.RunRestored(ctx, name, hooks.Restored); err != nil {
			return err
		}
	}
	return nil
}

func ensureRestoreTarget(ctx context.Context, pf preparedRestoreFolder, sn Snapshots, creator subvolumeCreator, hasCreator bool) error {
	target := filepath.Clean(pf.targetPath)
	if fi, err := os.Stat(target); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("restore target %s exists and is not a directory", target)
		}
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check restore target %s: %w", target, err)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("create parent of %s: %w", target, err)
	}
	if pf.spec.Kind == FolderKindPathVariable && sn != nil && hasCreator && sn.BcachefsMount(filepath.Dir(target)) != "" {
		if err := creator.CreateSubvolume(ctx, target); err != nil {
			return fmt.Errorf("create subvolume %s: %w", target, err)
		}
		return nil
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("create restore target %s: %w", target, err)
	}
	return nil
}

func restoreInputFromSnapshot(snap StackSnapshot, folders []preparedRestoreFolder) stackbackup.RestoreInput {
	vars := slices.Clone(snap.Variables)
	for _, pf := range folders {
		if pf.spec.Kind != FolderKindPathVariable || pf.spec.Variable == "" || !pf.overridden {
			continue
		}
		found := false
		for i := range vars {
			if vars[i].Name == pf.spec.Variable {
				vars[i].Value = pf.targetPath
				found = true
				break
			}
		}
		if !found {
			vars = append(vars, stackbackup.Var{
				Name:  pf.spec.Variable,
				Value: pf.targetPath,
			})
		}
	}
	return stackbackup.RestoreInput{
		Name:           snap.Stack,
		Source:         snap.Source,
		URL:            snap.URL,
		Commit:         snap.Commit,
		Manifest:       snap.Manifest,
		MinVersion:     snap.MinVersion,
		CoreVersion:    snap.CoreVersion,
		Subnet:         snap.Subnet,
		Autostart:      snap.Autostart,
		WantRunning:    snap.WantRunning,
		Label:          snap.Label,
		QuietUpdates:   snap.QuietUpdates,
		MaskedUnits:    snap.MaskedUnits,
		DeclinedGrants: snap.DeclinedGrants,
		Nixpkgs:        snap.Nixpkgs,
		NixpkgsRev:     snap.NixpkgsRev,
		SSHKey:         snap.SSHKey,
		Variables:      vars,
		AddedFolders:   snap.AddedFolders,
		Egress:         snap.Egress,
	}
}

func (s *Service) extractStackFolders(
	ctx context.Context,
	op *restoreOp,
	idx int,
	destRow store.BackupDestination,
	ps preparedRestoreStack,
	folders []runfile.RestoreStackFolderSpec,
	writePaths []string,
	folderIdxByTarget map[string]int,
) error {
	unlock, err := s.lockDestinations(ctx, []int64{destRow.ID})
	if err != nil {
		return err
	}
	defer unlock()

	// Re-read destination after taking lock.
	row, err := s.destination(ctx, destRow.ID)
	if err != nil {
		return err
	}
	d, _, err := s.destinationSpec(row)
	if err != nil {
		return err
	}

	dir := s.restoreDir(op.view.Id, idx)
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("prepare restore dir: %w", err)
	}
	defer os.RemoveAll(dir)

	statePath := s.restoreStatePath(op.view.Id, idx)
	_ = os.Remove(statePath)
	defer os.Remove(statePath)

	spec := &runfile.Spec{
		Version:  runfile.Version,
		RunID:    op.view.Id,
		Backup:   "restore",
		WorkDir:  dir,
		CacheDir: s.cfg.CacheDir,
		RestoreStacks: &runfile.RestoreStacksSpec{
			Stack:      ps.stack,
			SnapshotID: ps.snapshotID,
			Folders:    folders,
		},
		Destinations: []runfile.Destination{d},
	}
	specPath := filepath.Join(dir, "spec.json")
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		return fmt.Errorf("write restore spec: %w", err)
	}

	unit := restoreUnitName(op.view.Id, idx)
	s.mu.Lock()
	op.unit = unit
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		op.unit = ""
		s.mu.Unlock()
	}()

	lctx, lcancel := context.WithTimeout(ctx, launchTimeout)
	_, launchErr := s.launchWithCaps(lctx, unit, "Homelab backup restore: "+ps.stack, specPath, statePath, writePaths, nil, restoreRunnerCaps+" CAP_FSETID", false, "--restore-stacks")
	lcancel()
	if launchErr != nil {
		return fmt.Errorf("start restore runner: %w", launchErr)
	}

	// Poll state file and unit status until the runner finishes or ctx cancels.
	tick := time.NewTicker(s.pollEvery)
	defer tick.Stop()
	readFails := 0
	for {
		st, serr := runfile.ReadState(statePath)
		if serr == nil {
			s.applyRestoreState(op, idx, st, folderIdxByTarget)
			if st.Final() {
				if st.Result == runfile.ResultSuccess {
					return nil
				}
				if st.Error != "" {
					return errors.New(st.Error)
				}
				return fmt.Errorf("restore runner ended with %s", st.Result)
			}
		}

		active, uerr := s.unitActive(ctx, unit)
		if uerr != nil {
			readFails++
			if readFails >= unitReadAttempts {
				if st, rerr := runfile.ReadState(statePath); rerr == nil {
					s.applyRestoreState(op, idx, st, folderIdxByTarget)
					if st.Result == runfile.ResultSuccess {
						return nil
					}
					if st.Error != "" {
						return errors.New(st.Error)
					}
				}
				return fmt.Errorf("lost track of restore runner: %w", uerr)
			}
		} else {
			readFails = 0
			if !active {
				if st, rerr := runfile.ReadState(statePath); rerr == nil {
					s.applyRestoreState(op, idx, st, folderIdxByTarget)
					if st.Result == runfile.ResultSuccess {
						return nil
					}
					if st.Error != "" {
						return errors.New(st.Error)
					}
					return fmt.Errorf("restore runner ended with %s", st.Result)
				}
				return errors.New("restore runner exited without writing a final state")
			}
		}

		select {
		case <-ctx.Done():
			_ = s.stopUnit(context.Background(), unit)
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (s *Service) applyRestoreState(op *restoreOp, idx int, st *runfile.State, folderIdxByTarget map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.Progress != nil {
		op.view.Stacks[idx].Progress = &BackupProgress{
			Destination: st.Progress.Destination,
			Folder:      st.Progress.Folder,
			BytesDone:   st.Progress.BytesDone,
			BytesTotal:  st.Progress.BytesTotal,
			FilesDone:   st.Progress.FilesDone,
			FilesTotal:  st.Progress.FilesTotal,
			Speed:       st.Progress.Speed,
		}
	} else {
		op.view.Stacks[idx].Progress = nil
	}
	for _, it := range st.Items {
		if it.Kind != runfile.ItemFolder {
			continue
		}
		if fi, ok := folderIdxByTarget[it.Path]; ok && fi < len(op.view.Stacks[idx].Folders) {
			f := &op.view.Stacks[idx].Folders[fi]
			f.Result = BackupItemResult(it.Result)
			f.Files = it.Files
			f.Bytes = it.Bytes
			f.Error = it.Error
		}
	}
}

func (s *Service) unitActive(ctx context.Context, unit string) (bool, error) {
	if s.sd == nil {
		return false, nil
	}
	p := s.sd.PropsUnix(ctx, []string{unit}, "Id", "ActiveState")[unit]
	if p == nil {
		return false, errors.New("systemd returned no properties for " + unit)
	}
	state := p["ActiveState"]
	return state == "active" || state == "activating" || state == "reloading", nil
}

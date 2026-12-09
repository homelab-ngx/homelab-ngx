package stacks

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/journal"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

// AppDataStorage is what stacks needs of storage for the host's app-data
// folder; *storage.Service satisfies it.
type AppDataStorage interface {
	AppDataInfo(ctx context.Context) storage.AppDataInfo
	CreateAppDataSubvolume(ctx context.Context, path string) error
	AppDataPath() string
}

// UseAppData connects stacks to the host's app-data folder setting and
// subvolume creation.
func (s *Service) UseAppData(ad AppDataStorage) { s.appData = ad }

type stateStatus string

const (
	stateOK          stateStatus = "ok"
	stateUnavailable stateStatus = "unavailable"
	stateReadOnly    stateStatus = "read_only"
	stateMissing     stateStatus = "missing"
)

type stateLocation struct {
	Status    stateStatus
	Path      string
	OnSystem  bool
	Array     string
	MountPath string
}

func (s *Service) appDataInfo(ctx context.Context) storage.AppDataInfo {
	if s.appData == nil {
		return storage.AppDataInfo{}
	}
	return s.appData.AppDataInfo(ctx)
}

func (s *Service) appDataPath() string {
	if s.appData == nil {
		return ""
	}
	return s.appData.AppDataPath()
}

// isDirExact reports whether path exists as a directory, matching the exact
// name without resolving prefixes or patterns.
func isDirExact(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// resolveState is the single resolver every caller uses to find a stack's
// state directory. Lookup order:
//  1. <app-data folder>/<name> (when set and its array is mounted);
//  2. <host.StateDir>/<name> (/var/lib/homelab/appdata/stacks/<name>).
//
// The first directory that exists wins; a <name>.old folder is never matched.
// When the app-data folder is set but its array is unmounted and no state
// exists on /var, Status is stateUnavailable (waiting for the array). When
// neither place has the state and the array is not missing, Status is
// stateMissing (never recreated after Add).
func (s *Service) resolveState(ctx context.Context, name string) stateLocation {
	ad := s.appDataInfo(ctx)
	if ad.Path != "" && ad.Mounted {
		p := filepath.Join(ad.Path, name)
		if isDirExact(p) {
			if ad.ReadOnly {
				return stateLocation{Status: stateReadOnly, Path: p, Array: ad.PoolLabel, MountPath: ad.MountPath}
			}
			return stateLocation{Status: stateOK, Path: p, Array: ad.PoolLabel, MountPath: ad.MountPath}
		}
	}
	sys := filepath.Join(s.host.StateDir, name)
	if isDirExact(sys) {
		return stateLocation{Status: stateOK, Path: sys, OnSystem: true}
	}
	if ad.Path != "" && !ad.Mounted {
		return stateLocation{Status: stateUnavailable, Array: ad.PoolLabel, MountPath: ad.MountPath}
	}
	return stateLocation{Status: stateMissing}
}

func storageUnavailable(name, array string) *httpx.Problem {
	if array == "" {
		return httpx.Conflict("storage_unavailable", "stack %q's storage is not mounted", name)
	}
	return httpx.Conflict("storage_unavailable", "stack %q's storage (%s) is not mounted", name, array)
}

func storageReadOnly(name, array string) *httpx.Problem {
	if array == "" {
		return httpx.Conflict("storage_unavailable", "stack %q's storage is read-only", name)
	}
	return httpx.Conflict("storage_unavailable", "stack %q's storage (%s) is read-only", name, array)
}

func stateMissingErr(name string) *httpx.Problem {
	return httpx.Conflict("state_missing", "stack %q's state folder is missing", name)
}

// stateDirRead resolves the stack's state directory for reading. Allows both
// writable and read-only states; refuses unavailable (409 storage_unavailable)
// and missing (409 state_missing).
func (s *Service) stateDirRead(ctx context.Context, name string) (string, error) {
	loc := s.resolveState(ctx, name)
	switch loc.Status {
	case stateOK, stateReadOnly:
		return loc.Path, nil
	case stateUnavailable:
		return "", storageUnavailable(name, loc.Array)
	default:
		return "", stateMissingErr(name)
	}
}

// stateDirWrite resolves the stack's state directory for writing or starting.
// Refuses unavailable (409 storage_unavailable), read-only (409
// storage_unavailable), and missing (409 state_missing).
func (s *Service) stateDirWrite(ctx context.Context, name string) (string, error) {
	loc := s.resolveState(ctx, name)
	switch loc.Status {
	case stateOK:
		return loc.Path, nil
	case stateUnavailable:
		return "", storageUnavailable(name, loc.Array)
	case stateReadOnly:
		return "", storageReadOnly(name, loc.Array)
	default:
		return "", stateMissingErr(name)
	}
}

// createStateDir creates a stack's state directory at Add (or Restore). If the
// stack already has a state directory (for instance, re-adding a previously
// removed stack), that existing directory is kept. Otherwise, when the app-data
// folder is set, a subvolume is created there; when unset, a directory is made
// under host.StateDir (/var).
func (s *Service) createStateDir(ctx context.Context, name string) (string, error) {
	loc := s.resolveState(ctx, name)
	switch loc.Status {
	case stateOK:
		return loc.Path, nil
	case stateUnavailable:
		return "", storageUnavailable(name, loc.Array)
	case stateReadOnly:
		return "", storageReadOnly(name, loc.Array)
	}
	ad := s.appDataInfo(ctx)
	if ad.Path != "" {
		if !ad.Mounted {
			return "", storageUnavailable(name, ad.PoolLabel)
		}
		if ad.ReadOnly {
			return "", storageReadOnly(name, ad.PoolLabel)
		}
		target := filepath.Join(ad.Path, name)
		if err := s.appData.CreateAppDataSubvolume(ctx, target); err != nil {
			return "", fmt.Errorf("creating stack state subvolume %s: %w", target, err)
		}
		return target, nil
	}
	target := filepath.Join(s.host.StateDir, name)
	if err := mkdirs(0o700, target); err != nil {
		return "", fmt.Errorf("creating stack state directory %s: %w", target, err)
	}
	return target, nil
}

// JournalDir is a stack's persistent journal on the host, inside its resolved
// state directory. When the state directory is unavailable or missing, a
// nonexistent fallback path under host.StateDir is returned so log queries
// never fall back to the host journal.
func (s *Service) JournalDir(name string) string {
	loc := s.resolveState(context.Background(), name)
	base := loc.Path
	if base == "" {
		base = filepath.Join(s.host.StateDir, name)
	}
	return filepath.Join(base, "root", "var", "log", "journal")
}

// JournalUnavailable returns the label of the unmounted array when the stack's
// state is unavailable, or "" otherwise.
func (s *Service) JournalUnavailable(name string) string {
	loc := s.resolveState(context.Background(), name)
	if loc.Status == stateUnavailable {
		if loc.Array != "" {
			return loc.Array
		}
		return "app-data array"
	}
	return ""
}

// StackVarsLocation is where one stack's variables.age lives for Core backups.
type StackVarsLocation struct {
	Stack            string
	BaseDir          string // parent directory holding <Stack>/variables.age
	RelFile          string // "/<Stack>/variables.age"
	Exists           bool
	UnavailableArray string // non-empty when the stack's array is unmounted
	UnavailablePath  string // expected parent directory when unmounted
}

// VarsLocations returns the resolved location of every installed stack's
// variables.age through the single state resolver, for Core backups.
func (s *Service) VarsLocations(ctx context.Context) ([]StackVarsLocation, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	ad := s.appDataInfo(ctx)
	out := make([]StackVarsLocation, 0, len(rows))
	for _, r := range rows {
		loc := s.resolveState(ctx, r.Name)
		switch loc.Status {
		case stateOK, stateReadOnly:
			vf := filepath.Join(loc.Path, varsFileName)
			_, serr := os.Stat(vf)
			out = append(out, StackVarsLocation{
				Stack:   r.Name,
				BaseDir: filepath.Dir(loc.Path),
				RelFile: "/" + r.Name + "/" + varsFileName,
				Exists:  serr == nil,
			})
		case stateUnavailable:
			out = append(out, StackVarsLocation{
				Stack:            r.Name,
				UnavailableArray: loc.Array,
				UnavailablePath:  ad.Path,
			})
		}
	}
	return out, nil
}

// AppDataSummary implements storage.AppDataUsers: counts added stacks in the
// app-data folder vs on /var, and lists the names of stacks that depend on the
// current app-data folder (including stacks waiting on it while unmounted).
func (s *Service) AppDataSummary(ctx context.Context) (onAppData, onSystem int, usersInAppData []string, err error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, r := range rows {
		loc := s.resolveState(ctx, r.Name)
		switch loc.Status {
		case stateOK:
			if loc.OnSystem {
				onSystem++
			} else {
				onAppData++
				usersInAppData = append(usersInAppData, r.Name)
			}
		case stateReadOnly, stateUnavailable:
			onAppData++
			usersInAppData = append(usersInAppData, r.Name)
		}
	}
	slices.Sort(usersInAppData)
	return onAppData, onSystem, usersInAppData, nil
}

// appDataView builds the StackAppData field for a stack's API view.
func (s *Service) appDataView(loc stateLocation) *StackAppData {
	switch loc.Status {
	case stateUnavailable:
		return &StackAppData{State: AppDataWaiting, Array: loc.Array, MountPath: loc.MountPath}
	case stateReadOnly:
		return &StackAppData{State: AppDataReadOnly, Path: loc.Path, Array: loc.Array, MountPath: loc.MountPath}
	case stateMissing:
		return &StackAppData{State: AppDataMissing}
	default:
		return &StackAppData{State: AppDataReady, Path: loc.Path, OnSystem: loc.OnSystem, Array: loc.Array, MountPath: loc.MountPath}
	}
}

// ---- mount transitions (decisions 11 and 12) ----

func arrayProblemSuffix(mountPath string) string {
	return strings.TrimPrefix(mountPath, "/")
}

func stateMissingProblemKey(stack string) string { return "stack-state-missing:" + stack }
func storageMissingProblemKey(mp string) string  { return "storage-missing:" + arrayProblemSuffix(mp) }
func storageReadOnlyProblemKey(mp string) string { return "storage-readonly:" + arrayProblemSuffix(mp) }

const appDataOnSystemProblemKey = "appdata-on-system"

// OnArrayMounted starts waiting stacks whose autostart is on once the app-data
// array mounts, and clears the missing-storage problem.
func (s *Service) OnArrayMounted(ctx context.Context, mountPath, label string) {
	ad := s.appDataInfo(ctx)
	if ad.Path == "" || ad.MountPath != mountPath {
		return
	}
	if s.notifier != nil {
		if _, err := s.notifier.Resolve(ctx, storageMissingProblemKey(mountPath)); err != nil {
			s.log.Warn("storage missing problem not resolved", "array", label, "error", err)
		}
	}
	s.CheckStateProblems(ctx)
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Warn("cannot list waiting stacks after array mounted", "array", label, "error", err)
		return
	}
	s.mu.Lock()
	bg := s.ctx
	if bg == nil {
		bg = ctx
	}
	s.mu.Unlock()
	for _, r := range rows {
		if r.Autostart == 0 || r.WantRunning == 0 || r.ApprovedRev == "" {
			continue
		}
		if s.invalid(bg, r) != nil || s.isRunning(bg, r.Name) {
			continue
		}
		loc := s.resolveState(bg, r.Name)
		if loc.Status != stateOK || loc.OnSystem {
			continue
		}
		o, err := s.begin(r.Name, opStart)
		if err != nil {
			continue
		}
		s.log.Info("starting waiting stack after array mounted", "stack", r.Name, "array", label)
		s.event(r.Name, journal.Info, "starting now that %s (%s) is mounted", label, mountPath)
		s.startWanted(bg, o, r.Name)
	}
}

// OnArrayReadOnly stops every stack whose state lives on the read-only array,
// marks them stopped for that reason, and opens a bad problem naming the array
// and the stopped stacks.
func (s *Service) OnArrayReadOnly(ctx context.Context, mountPath, label string) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Error("cannot list stacks for read-only array", "array", label, "error", err)
		return
	}
	var affected []string
	var stopped []string
	for _, r := range rows {
		loc := s.resolveState(ctx, r.Name)
		if loc.OnSystem || loc.MountPath != mountPath {
			continue
		}
		affected = append(affected, r.Name)
		if !s.isRunning(ctx, r.Name) {
			// Ensure want_running is cleared so the monitor does not try to start it.
			if r.WantRunning != 0 {
				_ = s.st.Queries().SetStackWantRunning(ctx, store.SetStackWantRunningParams{Name: r.Name, Want: 0})
			}
			continue
		}
		s.log.Warn("stopping stack because its storage went read-only", "stack", r.Name, "array", label, "mountpoint", mountPath)
		s.event(r.Name, journal.Warning, "stopping: %s (%s) went read-only", label, mountPath)
		if err := s.stopSync(ctx, r.Name); err != nil {
			s.log.Error("failed to stop stack on read-only array", "stack", r.Name, "array", label, "error", err)
			continue
		}
		stopped = append(stopped, r.Name)
	}
	if len(affected) == 0 && s.appDataInfo(ctx).MountPath != mountPath {
		return
	}
	slices.Sort(stopped)
	if s.notifier != nil {
		detail := fmt.Sprintf("%s (%s) went read-only.", label, mountPath)
		if len(stopped) > 0 {
			detail = fmt.Sprintf("%s (%s) went read-only. Stopped stacks: %s.", label, mountPath, strings.Join(stopped, ", "))
		}
		if _, err := s.notifier.Report(ctx, notifications.Problem{
			Key:    storageReadOnlyProblemKey(mountPath),
			Title:  label + " is read-only",
			Detail: detail,
			Path:   "/storage",
			Event:  "storage.readonly",
			Code:   notifications.CodeStorageReadOnly,
			Fields: notifications.Fields{
				"array":      label,
				"mount_path": mountPath,
				"stacks":     strings.Join(stopped, ","),
			},
		}); err != nil {
			s.log.Warn("storage read-only problem not reported", "array", label, "error", err)
		}
	}
}

// OnArrayReadWrite resolves the read-only problem once the operator fixes and
// remounts the array read-write. Stopped stacks wait for the operator to start
// them (decision 12).
func (s *Service) OnArrayReadWrite(ctx context.Context, mountPath, label string) {
	if s.notifier != nil {
		if _, err := s.notifier.Resolve(ctx, storageReadOnlyProblemKey(mountPath)); err != nil {
			s.log.Warn("storage read-only problem not resolved", "array", label, "error", err)
		}
	}
	s.CheckStateProblems(ctx)
}

// OnAppDataChanged updates state problems after the app-data folder setting changes.
func (s *Service) OnAppDataChanged(ctx context.Context) {
	s.CheckStateProblems(ctx)
}

// stopSync stops stack name cleanly and waits for the stop to complete.
func (s *Service) stopSync(ctx context.Context, name string) error {
	if _, err := s.Stop(ctx, name); err != nil {
		return err
	}
	s.mu.Lock()
	o := s.ops[name]
	s.mu.Unlock()
	if o != nil {
		select {
		case <-o.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// CheckStateProblems reconciles the state-related problems:
//   - stack-state-missing:<stack> (bad): added stack whose state is nowhere;
//   - appdata-on-system (info): while any added stack's state is on /var;
//   - storage-missing:<array> (bad): app-data array unmounted with waiting stacks;
//   - storage-readonly:<array> (bad): app-data array mounted read-only.
func (s *Service) CheckStateProblems(ctx context.Context) {
	if s.notifier == nil {
		return
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Warn("stack state problems not checked", "error", err)
		return
	}
	ad := s.appDataInfo(ctx)
	missingKeys := map[string]bool{}
	var waiting []string
	var onSystem int
	for _, r := range rows {
		loc := s.resolveState(ctx, r.Name)
		switch loc.Status {
		case stateMissing:
			key := stateMissingProblemKey(r.Name)
			missingKeys[key] = true
			if _, err := s.notifier.Report(ctx, notifications.Problem{
				Key:    key,
				Title:  "Stack " + r.Name + " state is missing",
				Detail: "The stack's state folder was not found. It will not start until its state is restored.",
				Path:   "/stacks/" + r.Name,
				Event:  "stack.state_missing",
				Code:   notifications.CodeStackStateMissing,
				Fields: notifications.Fields{"stack": r.Name},
			}); err != nil {
				s.log.Warn("stack state missing problem not reported", "stack", r.Name, "error", err)
			}
		case stateUnavailable:
			waiting = append(waiting, r.Name)
		case stateOK:
			if loc.OnSystem {
				onSystem++
			}
		}
	}

	// Resolve cleared stack-state-missing problems.
	open, err := s.notifier.OpenProblems(ctx)
	if err == nil {
		for _, p := range open {
			if strings.HasPrefix(p.Key, stateMissingProblemKey("")) && !missingKeys[p.Key] {
				if _, err := s.notifier.Resolve(ctx, p.Key); err != nil {
					s.log.Warn("stack state missing problem not resolved", "key", p.Key, "error", err)
				}
			}
		}
	}

	// appdata-on-system (info): open while storage is wired and any stack's
	// state is on /var.
	if s.appData != nil {
		if onSystem > 0 {
			setFlag := "false"
			if ad.Path != "" {
				setFlag = "true"
			}
			if _, err := s.notifier.Report(ctx, notifications.Problem{
				Key:      appDataOnSystemProblemKey,
				Title:    "App data is on the system disk",
				Detail:   fmt.Sprintf("%d stack(s) keep their state on /var, where backups cannot snapshot them.", onSystem),
				Path:     "/storage",
				Event:    "storage.appdata_on_system",
				Severity: notifications.Info,
				Code:     notifications.CodeAppDataOnSystem,
				Fields:   notifications.Fields{"count": strconv.Itoa(onSystem), "set": setFlag},
			}); err != nil {
				s.log.Warn("appdata-on-system problem not reported", "error", err)
			}
		} else {
			if _, err := s.notifier.Resolve(ctx, appDataOnSystemProblemKey); err != nil {
				s.log.Warn("appdata-on-system problem not resolved", "error", err)
			}
		}
	}

	// storage-missing:<array> for the app-data array while stacks wait on it.
	var activeMissingKey string
	if ad.Path != "" && !ad.Mounted && len(waiting) > 0 {
		slices.Sort(waiting)
		activeMissingKey = storageMissingProblemKey(ad.MountPath)
		if _, err := s.notifier.Report(ctx, notifications.Problem{
			Key:    activeMissingKey,
			Title:  ad.PoolLabel + " did not mount",
			Detail: fmt.Sprintf("%s (%s) is not mounted. Waiting stacks: %s.", ad.PoolLabel, ad.MountPath, strings.Join(waiting, ", ")),
			Path:   "/storage",
			Event:  "storage.missing",
			Code:   notifications.CodeStorageMissing,
			Fields: notifications.Fields{
				"array":      ad.PoolLabel,
				"mount_path": ad.MountPath,
				"stacks":     strings.Join(waiting, ","),
			},
		}); err != nil {
			s.log.Warn("storage missing problem not reported", "array", ad.PoolLabel, "error", err)
		}
	}
	if open != nil {
		for _, p := range open {
			if strings.HasPrefix(p.Key, storageMissingProblemKey("")) && p.Key != activeMissingKey {
				if _, err := s.notifier.Resolve(ctx, p.Key); err != nil {
					s.log.Warn("storage missing problem not resolved", "key", p.Key, "error", err)
				}
			}
		}
	}

	// storage-readonly:<array> if the app-data array is read-only at startup or
	// still read-only on a periodic check; do not clobber an open problem that
	// already lists the stopped stacks.
	if ad.Path != "" && ad.Mounted && ad.ReadOnly {
		roKey := storageReadOnlyProblemKey(ad.MountPath)
		alreadyOpen := false
		for _, p := range open {
			if p.Key == roKey {
				alreadyOpen = true
				break
			}
		}
		if !alreadyOpen {
			if _, err := s.notifier.Report(ctx, notifications.Problem{
				Key:    roKey,
				Title:  ad.PoolLabel + " is read-only",
				Detail: fmt.Sprintf("%s (%s) is mounted read-only.", ad.PoolLabel, ad.MountPath),
				Path:   "/storage",
				Event:  "storage.readonly",
				Code:   notifications.CodeStorageReadOnly,
				Fields: notifications.Fields{
					"array":      ad.PoolLabel,
					"mount_path": ad.MountPath,
					"stacks":     "",
				},
			}); err != nil {
				s.log.Warn("storage read-only problem not reported", "array", ad.PoolLabel, "error", err)
			}
		}
	} else if ad.Path != "" && ad.Mounted && !ad.ReadOnly {
		if _, err := s.notifier.Resolve(ctx, storageReadOnlyProblemKey(ad.MountPath)); err != nil {
			s.log.Warn("storage read-only problem not resolved", "array", ad.PoolLabel, "error", err)
		}
	}
}

package storage

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/config"
)

// appDataKey is the meta row that stores the host's app-data folder choice:
// which array (by UUID) and which folder at its root hold new stacks' state.
const appDataKey = "storage.appdata"

// mountWatchInterval is how often the daemon checks /proc/self/mountinfo for
// arrays that mounted late or went read-only.
const mountWatchInterval = 5 * time.Second

var (
	// ErrAppDataInUse is changing the app-data folder while added stacks still
	// have their state in the current folder.
	ErrAppDataInUse = errors.New("stacks still have their state in the current app-data directory")
	// ErrInvalidFolder is an app-data folder name that is not one valid folder.
	ErrInvalidFolder = errors.New("a directory name uses letters, digits, '.', '_' and '-'")
	// ErrReadOnly is a change to an array that is mounted read-only.
	ErrReadOnly = errors.New("the array is mounted read-only")
)

type appDataRecord struct {
	PoolUUID string `json:"pool_uuid"`
	Folder   string `json:"folder"`
}

// AppDataInfo describes the host's configured app-data folder and the current
// mount state of its array. Path is empty when no app-data folder is set.
type AppDataInfo struct {
	Path      string
	PoolUUID  string
	PoolLabel string
	PoolRole  string
	MountPath string
	Folder    string
	Mounted   bool
	ReadOnly  bool
	// SetupError is why the install's Cache was not made, while the folder
	// is unset (installcache.go).
	SetupError string
}

// AppDataUsers tells the storage how stacks stand relative to the app-data
// folder: counts on the folder and on the system disk, and which added stacks
// would stop being found if the current folder changed.
type AppDataUsers interface {
	AppDataSummary(ctx context.Context) (onAppData, onSystem int, usersInAppData []string, err error)
}

// MountListener hears about array mount transitions and app-data setting
// changes; *stacks.Service satisfies it.
type MountListener interface {
	OnArrayMounted(ctx context.Context, mountPath, label string)
	OnArrayReadOnly(ctx context.Context, mountPath, label string)
	OnArrayReadWrite(ctx context.Context, mountPath, label string)
	OnAppDataChanged(ctx context.Context)
	// StacksOn names the added stacks whose state is on the array mounted
	// at mountPath: the ones that wait while it is missing, or that it
	// stopped when it went read-only.
	StacksOn(ctx context.Context, mountPath string) []string
}

// UseAppDataUsers lets storage count stacks on the app-data folder vs /var
// and refuse changing the folder while stacks use it.
func (s *Service) UseAppDataUsers(u AppDataUsers) { s.appDataUsers = u }

// UseMountListener registers a listener for array mount and read-only changes.
func (s *Service) UseMountListener(l MountListener) { s.mountListener = l }

type mountState struct {
	mounted  bool
	readOnly bool
}

// parseMountInfo reads mountinfo and returns whether each mountpoint is
// mounted and whether it is read-only (either by per-mount or superblock
// options: kernel emergency read-only sets the superblock option).
func parseMountInfo(mountinfo string) map[string]mountState {
	out := map[string]mountState{}
	f, err := os.Open(mountinfo)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 6 {
			continue
		}
		mp := unescapeMount(fields[4])
		ro := hasMountOption(fields[5], "ro")
		if sep := slices.Index(fields[6:], "-"); sep >= 0 {
			superIdx := 6 + sep + 3
			if superIdx < len(fields) && hasMountOption(fields[superIdx], "ro") {
				ro = true
			}
		}
		out[mp] = mountState{mounted: true, readOnly: ro}
	}
	return out
}

func hasMountOption(opts, want string) bool {
	for _, o := range strings.Split(opts, ",") {
		if o == want {
			return true
		}
	}
	return false
}

// loadAppData returns the stored app-data setting, reading from meta on first
// access.
func (s *Service) loadAppData(ctx context.Context) appDataRecord {
	s.dataMu.Lock()
	if s.appDataLoaded {
		rec := s.appData
		s.dataMu.Unlock()
		return rec
	}
	s.dataMu.Unlock()

	var rec appDataRecord
	if s.meta != nil {
		if raw, ok, err := s.meta.Meta(ctx, appDataKey); err == nil && ok && raw != "" {
			if err := json.Unmarshal([]byte(raw), &rec); err != nil {
				s.log.Warn("stored app-data setting unreadable", "error", err)
				rec = appDataRecord{}
			}
		}
	}
	s.dataMu.Lock()
	if !s.appDataLoaded {
		s.appData = rec
		s.appDataLoaded = true
	}
	rec = s.appData
	s.dataMu.Unlock()
	return rec
}

// AppDataInfo returns the configured app-data folder and the current mount
// state of its array, read from mountinfo. Path is empty when unset.
func (s *Service) AppDataInfo(ctx context.Context) AppDataInfo {
	rec := s.loadAppData(ctx)
	if rec.PoolUUID == "" || rec.Folder == "" {
		_, setupErr := s.installCacheState()
		return AppDataInfo{SetupError: setupErr}
	}
	sp, ok := s.cfg.Current().Pool(rec.PoolUUID)
	if !ok {
		return AppDataInfo{}
	}
	mp := sp.MountedAt()
	role := sp.Role
	if role == "" {
		role = RolePool
	}
	ms := parseMountInfo(s.mountinfo)[mp]
	return AppDataInfo{
		Path:      mp + "/" + rec.Folder,
		PoolUUID:  sp.UUID,
		PoolLabel: arrayLabel(sp),
		PoolRole:  role,
		MountPath: mp,
		Folder:    rec.Folder,
		Mounted:   ms.mounted,
		ReadOnly:  ms.readOnly,
	}
}

// AppDataPath returns the configured app-data folder path (e.g. /cache/appdata)
// or empty when unset. Used for path validation even while unmounted.
func (s *Service) AppDataPath() string {
	rec := s.loadAppData(context.Background())
	if rec.PoolUUID == "" || rec.Folder == "" {
		return ""
	}
	sp, ok := s.cfg.Current().Pool(rec.PoolUUID)
	if !ok {
		return ""
	}
	return sp.MountedAt() + "/" + rec.Folder
}

// SuggestedAppDataPool returns the UUID of the array Set up suggests when the
// app-data folder is unset: a Cache if there is one, otherwise a Pool,
// preferring mounted arrays and lower mount paths; empty when there is no array.
func SuggestedAppDataPool(pools []Pool) string {
	if len(pools) == 0 {
		return ""
	}
	sorted := slices.Clone(pools)
	roleRank := func(r string) int {
		if r == RoleCache {
			return 0
		}
		return 1
	}
	mountRank := func(st PoolState) int {
		if st == Mounted {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(sorted, func(a, b Pool) int {
		if c := cmp.Compare(roleRank(a.Role), roleRank(b.Role)); c != 0 {
			return c
		}
		if c := cmp.Compare(mountRank(a.State), mountRank(b.State)); c != 0 {
			return c
		}
		return strings.Compare(a.MountPath, b.MountPath)
	})
	return sorted[0].Uuid
}

// appDataStatus builds the API view of the app-data folder for StorageStatus.
func (s *Service) appDataStatus(ctx context.Context, pools []Pool) AppDataStatus {
	info := s.AppDataInfo(ctx)
	out := AppDataStatus{
		Path:      info.Path,
		PoolUUID:  info.PoolUUID,
		PoolLabel: info.PoolLabel,
		PoolRole:  info.PoolRole,
		Folder:    info.Folder,
		Mounted:   info.Mounted,
		ReadOnly:  info.ReadOnly,
	}
	// If mountinfo didn't list it (e.g. unit tests without mountinfo), cross-check
	// with the discovered pools so mounted state stays consistent with Pool.State.
	if out.PoolUUID != "" && !out.Mounted {
		for _, p := range pools {
			if p.Uuid == out.PoolUUID && p.State == Mounted {
				out.Mounted = true
				out.ReadOnly = p.ReadOnly
				break
			}
		}
	}
	if out.Path == "" {
		out.SuggestedPoolUUID = SuggestedAppDataPool(pools)
	}
	out.Setup, out.SetupError = s.installCacheState()
	if s.appDataUsers != nil {
		if onAD, onSys, _, err := s.appDataUsers.AppDataSummary(ctx); err == nil {
			out.StacksOnAppData = onAD
			out.StacksOnSystem = onSys
		} else {
			s.log.Warn("app-data stack summary unreadable", "error", err)
		}
	}
	return out
}

// SetAppData sets or changes the host's app-data folder. It can always be set
// while unset; changing it later is refused with ErrAppDataInUse while any
// added stack has its state in the current folder. The folder itself is made as
// a plain directory on the mounted array.
func (s *Service) SetAppData(ctx context.Context, req AppDataSetRequest) (AppDataStatus, error) {
	s.poolMu.Lock()
	defer s.poolMu.Unlock()

	sp, ok := s.cfg.Current().Pool(req.PoolUUID)
	if !ok {
		return AppDataStatus{}, fmt.Errorf("%w: %q", ErrUnknownPool, req.PoolUUID)
	}
	folder := strings.TrimSpace(req.Folder)
	if folder == "" {
		folder = AppdataDir
	}
	if !folderNameRE.MatchString(folder) || folder == SnapshotsDir {
		return AppDataStatus{}, fmt.Errorf("%w: %q", ErrInvalidFolder, folder)
	}

	mp := sp.MountedAt()
	ms := parseMountInfo(s.mountinfo)[mp]
	mounted := ms.mounted
	readOnly := ms.readOnly
	if !mounted {
		if pools, err := s.bc.DiscoverPools(ctx); err == nil {
			for _, p := range pools {
				if p.UUID == sp.UUID && p.State == "mounted" && p.Mountdir != "" {
					mounted = true
					mp = p.Mountdir
					break
				}
			}
		}
	}
	if !mounted {
		return AppDataStatus{}, fmt.Errorf("%w: %s (%s) is not mounted", ErrPoolState, arrayLabel(sp), mp)
	}
	if readOnly {
		return AppDataStatus{}, fmt.Errorf("%w: %s (%s) is read-only", ErrReadOnly, arrayLabel(sp), mp)
	}

	cur := s.loadAppData(ctx)
	changing := cur.PoolUUID != "" && (cur.PoolUUID != sp.UUID || cur.Folder != folder)
	if changing && s.appDataUsers != nil {
		_, _, users, err := s.appDataUsers.AppDataSummary(ctx)
		if err != nil {
			return AppDataStatus{}, err
		}
		if len(users) > 0 {
			return AppDataStatus{}, fmt.Errorf("%w: move %s first", ErrAppDataInUse, strings.Join(users, ", "))
		}
	}

	targetPath := mp + "/" + folder
	if err := s.mkdir(targetPath); err != nil {
		return AppDataStatus{}, fmt.Errorf("create app-data directory %s: %w", targetPath, err)
	}

	next := appDataRecord{PoolUUID: sp.UUID, Folder: folder}
	if s.meta != nil {
		b, err := json.Marshal(next)
		if err != nil {
			return AppDataStatus{}, err
		}
		if err := s.meta.SetMeta(ctx, appDataKey, string(b)); err != nil {
			return AppDataStatus{}, fmt.Errorf("storing app-data directory: %w", err)
		}
	}
	s.dataMu.Lock()
	s.appData = next
	s.appDataLoaded = true
	s.dataMu.Unlock()
	s.invalidate()

	s.log.Info("app-data folder set", "path", targetPath, "pool", sp.UUID, "label", arrayLabel(sp))
	if s.mountListener != nil {
		s.mountListener.OnAppDataChanged(ctx)
	}
	st, err := s.Status(ctx)
	if err != nil {
		return s.appDataStatus(ctx, nil), nil
	}
	return st.AppData, nil
}

// CreateAppDataSubvolume creates a stack's state directory at path inside the
// app-data folder: a bcachefs subvolume when on bcachefs, or a plain directory
// otherwise (e.g. in tests). The parent app-data folder is created as a plain
// directory if needed.
func (s *Service) CreateAppDataSubvolume(ctx context.Context, path string) error {
	parent := filepath.Dir(path)
	if err := s.mkdir(parent); err != nil {
		return fmt.Errorf("create app-data directory %s: %w", parent, err)
	}
	if s.onBcachefs(parent) {
		if err := s.CreateSubvolume(ctx, path); err != nil {
			return err
		}
		if err := os.Chmod(path, 0o700); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	s.invalidate()
	if err := s.mkdirOne(path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := os.Chmod(path, 0o700); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// DeleteAppDataSubvolume deletes a stack's state directory or previous copy at
// path inside the app-data folder: deleting the bcachefs subvolume when on
// bcachefs (falling back to os.RemoveAll when it is a plain directory), or
// removing the directory directly otherwise.
func (s *Service) DeleteAppDataSubvolume(ctx context.Context, path string) error {
	path = filepath.Clean(path)
	parent := filepath.Dir(path)
	s.invalidate()
	s.dataMu.Lock()
	if _, ok := s.sizes[path]; ok {
		delete(s.sizes, path)
		s.saveSizesLocked(ctx)
	}
	s.dataMu.Unlock()
	if s.onBcachefs(parent) {
		subErr := s.bc.DeleteSnapshot(ctx, path)
		if subErr == nil {
			return nil
		}
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		// Plain directory inside bcachefs (for instance, moved manually).
		if rmErr := os.RemoveAll(path); rmErr == nil {
			return nil
		}
		return subErr
	}
	return os.RemoveAll(path)
}

// isAppDataSubvolume reports whether subvolume path svPath is inside an
// array's appdata folder (the default /<array>/appdata or the configured
// app-data folder). Stack state subvolumes are not listed as user subvolumes
// or exposed in the file browser.
func (s *Service) isAppDataSubvolume(mountdir, svPath, configuredPath string) bool {
	if _, ok := Rebase(svPath, mountdir+"/"+AppdataDir, ""); ok {
		return true
	}
	if configuredPath != "" {
		if _, ok := Rebase(svPath, configuredPath, ""); ok {
			return true
		}
	}
	return false
}

// ---- mountinfo watcher (late mounts and emergency read-only) ----

// seedMountStates snapshots the current mountinfo state of recorded arrays so
// the watcher knows what changed after AutoMount.
func (s *Service) seedMountStates() {
	mounts := parseMountInfo(s.mountinfo)
	s.mountWatchMu.Lock()
	defer s.mountWatchMu.Unlock()
	if s.lastMounts == nil {
		s.lastMounts = map[string]mountState{}
	}
	for _, p := range s.cfg.Current().Pools {
		s.lastMounts[p.UUID] = mounts[p.MountedAt()]
	}
}

// CheckMountsOnce inspects mountinfo once and notifies the mount listener on
// transitions (unmounted -> mounted, rw -> read-only, read-only -> rw).
func (s *Service) CheckMountsOnce(ctx context.Context) {
	mounts := parseMountInfo(s.mountinfo)
	pools := s.cfg.Current().Pools
	var mounted, becameRO, becameRW []config.Pool
	changed := false

	s.mountWatchMu.Lock()
	if s.lastMounts == nil {
		s.lastMounts = map[string]mountState{}
	}
	for _, p := range pools {
		mp := p.MountedAt()
		cur := mounts[mp]
		prev, hadPrev := s.lastMounts[p.UUID]
		s.lastMounts[p.UUID] = cur
		if cur != prev {
			changed = true
		}
		switch {
		case cur.mounted && cur.readOnly && (!hadPrev || !prev.readOnly):
			becameRO = append(becameRO, p)
		case cur.mounted && !cur.readOnly && hadPrev && prev.readOnly:
			becameRW = append(becameRW, p)
		case cur.mounted && !cur.readOnly && hadPrev && !prev.mounted:
			mounted = append(mounted, p)
		}
	}
	s.mountWatchMu.Unlock()

	if changed {
		s.invalidate()
	}
	if s.mountListener != nil {
		s.notifyMounts(ctx, becameRO, becameRW, mounted)
	}
	if changed {
		s.CheckProblems(ctx)
	}
}

func (s *Service) notifyMounts(ctx context.Context, becameRO, becameRW, mounted []config.Pool) {
	for _, p := range becameRO {
		s.log.Warn("array went read-only", "uuid", p.UUID, "mountpoint", p.MountedAt(), "label", arrayLabel(p))
		s.mountListener.OnArrayReadOnly(ctx, p.MountedAt(), arrayLabel(p))
	}
	for _, p := range becameRW {
		s.log.Info("array is read-write again", "uuid", p.UUID, "mountpoint", p.MountedAt(), "label", arrayLabel(p))
		s.mountListener.OnArrayReadWrite(ctx, p.MountedAt(), arrayLabel(p))
	}
	for _, p := range mounted {
		s.log.Info("array mounted", "uuid", p.UUID, "mountpoint", p.MountedAt(), "label", arrayLabel(p))
		s.mountListener.OnArrayMounted(ctx, p.MountedAt(), arrayLabel(p))
	}
}

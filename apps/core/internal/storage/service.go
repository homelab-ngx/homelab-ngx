// Package storage manages the arrays (bcachefs Pools and Caches) and plain
// partitions: the cached status view, mount and unmount (remembering which to
// mount at boot), the boot auto-mount routine and subvolume operations.
// Command execution lives in the bcachefs subpackage.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"homelab-ngx.com/core/internal/config"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/storage/bcachefs"
)

// statusTTL coalesces concurrent tabs and back-to-back polls so they don't
// hammer the disk-level bcachefs CLI. It stays below the page's 10s poll so
// each poll sees a fresh compute.
const statusTTL = 5 * time.Second

// statusComputeTimeout bounds the shared compute, which runs detached from any
// one caller's cancellation, so a hung CLI call cannot hold every caller.
const statusComputeTimeout = time.Minute

const statusKey = "status"

// healthInterval is how often every disk's SMART reading is refreshed.
// smartctl runs with -n standby, so a sleeping disk is skipped, not woken.
const healthInterval = 10 * time.Minute

// sizeInterval is how old a folder's measured size may get before the
// background loop measures it again. A restart re-measures only stale ones.
// A week: every run reads the pool's whole extents and reflink btrees, and
// the operator can measure on demand from the Storage page.
const sizeInterval = 7 * 24 * time.Hour

// sizesKey is the meta row that keeps measured folder sizes across restarts.
const sizesKey = "storage.folder_sizes"

// MetaStore keeps small values across restarts; *store.Store satisfies it.
type MetaStore interface {
	Meta(ctx context.Context, key string) (string, bool, error)
	SetMeta(ctx context.Context, key, value string) error
}

type folderSize struct {
	Bytes      int64     `json:"bytes"`
	MeasuredAt time.Time `json:"measured_at"`
}

// ErrUnknownPool means the uuid is not a stored pool.
var ErrUnknownPool = errors.New("unknown pool")

// MountRoot is the one directory partitions mount under, each at
// MountRoot/<name>. It is on /var: the root file system is read-only. Arrays
// made before roles mounted here too, until they move to their mount path.
const MountRoot = "/var/mnt"

var mountNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// ErrMountName is a partition name that cannot be a directory under MountRoot.
var ErrMountName = errors.New("a partition's name is up to 31 lowercase letters, digits and dashes, and starts with a letter or a digit")

// ErrNameTaken is a mount under a name something else has.
var ErrNameTaken = errors.New("another partition has that name")

// readlink is os.Readlink; tests replace it.
var readlink = os.Readlink

// Canonical is path written one way: the image's /mnt link (to MountRoot)
// written out, and a path through an old pool folder under MountRoot, now a
// symlink to its array's mount path, written as that path.
func Canonical(path string) string {
	if rest, ok := strings.CutPrefix(path, "/mnt/"); ok {
		path = MountRoot + "/" + rest
	}
	rest, ok := strings.CutPrefix(path, MountRoot+"/")
	if !ok {
		return path
	}
	name, sub, _ := strings.Cut(rest, "/")
	if target, err := readlink(MountRoot + "/" + name); err == nil && IsArrayPath(target) {
		if sub == "" {
			return target
		}
		return target + "/" + sub
	}
	return path
}

// Mountpoint is where the partition named name mounts.
func Mountpoint(name string) string { return MountRoot + "/" + name }

// MountName is the name of a partition (or an array made before roles)
// mounted at mountpoint; false when mountpoint is not a directory directly
// under MountRoot.
func MountName(mountpoint string) (string, bool) {
	name, ok := strings.CutPrefix(mountpoint, MountRoot+"/")
	if !ok || !mountNameRE.MatchString(name) {
		return "", false
	}
	return name, true
}

// ErrSubvolumeNotEmpty is returned when deleting a subvolume that still holds
// data.
var ErrSubvolumeNotEmpty = bcachefs.ErrSubvolumeNotEmpty

// Service is the storage domain.
type Service struct {
	bc  *bcachefs.Client
	cfg *config.Manager
	log *slog.Logger

	mu       sync.Mutex
	cache    *StorageStatus
	deadline time.Time
	gen      uint64
	flight   singleflight.Group

	// Background readings, merged into every status compute.
	meta      MetaStore
	dataMu    sync.Mutex
	health    map[string]DiskHealth // by device path
	sizes     map[string]folderSize // by subvolume path
	measureMu sync.Mutex            // one bcdu run at a time
	trees     map[string]folderTree // browse figures, by browse root
	folders   FolderSource          // the stacks' host folders; may be nil

	// Seams overridden by tests.
	now             func() time.Time
	ttl             time.Duration
	discoverTimeout time.Duration
	retryInterval   time.Duration
	onBcachefs      func(path string) bool
	mkdir           func(path string) error
	mkdirOne        func(path string) error
	readDir         func(path string) ([]os.DirEntry, error)
	statfs          func(path string) (total, free uint64, err error)
	mountinfo       string

	// parts remembers the mounted partitions; nil: partitions are not offered.
	parts PartitionStore

	// Arrays (arrays.go).
	rewriters []PathRewriter
	isDir     func(path string) bool        // the image ships an array's mount point
	isLink    func(path string) bool        // a folder under MountRoot is an old pool's symlink
	symlink   func(target, at string) error // os.Symlink

	// App-data folder & mount watcher (appdata.go).
	appData         appDataRecord
	appDataLoaded   bool
	installCache    installCacheRecord // the install's Cache step (installcache.go)
	findSystemPart  func(ctx context.Context, typ, label string) (bcachefs.SystemPartition, bool, error)
	appDataUsers    AppDataUsers
	mountListener   MountListener
	mountWatchMu    sync.Mutex
	lastMounts      map[string]mountState
	mountWatchEvery time.Duration

	// Storage problems (health.go).
	problems        ProblemSink
	problemMu       sync.Mutex // one reconcile at a time
	counters        map[string]errorCounter
	countersReady   bool
	countersSaved   string // the counters as last stored
	settingsMu      sync.Mutex
	settings        *StorageSettings // nil until read
	settingsChanged chan struct{}

	// Pool changes (pools.go, operation.go).
	poolMu                  sync.Mutex // one create, add, remove or delete at a time
	stackCheck, backupCheck func(context.Context, string) error
	users                   Users    // who uses a pool's folders; may be nil
	notify                  Notifier // tells the operator when disk removal finishes or fails; may be nil
	bg                      context.Context
	opMu                    sync.Mutex
	ops                     map[string]*poolOp // by pool uuid
	rmdir                   func(path string) error
	usageEvery              time.Duration // how often a removal reads its progress
	stallAfter              time.Duration // a removal with no progress for this long fails
	jobs                    *jobs.Service
}

// New wires a Service.
func New(bc *bcachefs.Client, cfg *config.Manager, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		bc: bc, cfg: cfg, log: log,
		health: map[string]DiskHealth{}, sizes: map[string]folderSize{}, trees: map[string]folderTree{},
		now: time.Now, ttl: statusTTL, onBcachefs: bc.OnBcachefs,
		mkdir:     func(path string) error { return os.MkdirAll(path, 0o755) },
		mkdirOne:  func(path string) error { return os.Mkdir(path, 0o755) },
		readDir:   os.ReadDir,
		statfs:    statfs,
		mountinfo: "/proc/self/mountinfo",
		isDir: func(path string) bool {
			fi, err := os.Stat(path)
			return err == nil && fi.IsDir()
		},
		isLink: func(path string) bool {
			fi, err := os.Lstat(path)
			return err == nil && fi.Mode()&os.ModeSymlink != 0
		},
		symlink:         os.Symlink,
		discoverTimeout: 2 * time.Minute, retryInterval: 5 * time.Second,
		bg: context.Background(), ops: map[string]*poolOp{}, rmdir: os.Remove,
		usageEvery: 5 * time.Second, stallAfter: 15 * time.Minute,
		mountWatchEvery: mountWatchInterval, lastMounts: map[string]mountState{},
		settingsChanged: make(chan struct{}, 1),
		findSystemPart:  bc.FindSystemPartition,
	}
}

// Notifier receives storage operation events (*notifications.Notifier).
type Notifier interface {
	Send(ctx context.Context, m notifications.Message) (string, error)
}

// UseNotifier sets the notification sink for storage operations.
func (s *Service) UseNotifier(n Notifier) { s.notify = n }

// UseStore keeps measured folder sizes in m across restarts.
func (s *Service) UseStore(m MetaStore) { s.meta = m }

func (s *Service) invalidate() {
	s.mu.Lock()
	s.cache = nil
	s.gen++
	s.flight.Forget(statusKey)
	s.mu.Unlock()
}

// ---- status ----

// Status returns pools, unassigned disks and subvolumes, cached for statusTTL.
// Concurrent misses share one compute, which runs detached from the first
// caller's cancellation so one aborted request does not fail the others.
func (s *Service) Status(ctx context.Context) (StorageStatus, error) {
	s.mu.Lock()
	if s.cache != nil && s.now().Before(s.deadline) {
		out := *s.cache
		s.mu.Unlock()
		return out, nil
	}
	s.mu.Unlock()

	ch := s.flight.DoChan(statusKey, func() (any, error) {
		s.mu.Lock()
		gen := s.gen
		s.mu.Unlock()
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusComputeTimeout)
		defer cancel()
		st, err := s.compute(cctx)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		if s.gen == gen {
			s.cache, s.deadline = &st, s.now().Add(s.ttl)
		}
		s.mu.Unlock()
		return st, nil
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return StorageStatus{}, r.Err
		}
		return r.Val.(StorageStatus), nil
	case <-ctx.Done():
		return StorageStatus{}, ctx.Err()
	}
}

// arrayLabel is the label a recorded array goes by.
func arrayLabel(sp config.Pool) string {
	if sp.Label != "" {
		return sp.Label
	}
	return defaultLabel(sp.Mountpoint)
}

func (s *Service) compute(ctx context.Context) (StorageStatus, error) {
	snap := s.cfg.Current()
	stored := make(map[string]config.Pool, len(snap.Pools))
	for _, p := range snap.Pools {
		stored[p.UUID] = p
	}

	pools, err := s.bc.DiscoverPools(ctx)
	if err != nil {
		s.log.Error("DiscoverPools failed", "error", err)
		return StorageStatus{}, err
	}

	var diskNames []string
	for i := range pools {
		p := &pools[i]
		if _, ok := stored[p.UUID]; !ok {
			continue
		}
		if p.State == "mounted" && p.Mountdir != "" {
			if u, err := s.bc.GetPoolUsage(ctx, p.Mountdir); err == nil {
				p.Usage = u
			} else {
				s.log.Error("failed to get pool usage", "mountdir", p.Mountdir, "error", err)
			}
			if fsu, err := s.bc.FSUsage(ctx, p.Mountdir); err == nil {
				byName := make(map[string]bcachefs.DeviceUsage, len(fsu.Devices))
				for _, du := range fsu.Devices {
					byName[du.Name] = du
				}
				for j := range p.Disks {
					if du, ok := byName[p.Disks[j].Name]; ok {
						p.Disks[j].Usage = &bcachefs.DiskUsage{
							SizeBytes:   du.Size,
							UsedBytes:   du.Used,
							UsedPercent: du.UsedPercent,
						}
					}
				}
				if p.Usage != nil {
					p.Usage.CachedBytes = fsu.CachedBytes
					p.Usage.ReconcileDataBytes = fsu.ReconcileData
					p.Usage.ReconcileMetadataBytes = fsu.ReconcileMeta
				}
			} else {
				s.log.Debug("failed to read bcachefs fs usage", "mountdir", p.Mountdir, "error", err)
			}
		}
		for _, d := range p.Disks {
			if d.Name != "" {
				diskNames = append(diskNames, d.Name)
			}
		}
	}
	if len(diskNames) > 0 {
		if io, err := s.bc.GetDiskIO(ctx, diskNames); err == nil {
			for i := range pools {
				for j := range pools[i].Disks {
					d := &pools[i].Disks[j]
					if st, ok := io[d.Name]; ok {
						d.IO = &st
					}
				}
			}
		} else {
			s.log.Error("failed to get disk I/O stats", "error", err)
		}
	}

	spare, err := s.spareDisks(ctx, pools)
	if err != nil {
		s.log.Error("listing spare disks failed", "error", err)
		return StorageStatus{}, err
	}

	configuredAppData := s.AppDataPath()
	subvolumes := []Subvolume{}
	for _, p := range pools {
		if _, ok := stored[p.UUID]; ok && p.State == "mounted" && p.Mountdir != "" {
			if subs, err := s.bc.ListSubvolumes(ctx, p.Mountdir); err == nil {
				paths := make([]string, len(subs))
				for i, sv := range subs {
					paths[i] = sv.Path
				}
				var opts map[string]bcachefs.FileOptions
				if len(paths) > 0 {
					var oerr error
					opts, oerr = s.bc.GetFileOptions(ctx, paths)
					if oerr != nil {
						s.log.Debug("failed to read subvolume options", "mountdir", p.Mountdir, "error", oerr)
						opts = nil
					}
				}
				for _, sv := range subs {
					// A backup run's snapshots and stack app-data subvolumes are not user folders to show.
					if _, ok := Rebase(sv.Path, p.Mountdir+"/"+SnapshotsDir, ""); ok {
						continue
					}
					if s.isAppDataSubvolume(p.Mountdir, sv.Path, configuredAppData) {
						continue
					}
					out := Subvolume{Id: sv.ID, Path: sv.Path, UsedBytes: sv.UsedBytes}
					if opts != nil {
						o := opts[filepath.Clean(sv.Path)]
						out.Profile = classifyProfile(p, o)
						out.DataReplicas = o.DataReplicas
						out.ForegroundTarget = o.ForegroundTarget
						out.BackgroundTarget = o.BackgroundTarget
						out.PromoteTarget = o.PromoteTarget
					}
					subvolumes = append(subvolumes, out)
				}
			}
		}
	}

	out := StorageStatus{
		Pools:      make([]Pool, 0, len(pools)),
		Found:      []Found{},
		Unassigned: make([]Disk, 0, len(spare)),
		Subvolumes: subvolumes,
	}
	slices.SortFunc(pools, func(a, b bcachefs.Pool) int {
		return strings.Compare(stored[a.UUID].Mountpoint+a.UUID, stored[b.UUID].Mountpoint+b.UUID)
	})
	mounts := parseMountInfo(s.mountinfo)
	for _, p := range pools {
		sp, ok := stored[p.UUID]
		if !ok {
			out.Found = append(out.Found, toFound(p))
			continue
		}
		pool := toPool(p, sp)
		if pool.Mountdir != "" {
			pool.ReadOnly = mounts[pool.Mountdir].readOnly
		}
		pool.Operation = s.operation(p.UUID)
		out.Pools = append(out.Pools, pool)
	}
	if out.Partitions, err = s.listPartitions(ctx); err != nil {
		s.log.Error("failed to list partitions", "error", err)
		out.Partitions = []Partition{}
	}
	for _, c := range spare {
		d := toDisk(c.Disk)
		d.Contents, d.Parent = c.Contents, c.Parent
		out.Unassigned = append(out.Unassigned, d)
	}
	s.decorate(&out)
	out.AppData = s.appDataStatus(ctx, out.Pools)
	return out, nil
}

// decorate merges the background readings (disk health, folder sizes).
func (s *Service) decorate(st *StorageStatus) {
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	apply := func(d *Disk) {
		if h, ok := s.health[d.Path]; ok {
			d.Health = &h
		}
	}
	for i := range st.Pools {
		for j := range st.Pools[i].Disks {
			apply(&st.Pools[i].Disks[j])
		}
	}
	for i := range st.Unassigned {
		apply(&st.Unassigned[i])
	}
	for i := range st.Found {
		for j := range st.Found[i].Disks {
			apply(&st.Found[i].Disks[j])
		}
	}
	for i := range st.Subvolumes {
		if fs, ok := s.sizes[st.Subvolumes[i].Path]; ok {
			at := fs.MeasuredAt
			st.Subvolumes[i].UsedBytes, st.Subvolumes[i].MeasuredAt = fs.Bytes, &at
		}
	}
}

// ---- background readings ----

// Run keeps disk health, folder sizes and mount state fresh until ctx ends.
// Start it after the pools mount: folders are only listed on a mounted pool.
func (s *Service) Run(ctx context.Context) {
	s.loadSizes(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { s.every(ctx, healthInterval, s.checkHealth) })
	wg.Go(func() { s.every(ctx, time.Hour, func(ctx context.Context) { s.measureStale(ctx, sizeInterval) }) })
	wg.Go(func() { s.every(ctx, s.mountWatchEvery, s.CheckMountsOnce) })
	wg.Go(func() { s.runProblems(ctx) })
	wg.Wait()
}

func (s *Service) every(ctx context.Context, d time.Duration, fn func(context.Context)) {
	fn(ctx)
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn(ctx)
		}
	}
}

// checkHealth reads SMART on every pool and spare disk. A disk that is
// asleep keeps its last reading.
func (s *Service) checkHealth(ctx context.Context) {
	st, err := s.Status(ctx)
	if err != nil {
		return
	}
	var paths []string
	for _, p := range st.Pools {
		for _, d := range p.Disks {
			paths = append(paths, d.Path)
		}
	}
	for _, d := range st.Unassigned {
		paths = append(paths, d.Path)
	}
	changed := false
	for _, path := range paths {
		if path == "" {
			continue
		}
		h, err := s.bc.DiskHealth(ctx, path)
		if err != nil {
			if !errors.Is(err, bcachefs.ErrNoReading) {
				s.log.Warn("SMART check failed", "device", path, "error", err)
			}
			continue
		}
		s.dataMu.Lock()
		s.health[path] = DiskHealth{
			Passed: h.Passed, TemperatureC: h.TemperatureC, PowerOnHours: h.PowerOnHours,
			BadSectors: h.BadSectors, CheckedAt: s.now(),
		}
		s.dataMu.Unlock()
		changed = true
	}
	if changed {
		s.invalidate()
	}
}

// measureStale measures every folder whose size is missing or older than maxAge.
func (s *Service) measureStale(ctx context.Context, maxAge time.Duration) {
	st, err := s.Status(ctx)
	if err != nil {
		return
	}
	var stale []string
	s.dataMu.Lock()
	for _, sv := range st.Subvolumes {
		if fs, ok := s.sizes[sv.Path]; !ok || s.now().Sub(fs.MeasuredAt) >= maxAge {
			stale = append(stale, sv.Path)
		}
	}
	s.dataMu.Unlock()
	if len(stale) > 0 {
		s.SubvolumeUsage(ctx, stale)
	}
}

func (s *Service) loadSizes(ctx context.Context) {
	if s.meta == nil {
		return
	}
	v, ok, err := s.meta.Meta(ctx, sizesKey)
	if err != nil || !ok {
		return
	}
	var sizes map[string]folderSize
	if err := json.Unmarshal([]byte(v), &sizes); err != nil {
		s.log.Warn("stored folder sizes unreadable", "error", err)
		return
	}
	s.dataMu.Lock()
	for k, v := range sizes {
		s.sizes[k] = v
	}
	s.dataMu.Unlock()
	s.invalidate()
}

// saveSizesLocked stores the measured sizes; call with dataMu held.
func (s *Service) saveSizesLocked(ctx context.Context) {
	if s.meta == nil {
		return
	}
	b, _ := json.Marshal(s.sizes)
	if err := s.meta.SetMeta(ctx, sizesKey, string(b)); err != nil {
		s.log.Warn("failed to store folder sizes", "error", err)
	}
}

func toDisk(d bcachefs.Disk) Disk {
	out := Disk{
		Name: d.Name, Path: d.Path, Size: int64(d.Size), Type: d.Type, Model: d.Model, Serial: d.Serial,
		Fstype: d.FSType, Mountpoint: d.Mountpoint, Label: d.Label, HasChildren: d.HasChildren,
		BcachefsLabel: d.BcachefsLabel, DataTarget: d.DataTarget, MetadataTarget: d.MetadataTarget,
		FriendlyName: d.FriendlyName, State: d.State, Kind: diskKind(d),
	}
	if d.IO != nil {
		out.Io = &DiskIOStats{
			DeviceName: d.IO.DeviceName, ReadIos: int64(d.IO.ReadIOs), WriteIos: int64(d.IO.WriteIOs),
			ReadSectors: int64(d.IO.ReadSectors), WriteSectors: int64(d.IO.WriteSectors),
			IoInProgress: int64(d.IO.IOInProgress),
		}
	}
	if d.Usage != nil {
		out.Usage = &DiskUsage{
			SizeBytes:   int64(d.Usage.SizeBytes),
			UsedBytes:   int64(d.Usage.UsedBytes),
			UsedPercent: d.Usage.UsedPercent,
		}
	}
	return out
}

func toFound(p bcachefs.Pool) Found {
	out := Found{
		Uuid: p.UUID, FsLabel: p.Label, Disks: make([]Disk, 0, len(p.Disks)), Missing: p.Missing,
		Encrypted: p.Encrypted, DataReplicas: p.DataReplicas, Compression: p.Compression,
		Tiered: p.ForegroundTarget != "" || p.BackgroundTarget != "" || p.PromoteTarget != "",
		State:  PoolState(p.State), Mountdir: p.Mountdir,
	}
	if out.Missing == nil {
		out.Missing = []string{}
	}
	for _, d := range p.Disks {
		out.Disks = append(out.Disks, toDisk(d))
		out.Size += int64(d.Size)
	}
	return out
}

func toPool(p bcachefs.Pool, sp config.Pool) Pool {
	out := Pool{
		Uuid: p.UUID, State: PoolState(p.State), Mountdir: p.Mountdir, FsLabel: p.Label,
		Label: arrayLabel(sp), Role: sp.Role, MountPath: sp.Mountpoint, Compression: p.Compression,
		DataReplicas: p.DataReplicas, MetadataReplicas: p.MetadataReplicas,
		ForegroundTarget: p.ForegroundTarget, BackgroundTarget: p.BackgroundTarget,
		PromoteTarget: p.PromoteTarget, MetadataTarget: p.MetadataTarget,
		AutoMount: sp.AutoMount, Disks: make([]Disk, 0, len(p.Disks)), Missing: p.Missing,
	}
	if out.Role == "" {
		out.Role = RolePool
	}
	for _, d := range p.Disks {
		out.Disks = append(out.Disks, toDisk(d))
	}
	if p.Usage != nil {
		out.Usage = &PoolUsage{
			TotalBytes:             int64(p.Usage.TotalBytes),
			UsedBytes:              int64(p.Usage.UsedBytes),
			AvailableBytes:         int64(p.Usage.AvailableBytes),
			UsedPercent:            p.Usage.UsedPercent,
			CachedBytes:            int64(p.Usage.CachedBytes),
			ReconcileDataBytes:     int64(p.Usage.ReconcileDataBytes),
			ReconcileMetadataBytes: int64(p.Usage.ReconcileMetadataBytes),
		}
	}
	return out
}

// ---- mount / unmount ----

// Array auto-mount follows the last explicit mount/unmount: mounting an
// array records auto_mount=true for it, unmounting records false. A reboot,
// poweroff or power loss doesn't touch it, so AutoMount at startup re-mounts
// exactly the arrays that were mounted before.

// Mount mounts a recorded array by UUID where it mounts, and remembers it
// for auto-mount. A bcachefs no array records is imported instead.
func (s *Service) Mount(ctx context.Context, uuid string) error {
	sp, ok := s.cfg.Current().Pool(uuid)
	if !ok {
		return fmt.Errorf("%w: %q; import it first", ErrUnknownPool, uuid)
	}
	at := sp.MountedAt()
	s.invalidate()
	if err := s.open(ctx, at); err != nil {
		return err
	}
	if err := s.bc.MountUUID(ctx, uuid, at); err != nil {
		s.guard(ctx, at)
		return err
	}
	if _, err := s.cfg.SetPoolAutoMount(ctx, uuid, "", true); err != nil {
		s.log.Error("auto-mount: failed to store array", "mountpoint", at, "error", err)
	}
	// A status read while the mount ran has cached the array as unmounted.
	s.invalidate()
	s.mountWatchMu.Lock()
	if s.lastMounts == nil {
		s.lastMounts = map[string]mountState{}
	}
	ms := parseMountInfo(s.mountinfo)[at]
	if !ms.mounted {
		ms.mounted = true
	}
	s.lastMounts[uuid] = ms
	s.mountWatchMu.Unlock()
	if s.mountListener != nil && !ms.readOnly {
		go s.mountListener.OnArrayMounted(context.WithoutCancel(ctx), at, arrayLabel(sp))
	}
	return nil
}

// open readies a mountpoint: an array's mount path must be a folder the
// image ships; a folder under MountRoot is made and its guard lifted.
func (s *Service) open(ctx context.Context, mountpoint string) error {
	if IsArrayPath(mountpoint) {
		if !s.isDir(mountpoint) {
			return fmt.Errorf("%w: the image has no %s", ErrNoMountPoint, mountpoint)
		}
		return nil
	}
	if _, ok := MountName(mountpoint); ok && s.isLink(mountpoint) {
		return fmt.Errorf("%w: %s is an old pool's link", ErrNameTaken, mountpoint)
	}
	if err := s.mkdir(mountpoint); err != nil {
		return fmt.Errorf("make %s: %w", mountpoint, err)
	}
	if err := s.bc.ClearImmutable(ctx, mountpoint); err != nil {
		s.log.Debug("chattr -i failed (directory may not be immutable)", "mountpoint", mountpoint, "error", err)
	}
	return nil
}

// guard makes the empty directory under MountRoot of something that is not
// mounted immutable. It is on /var: without the flag, whatever writes to its
// paths would fill the system disk instead. An array's mount path needs no
// guard: it is a folder on the read-only root.
func (s *Service) guard(ctx context.Context, mountpoint string) {
	if _, ok := MountName(mountpoint); !ok {
		return
	}
	if err := s.bc.SetImmutable(ctx, mountpoint); err != nil {
		s.log.Warn("chattr +i failed: the unmounted directory can be written to", "mountpoint", mountpoint, "error", err)
	}
}

// Unmount unmounts an array and records auto_mount=false for it.
func (s *Service) Unmount(ctx context.Context, mountpoint string) error {
	if s.busyAt(mountpoint) {
		return ErrBusy
	}
	snap := s.cfg.Current()
	s.invalidate()
	if err := s.bc.Unmount(ctx, mountpoint); err != nil {
		return err
	}
	s.guard(ctx, mountpoint)
	// As after a mount: a read during the unmount cached the array as mounted.
	defer s.invalidate()
	for _, p := range snap.Pools {
		if p.MountedAt() == mountpoint {
			if _, err := s.cfg.SetPoolAutoMount(ctx, p.UUID, "", false); err != nil {
				s.log.Error("auto-mount: failed to store array", "mountpoint", mountpoint, "error", err)
			} else {
				s.log.Info("auto-mount state saved", "mountpoint", mountpoint, "auto_mount", false)
			}
			break
		}
	}
	return nil
}

// UpdatePool changes whether a recorded array is mounted at boot, its label,
// or both.
func (s *Service) UpdatePool(ctx context.Context, uuid string, patch PoolPatch) error {
	if _, ok := s.cfg.Current().Pool(uuid); !ok {
		return fmt.Errorf("%w: %q", ErrUnknownPool, uuid)
	}
	if patch.Label != nil {
		if err := s.Rename(ctx, uuid, *patch.Label); err != nil {
			return err
		}
	}
	if patch.AutoMount != nil {
		if _, err := s.cfg.SetPoolAutoMount(ctx, uuid, "", *patch.AutoMount); err != nil {
			return err
		}
	}
	s.invalidate()
	return nil
}

// AutoMount mounts every array stored with auto_mount at boot, then the
// partitions. On a cold boot the disks can still be enumerating when the
// daemon starts, so an array that is not discovered yet is retried for up to
// the discovery timeout (2 minutes). An array made before roles moves to its
// mount path first, once the image has it.
func (s *Service) AutoMount(ctx context.Context) {
	s.moveLegacy(ctx)
	s.autoMountPools(ctx)
	s.autoMountPartitions(ctx)
	s.seedMountStates()
}

func (s *Service) autoMountPools(ctx context.Context) {
	pending := make(map[string]config.Pool)
	for _, p := range s.cfg.Current().Pools {
		if p.AutoMount {
			pending[p.UUID] = p
		}
	}
	if len(pending) == 0 {
		return
	}
	deadline := s.now().Add(s.discoverTimeout)
	for {
		pools, err := s.bc.DiscoverPools(ctx)
		if err != nil {
			s.log.Error("failed to discover bcachefs arrays during boot", "error", err)
		}
		for _, p := range pools {
			pc, ok := pending[p.UUID]
			if !ok {
				continue
			}
			delete(pending, p.UUID)
			at := pc.MountedAt()
			if p.State == "mounted" && p.Mountdir == at {
				s.log.Info("array already mounted", "uuid", pc.UUID, "mountpoint", at)
				continue
			}
			s.log.Info("auto-mounting array", "uuid", pc.UUID, "mountpoint", at)
			if err := s.open(ctx, at); err != nil {
				s.log.Error("failed to auto-mount array", "uuid", pc.UUID, "error", err)
				continue
			}
			if err := s.bc.MountUUID(ctx, pc.UUID, at); err != nil {
				s.log.Error("failed to auto-mount array", "uuid", pc.UUID, "error", err)
				s.guard(ctx, at)
			}
		}
		if len(pending) == 0 {
			return
		}
		if s.now().After(deadline) {
			for uuid, p := range pending {
				s.log.Error("auto-mount array not found", "uuid", uuid)
				// A folder under MountRoot must not take the writes meant for it.
				if _, ok := MountName(p.MountedAt()); ok {
					if err := s.mkdir(p.MountedAt()); err == nil {
						s.guard(ctx, p.MountedAt())
					}
				}
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.retryInterval):
		}
	}
}

// ---- subvolumes ----

// SubvolumeUsage returns bytes used per path; -1 where it could not be computed.
// Measured sizes are kept (and stored) for the status view.
func (s *Service) SubvolumeUsage(ctx context.Context, paths []string) map[string]int64 {
	s.measureMu.Lock()
	defer s.measureMu.Unlock()
	sizes, err := s.bc.FolderSizes(ctx, paths)
	if err != nil {
		s.log.Error("failed to measure folder sizes", "error", err)
	}
	s.shrinkBtreeCache()
	out := make(map[string]int64, len(paths))
	measured := map[string]folderSize{}
	for _, p := range paths {
		n, ok := sizes[filepath.Clean(p)]
		if !ok {
			out[p] = -1
			continue
		}
		out[p] = n
		measured[p] = folderSize{Bytes: n, MeasuredAt: s.now()}
	}
	if len(measured) > 0 {
		s.dataMu.Lock()
		for k, v := range measured {
			s.sizes[k] = v
		}
		s.saveSizesLocked(context.WithoutCancel(ctx))
		s.dataMu.Unlock()
		s.invalidate()
	}
	return out
}

// shrinkBtreeCache frees what a bcdu run left in the kernel's btree cache.
func (s *Service) shrinkBtreeCache() {
	if err := s.bc.ShrinkBtreeCache(); err != nil {
		s.log.Warn("failed to shrink the bcachefs btree cache after measuring", "error", err)
	}
}

// CreateSubvolume creates a subvolume at path.
func (s *Service) CreateSubvolume(ctx context.Context, path string) error {
	s.invalidate()
	return s.bc.CreateSubvolume(ctx, path)
}

func (s *Service) deletedSubvolume(ctx context.Context, path string) {
	s.invalidate()
	s.dataMu.Lock()
	if _, ok := s.sizes[path]; ok {
		delete(s.sizes, path)
		s.saveSizesLocked(ctx)
	}
	s.dataMu.Unlock()
}

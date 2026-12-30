package nixbuild

// The Nix store's room. Every stack is a system in the store, each with its
// own nixpkgs, so the store grows with every update. A stack keeps its
// current generation and the newest few it can go back to; the rest leave
// its profile, and the store's garbage is collected after a stack was
// updated, rolled back or removed, and when the disk runs low.

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
)

// StoreConfig connects the Nix store to the stack service's source roots
// and daemon lifetime. Stack and draft builds share Gate.
type StoreConfig struct {
	StoreDir, StoreFile, StoreDataDir, StateDir string
	BuildsDir, BasesDir                         string

	Gate          *StoreGate
	Runner        cmdrunner.Runner
	Log           *slog.Logger
	Now           func() time.Time
	Background    func() context.Context
	RootNixpkgs   func(context.Context, string)
	UnrootNixpkgs func(context.Context)
	TimeZone      func() string
	Env           func() []string
	// Statfs and BuildBase default to the host filesystem and the real build.
	Statfs    func(string) (uint64, uint64, error)
	BuildBase func(context.Context, string) ([]string, error)
}

// Store owns the measurements and prepared bases persisted in one record.
// When both locks are needed, acquire basesMu first.
type Store struct {
	config       StoreConfig
	storeMu      sync.Mutex
	storeRec     *storeRecord
	basesMu      sync.Mutex
	bases        map[string]StackBase
	basesRunning bool
}

func NewStore(config StoreConfig) *Store {
	if config.Statfs == nil {
		config.Statfs = diskRoom
	}
	s := &Store{config: config}
	if config.BuildBase == nil {
		s.config.BuildBase = s.BuildBase
	}
	return s
}

func (s *Store) run(ctx context.Context, timeout time.Duration, name string, args ...string) (cmdrunner.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return s.config.Runner.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: name, Args: args})
}

const (
	// storeFloor is the free space under which the store is collected
	// whether or not a stack changed. nix collects by itself during a build
	// that leaves less than half of it (min-free in the image's nix.conf).
	storeFloor = 8 << 30
	// storeEvery is how often the free space is looked at and the store
	// measured.
	storeEvery   = 24 * time.Hour
	storeSettle  = 5 * time.Minute // after the daemon starts, before the first look
	collectTime  = 2 * time.Hour
	measureTime  = 30 * time.Minute
	storeDataDir = "/var"
	// defaultCollectDelay is how long a collection waits after it was asked
	// for, so that stacks updated one after another are collected for once.
	defaultCollectDelay = 2 * time.Minute
)

// DiskPartKind identifies one measured category of files on the system disk.
type DiskPartKind string

const (
	DiskPartStackData DiskPartKind = "stack_data"
	DiskPartLogs      DiskPartKind = "logs"
	DiskPartCaches    DiskPartKind = "caches"
	DiskPartMachines  DiskPartKind = "machines"
	DiskPartUpdates   DiskPartKind = "updates"
)

// DiskPart is one measured category of files on the system disk.
type DiskPart struct {
	Kind  DiskPartKind `json:"kind" enum:"stack_data,logs,caches,machines,updates" doc:"Category of files on the system disk."`
	Bytes int64        `json:"bytes" doc:"Measured size in bytes."`
}

// NixStore is the Nix store's use of its disk.
type NixStore struct {
	UsedBytes    int64       `json:"used_bytes" doc:"Size of the store; -1 until it is measured."`
	MeasuredAt   *time.Time  `json:"measured_at,omitempty" doc:"When used_bytes was measured."`
	FreeBytes    int64       `json:"free_bytes" doc:"Free on the file system the store is on."`
	TotalBytes   int64       `json:"total_bytes" doc:"Size of the file system the store is on."`
	OwnPartition bool        `json:"own_partition" doc:"The store has a partition of its own (a host installed before the store moved to /var); otherwise it shares the host's data partition."`
	Parts        []DiskPart  `json:"parts,omitempty" doc:"Measured categories on the system disk besides the Nix store, when the store shares the host's data partition."`
	CollectedAt  *time.Time  `json:"collected_at,omitempty" doc:"When garbage was last collected."`
	FreedBytes   int64       `json:"freed_bytes" doc:"What that collection freed."`
	Collecting   bool        `json:"collecting" doc:"A collection is running or about to."`
	Bases        []StackBase `json:"bases" doc:"The stack bases built ahead for the channels' newest commits, by channel: the NixOS system every stack shares, its build tools and the commit's nixpkgs source, kept until every stack on the channel runs the commit."`
}

// storeRecord is what the daemon remembers of the store between restarts.
type storeRecord struct {
	UsedBytes   int64       `json:"used_bytes"`
	MeasuredAt  *time.Time  `json:"measured_at,omitempty"`
	Parts       []DiskPart  `json:"parts,omitempty"`
	CollectedAt *time.Time  `json:"collected_at,omitempty"`
	FreedBytes  int64       `json:"freed_bytes"`
	Bases       []StackBase `json:"bases,omitempty"`
}

// StoreGate keeps a collection and a build apart. A build's result is in
// the store before anything refers to it (`nix build --no-link`, then the
// profile is set), and a collection in between would delete it. Builds run
// together; a collection waits for them, and they wait for it.
type StoreGate struct {
	delay   time.Duration
	mu      sync.Mutex
	cond    *sync.Cond
	builds  int
	running bool
	pending bool
	timer   *time.Timer
	fn      func()
}

// NewStoreGate returns a gate whose garbage collection waits collectDelay
// after a request (defaulting to 2 minutes when collectDelay <= 0).
func NewStoreGate(collectDelay time.Duration) *StoreGate {
	if collectDelay <= 0 {
		collectDelay = defaultCollectDelay
	}
	g := &StoreGate{delay: collectDelay}
	g.cond = sync.NewCond(&g.mu)
	return g
}

// Hold marks a build as running until the returned function is called.
func (g *StoreGate) Hold() (release func()) {
	g.mu.Lock()
	for g.running {
		g.cond.Wait()
	}
	g.builds++
	g.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.builds--
			g.arm()
			g.mu.Unlock()
		})
	}
}

// request asks for one run of fn once no build runs; asking again before it
// starts changes nothing.
func (g *StoreGate) request(fn func()) {
	g.mu.Lock()
	g.fn, g.pending = fn, true
	g.arm()
	g.mu.Unlock()
}

// arm starts the wait before a pending run. g.mu is held.
func (g *StoreGate) arm() {
	if !g.pending || g.running || g.builds > 0 {
		return
	}
	if g.timer != nil {
		g.timer.Stop()
	}
	g.timer = time.AfterFunc(g.delay, g.fire)
}

func (g *StoreGate) fire() {
	g.mu.Lock()
	if !g.pending || g.running || g.builds > 0 {
		g.mu.Unlock()
		return
	}
	g.pending, g.running = false, true
	fn := g.fn
	g.mu.Unlock()
	fn()
	g.mu.Lock()
	g.running = false
	g.cond.Broadcast()
	g.arm()
	g.mu.Unlock()
}

func (g *StoreGate) busy() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pending || g.running
}

// CollectSoon asks for a collection of the store's garbage.
func (s *Store) CollectSoon() {
	if s.config.StoreDir == "" {
		return
	}
	s.config.Gate.request(s.collect)
}

// collect deletes what nothing in the store refers to any more, then
// measures the store.
func (s *Store) collect() {
	ctx := s.config.Background()
	s.config.UnrootNixpkgs(ctx)
	_, before, _ := s.config.Statfs(s.storeMount())
	if _, err := s.run(ctx, collectTime, "nix-collect-garbage"); err != nil {
		s.config.Log.Warn("the Nix store was not collected", "error", err)
		return
	}
	_, after, _ := s.config.Statfs(s.storeMount())
	now := s.config.Now()
	var freed int64
	if after > before {
		freed = int64(after - before)
	}
	s.storeMu.Lock()
	rec := s.storeRecordLocked()
	rec.CollectedAt, rec.FreedBytes = &now, freed
	s.saveStoreLocked(rec)
	s.storeMu.Unlock()
	s.config.Log.Info("collected the Nix store", "freed_bytes", freed)
	s.MeasureStore(ctx)
}

func (s *Store) dataDir() string {
	if s.config.StoreDataDir != "" {
		return s.config.StoreDataDir
	}
	return storeDataDir
}

type diskPartSpec struct {
	kind  DiskPartKind
	paths []string
}

func (s *Store) diskPartSpecs() []diskPartSpec {
	data := s.dataDir()
	stateDir := s.config.StateDir
	if stateDir == "" {
		stateDir = filepath.Join(data, "lib/homelab/appdata/stacks")
	}
	return []diskPartSpec{
		{kind: DiskPartStackData, paths: []string{stateDir}},
		{kind: DiskPartLogs, paths: []string{filepath.Join(data, "log")}},
		{kind: DiskPartCaches, paths: []string{filepath.Join(data, "cache")}},
		{kind: DiskPartMachines, paths: []string{filepath.Join(data, "lib/machines")}},
		{kind: DiskPartUpdates, paths: []string{
			filepath.Join(data, "lib/extensions.d"),
			filepath.Join(data, "lib/homelab/updates"),
		}},
	}
}

func pathsOverlap(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	return strings.HasPrefix(ca, cb+string(filepath.Separator)) || strings.HasPrefix(cb, ca+string(filepath.Separator))
}

func (s *Store) measureDirBytes(ctx context.Context, path string, matchPath bool) (int64, bool) {
	if _, err := os.Stat(path); err != nil {
		return 0, false
	}
	res, err := s.run(ctx, measureTime, "du", "-sxB1", path)
	if err != nil {
		return 0, false
	}
	clean := filepath.Clean(path)
	for line := range strings.SplitSeq(strings.TrimSpace(res.Stdout), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if matchPath {
			_, gotPath, ok := strings.Cut(line, "\t")
			if !ok || filepath.Clean(strings.TrimSpace(gotPath)) != clean {
				continue
			}
		}
		n, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		return n, true
	}
	return 0, false
}

func (s *Store) measureDiskParts(ctx context.Context) []DiskPart {
	mount := s.storeMount()
	var parts []DiskPart
	for _, spec := range s.diskPartSpecs() {
		var sum int64
		for _, p := range spec.paths {
			if p == "" || pathsOverlap(p, s.config.StoreDir) {
				continue
			}
			if _, err := os.Stat(p); err != nil {
				continue
			}
			if !sameFilesystem(p, mount) {
				continue
			}
			if n, ok := s.measureDirBytes(ctx, p, true); ok && n > 0 {
				sum += n
			}
		}
		if sum > 0 {
			parts = append(parts, DiskPart{Kind: spec.kind, Bytes: sum})
		}
	}
	slices.SortFunc(parts, func(a, b DiskPart) int {
		if a.Bytes != b.Bytes {
			if a.Bytes > b.Bytes {
				return -1
			}
			return 1
		}
		return strings.Compare(string(a.Kind), string(b.Kind))
	})
	return parts
}

// MeasureStore reads the store's size, which takes a while on a large one.
func (s *Store) MeasureStore(ctx context.Context) {
	if _, err := os.Stat(s.config.StoreDir); err != nil {
		return // nothing was built yet
	}
	used, ok := s.measureDirBytes(ctx, s.config.StoreDir, false)
	if !ok {
		s.config.Log.Warn("the Nix store was not measured")
		return
	}
	var parts []DiskPart
	if sameFilesystem(s.storeMount(), s.dataDir()) {
		parts = s.measureDiskParts(ctx)
	}
	now := s.config.Now()
	s.storeMu.Lock()
	rec := s.storeRecordLocked()
	rec.UsedBytes, rec.MeasuredAt, rec.Parts = used, &now, parts
	s.saveStoreLocked(rec)
	s.storeMu.Unlock()
}

func (s *Store) storeRecordLocked() storeRecord {
	if s.storeRec == nil {
		rec := storeRecord{UsedBytes: -1}
		if b, err := os.ReadFile(s.config.StoreFile); err == nil {
			_ = json.Unmarshal(b, &rec)
		}
		s.storeRec = &rec
	}
	return *s.storeRec
}

func (s *Store) saveStoreLocked(rec storeRecord) {
	s.storeRec = &rec
	if s.config.StoreFile == "" {
		return
	}
	b, err := json.Marshal(rec)
	if err == nil {
		if err = os.MkdirAll(filepath.Dir(s.config.StoreFile), 0o750); err == nil {
			err = os.WriteFile(s.config.StoreFile, b, 0o640)
		}
	}
	if err != nil {
		s.config.Log.Warn("the Nix store's record was not saved", "error", err)
	}
}

// NixStore reports the store's use of its disk.
func (s *Store) NixStore(context.Context) NixStore {
	s.storeMu.Lock()
	rec := s.storeRecordLocked()
	s.storeMu.Unlock()
	out := NixStore{
		UsedBytes: rec.UsedBytes, MeasuredAt: rec.MeasuredAt, CollectedAt: rec.CollectedAt, FreedBytes: rec.FreedBytes,
		Collecting: s.config.Gate.busy(), Bases: s.Bases(),
	}
	if s.config.StoreDir == "" {
		return out
	}
	if total, free, err := s.config.Statfs(s.storeMount()); err == nil {
		out.TotalBytes, out.FreeBytes = int64(total), int64(free)
	}
	out.OwnPartition = !sameFilesystem(s.storeMount(), s.dataDir())
	if !out.OwnPartition && len(rec.Parts) > 0 {
		out.Parts = slices.Clone(rec.Parts)
	}
	return out
}

// storeMount is a folder on the store's file system: the store, or the
// folder it is in until nix has made it (a host that built nothing yet).
func (s *Store) storeMount() string {
	if _, err := os.Stat(s.config.StoreDir); err != nil {
		return filepath.Dir(s.config.StoreDir)
	}
	return s.config.StoreDir
}

// WatchStore looks at the store's disk until ctx ends: it collects when
// less than storeFloor is free, and keeps the store's size current.
func (s *Store) WatchStore(ctx context.Context) {
	if s.config.StoreDir == "" {
		return
	}
	t := time.NewTimer(storeSettle)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if _, free, err := s.config.Statfs(s.storeMount()); err == nil && free < storeFloor {
			s.config.Log.Info("the Nix store's disk is low; collecting", "free_bytes", free)
			s.DropBases()
			s.CollectSoon()
		} else {
			s.MeasureStore(ctx)
		}
		t.Reset(storeEvery)
	}
}

// diskRoom is the size of the file system at path and what is free on it.
func diskRoom(path string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), nil
}

func sameFilesystem(a, b string) bool {
	var sa, sb syscall.Stat_t
	if syscall.Stat(a, &sa) != nil || syscall.Stat(b, &sb) != nil {
		return true
	}
	return uint64(sa.Dev) == uint64(sb.Dev)
}

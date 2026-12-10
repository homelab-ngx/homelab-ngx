package memprofile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/store"
)

var (
	// ErrInvalid is a setting the host cannot take.
	ErrInvalid = errors.New("invalid setting")
	// ErrManaged: the host is not on the image, so the daemon writes nothing.
	ErrManaged = errors.New("this host's memory settings come from its NixOS configuration")
)

const (
	section = "memory"
	// checkEvery is how often the back-off reads the pressure; sweepEvery
	// works out the spare RAM again and re-applies the profile, which
	// catches a pool mounted since.
	checkEvery = 10 * time.Second
	sweepEvery = 5 * time.Minute
	// calmFor is how long memory has to be fine before the back-off ends.
	calmFor = 5 * time.Minute
	// preloadDelay leaves a boot or a stack's start time to settle first.
	preloadDelay = 45 * time.Second
)

// Options are what the service works with besides the files.
type Options struct {
	Runner cmdrunner.Runner
	// History gives the working set; without it the working set is
	// estimated from now.
	History History
	// ShrinkBtree makes one pass of the bcachefs btree caches' shrinker.
	ShrinkBtree func() error
	// OnJournald is told when the stacks' journald drop-in
	// (StackJournald) changes, and once at the start.
	OnJournald func(ctx context.Context)
}

// Service keeps the memory profile applied and backs off under pressure.
type Service struct {
	paths Paths
	st    *store.Store
	image bool
	opt   Options
	log   *slog.Logger
	now   func() time.Time
	ops   zramOps
	write func(path, value string) error

	mu       sync.Mutex
	loaded   bool
	settings MemoryProfileSettings
	boot     *bootState
	sd       *systemd
	spare    MemorySpare
	report   []MemoryTunable
	// The back-off: whether it is on, since when memory has been fine, and
	// whether this episode shrank the btree cache.
	backedOff bool
	calmSince time.Time
	shrunk    bool
	// The preload: when the next is due (zero: none), whether one runs,
	// how to stop it, and what the last did.
	preloadDue  time.Time
	preloading  bool
	stopPreload *atomic.Bool
	preloaded   *preloadResult
	scopes      map[string]bool
	// builds is how many Nix builds borrow the build tmpfs now.
	builds int
	mounts mountOps
}

// New builds the service. image is whether the host runs the image; on any
// other host nothing is written.
func New(p Paths, st *store.Store, image bool, opt Options, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{
		paths: p, st: st, image: image, opt: opt, log: log, now: time.Now, write: writeFile,
		settings: MemoryProfileSettings{Profile: Balanced},
		boot:     loadBoot(p.Boot),
		sd:       &systemd{r: opt.Runner, applied: map[string]string{}, missing: map[string]bool{}},
		mounts:   osMountOps(),
	}
	s.ops = zramOps{
		load: func(ctx context.Context) error {
			_, err := opt.Runner.Run(ctx, cmdrunner.Cmd{Module: module, Name: "modprobe", Args: []string{"zram"}})
			return err
		},
		mkswap: func(ctx context.Context, dev string) error {
			_, err := opt.Runner.Run(ctx, cmdrunner.Cmd{Module: module, Name: "mkswap", Args: []string{dev}})
			return err
		},
		swapon: osSwapon, swapoff: osSwapoff,
	}
	return s
}

// Run applies the saved profile, then watches the pressure every 10 s and
// re-applies the profile every 5 minutes, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	if err := s.load(ctx); err != nil {
		s.log.Warn("memory profile unreadable, using balanced", "error", err)
	}
	s.refreshSpareLocked(ctx)
	s.applyLocked(ctx)
	s.clearBuildsLocked()
	s.scopes = s.stackScopes()
	if s.settings.Profile == Generous {
		s.preloadDue = s.now().Add(preloadDelay)
	}
	s.mu.Unlock()
	if s.opt.OnJournald != nil {
		s.opt.OnJournald(ctx)
	}

	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	n := 0
	for {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			s.haltPreloadLocked()
			s.mu.Unlock()
			return
		case <-tick.C:
		}
		n++
		s.mu.Lock()
		changed := s.checkPressureLocked()
		if n%int(sweepEvery/checkEvery) == 0 {
			s.refreshSpareLocked(ctx)
			changed = true
		}
		if changed {
			s.applyLocked(ctx)
		}
		s.watchStacksLocked()
		s.maybePreloadLocked(ctx)
		s.mu.Unlock()
	}
}

// load reads the saved settings once.
func (s *Service) load(ctx context.Context) error {
	if s.loaded || s.st == nil {
		return nil
	}
	rs, err := s.st.Queries().ListHostSettings(ctx)
	if err != nil {
		return err
	}
	s.loaded = true
	for _, r := range rs {
		if r.Section != section {
			continue
		}
		var v MemoryProfileSettings
		if err := json.Unmarshal([]byte(r.Value), &v); err != nil {
			return err
		}
		if v.Profile.valid() {
			s.settings = v
		}
	}
	return nil
}

func (s *Service) refreshSpareLocked(ctx context.Context) {
	s.spare = spareOf(ctx, s.opt.History, readMeminfo(s.paths.Proc))
}

// applyLocked writes the profile on an image host. zram goes first: zswap
// and the swappiness follow from it.
func (s *Service) applyLocked(ctx context.Context) {
	if !s.image {
		return
	}
	prof := s.settings.Profile
	m := readMeminfo(s.paths.Proc)
	if m.Total == 0 {
		return
	}
	if s.spare.Total == 0 {
		s.refreshSpareLocked(ctx)
	}
	report := []MemoryTunable{s.paths.ensureZram(ctx, s.ops, s.boot, prof.tuned(), m.Total)}
	zramOn := swapsHas(s.paths.Proc, zramDev)

	groups := s.paths.filePlan(prof, m.Total, zramOn, s.boot)
	paths := append(s.paths.sysctlPaths(), s.paths.zswapEnabled())
	for _, g := range groups {
		for _, k := range g.knobs {
			paths = append(paths, k.path)
		}
	}
	s.boot.recordFiles(paths)
	report = append(report, applyFiles(s.boot, s.write, groups)...)

	oomd, _ := s.sd.ensureOomd(ctx, s.boot, prof.tuned())
	units, _ := s.sd.applyUnits(ctx, s.boot, unitPlan(prof, s.spare, s.backedOff))
	report = append(report, units...)
	report = append(report, oomd, s.sd.ensureJournald(ctx, s.paths.Journald, prof))
	s.boot.save(s.paths.Boot)

	for _, t := range report {
		if t.State == MemRefused {
			s.log.Warn("memory tunable refused", "tunable", t.Name, "value", t.Value, "detail", t.Detail)
		}
	}
	s.report = report
}

// checkPressureLocked moves the back-off on or off and reports whether it
// moved. Memory is short when some task stalled on memory 5% of the last
// minute, MemAvailable is under 1.5 GiB or 15% of RAM, or zram is 60%
// full. The back-off ends once memory has been fine (under 1% stall over 5
// minutes, a quarter of RAM available) for 5 minutes.
func (s *Service) checkPressureLocked() bool {
	if !s.image || !s.settings.Profile.tuned() {
		changed := s.backedOff
		s.backedOff, s.calmSince = false, time.Time{}
		return changed
	}
	m := readMeminfo(s.paths.Proc)
	if m.Total == 0 {
		return false
	}
	p, _ := readPSI(filepath.Join(s.paths.Proc, "pressure", "memory"))
	short := p.avg60 >= 5 || m.Available < max(gib*3/2, m.Total*15/100) || zramFull(s.paths.zramStatus())
	now := s.now()
	switch {
	case short:
		s.calmSince = time.Time{}
		if s.backedOff {
			return false
		}
		s.backedOff, s.shrunk = true, false
		s.log.Info("memory short, backing off", "psi_avg60", p.avg60, "available", m.Available)
		s.haltPreloadLocked()
		if s.opt.ShrinkBtree != nil && btreeCacheLive(s.paths.Bcachefs) > m.Total/10 {
			s.shrunk = true
			if err := s.opt.ShrinkBtree(); err != nil {
				s.log.Warn("shrink the bcachefs btree cache", "error", err)
			}
		}
		return true
	case !s.backedOff:
		return false
	case p.avg300 < 1 && m.Available >= m.Total/4:
		if s.calmSince.IsZero() {
			s.calmSince = now
			return false
		}
		if now.Sub(s.calmSince) < calmFor {
			return false
		}
		s.backedOff, s.calmSince = false, time.Time{}
		s.log.Info("memory fine again, back-off ends")
		return true
	default:
		s.calmSince = time.Time{}
		return false
	}
}

// stackScopes are the stacks' cgroups now.
func (s *Service) stackScopes() map[string]bool {
	out := map[string]bool{}
	es, _ := os.ReadDir(filepath.Join(s.paths.Cgroup, machineSlice))
	for _, e := range es {
		if e.IsDir() && strings.HasSuffix(e.Name(), ".scope") {
			out[e.Name()] = true
		}
	}
	return out
}

// watchStacksLocked schedules a preload when a stack has started.
func (s *Service) watchStacksLocked() {
	now := s.stackScopes()
	for n := range now {
		if !s.scopes[n] && s.settings.Profile == Generous {
			s.preloadDue = s.now().Add(preloadDelay)
		}
	}
	s.scopes = now
}

// maybePreloadLocked starts the preload that is due, unless memory is
// short (it waits) or one runs (it waits for that).
func (s *Service) maybePreloadLocked(ctx context.Context) {
	if !s.image || s.settings.Profile != Generous || s.preloadDue.IsZero() || s.now().Before(s.preloadDue) || s.backedOff || s.preloading {
		return
	}
	s.preloadDue = time.Time{}
	budget := s.spare.Spare / 2
	if budget <= 0 {
		return
	}
	stop := &atomic.Bool{}
	s.preloading, s.stopPreload = true, stop
	go func() {
		r := warm(ctx, s.paths.preloadTargets(), budget, stop)
		s.mu.Lock()
		s.preloading, s.preloaded = false, &r
		s.mu.Unlock()
		s.log.Info("page cache warmed", "files", r.files, "bytes", r.bytes, "stopped", r.stopped)
	}()
}

func (s *Service) haltPreloadLocked() {
	if s.stopPreload != nil {
		s.stopPreload.Store(true)
	}
}

// preloadTunable reports the preload.
func (s *Service) preloadTunable() MemoryTunable {
	t := MemoryTunable{Name: "preload", State: MemBoot}
	if s.settings.Profile != Generous {
		return t
	}
	t.State = MemSet
	switch {
	case s.spare.Spare <= 0:
		t.State, t.Detail = MemSkipped, "no spare RAM"
	case s.backedOff:
		t.State = MemBackedOff
	}
	if s.preloaded != nil {
		t.Value = human(s.preloaded.bytes)
	}
	return t
}

// Status is the profile, what it did, and the memory figures behind it.
func (s *Service) Status(ctx context.Context) (MemoryProfileStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(ctx); err != nil {
		return MemoryProfileStatus{}, err
	}
	m := readMeminfo(s.paths.Proc)
	if s.spare.Total == 0 {
		s.refreshSpareLocked(ctx)
	}
	st := MemoryProfileStatus{
		MemoryProfileSettings: s.settings, ReadOnly: !s.image, Spare: s.spare, Available: m.Available,
		Zram: s.paths.zramStatus(), Swap: MemorySwap{Total: m.SwapTotal, Used: max(0, m.SwapTotal-m.SwapFree)},
		Pressure: PressureNone, Tunables: []MemoryTunable{},
	}
	if s.backedOff {
		st.Pressure = PressureBackedOff
	}
	if s.image && s.report != nil {
		st.Tunables = append(append(append(st.Tunables, s.report...), s.preloadTunable()), s.scratchTunables()...)
	}
	return st, nil
}

// Profile is the profile in force; Minimal on a host the daemon does not
// tune.
func (s *Service) Profile() MemoryProfile {
	if !s.image {
		return Minimal
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.Profile
}

// Spare is the last spare RAM figure, worked out at most 5 minutes ago.
func (s *Service) Spare() MemorySpare {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spare
}

// BackedOff reports whether memory is short now: work that would take
// spare RAM should wait or go to disk.
func (s *Service) BackedOff() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backedOff
}

// StackJournald is the journald drop-in every stack reads: the profile's
// sync interval.
func (s *Service) StackJournald() string { return JournaldConf(s.Profile()) }

// Set saves and applies a profile.
func (s *Service) Set(ctx context.Context, in MemoryProfileSettings) (MemoryProfileStatus, error) {
	if !s.image {
		return MemoryProfileStatus{}, ErrManaged
	}
	if !in.Profile.valid() {
		return MemoryProfileStatus{}, fmt.Errorf("%w: profile: off, balanced or generous", ErrInvalid)
	}
	v, err := json.Marshal(in)
	if err != nil {
		return MemoryProfileStatus{}, err
	}
	s.mu.Lock()
	err = s.st.Queries().UpsertHostSetting(ctx, store.UpsertHostSettingParams{
		Section: section, Value: string(v), UpdatedAt: s.now().UnixMilli(),
	})
	journalChanged := false
	if err == nil {
		prev := s.settings.Profile
		s.loaded, s.settings = true, in
		journalChanged = JournaldConf(prev) != JournaldConf(in.Profile)
		if in.Profile != Generous {
			s.haltPreloadLocked()
			s.preloadDue = time.Time{}
		} else if prev != Generous {
			s.preloadDue = s.now().Add(preloadDelay)
		}
		s.checkPressureLocked()
		s.applyLocked(ctx)
	}
	s.mu.Unlock()
	if err != nil {
		return MemoryProfileStatus{}, err
	}
	if journalChanged && s.opt.OnJournald != nil {
		s.opt.OnJournald(ctx)
	}
	return s.Status(ctx)
}

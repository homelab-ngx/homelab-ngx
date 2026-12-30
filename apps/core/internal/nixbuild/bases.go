package nixbuild

// Prepared bases. When a channel that stacks follow moves to a new commit,
// the stacks' next updates all download the same NixOS base, most of a
// stack's system, and the build tools their own small builds need. The
// daemon builds that base ahead, in the background, after the update check
// that saw the channel move, and keeps it in the store with gc roots: the
// system and the build tools it used. The commit's nixpkgs source is kept
// as for a stack's build (stacks/nixroots.go). An update then downloads only the
// stack's own packages. Nothing moves a stack by itself; a quiet update
// waits until the base is built.
//
// The base is the NixOS system of stack-base.nix alone at the commit, with
// the host's time zone: what every stack's system shares. A stack's module
// and the part the daemon writes for it (ids, ports, GPU) are its own.
//
// A base is kept while a stack that follows its channel has the commit to
// update to and does not run it yet. Under the store's floor every base
// goes before the collection; a base build starts only with baseRoom more
// than the floor free.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/iets"
)

const (
	// baseRoom is what a base build needs free above storeFloor: a new
	// commit's base system, its build tools and the source.
	baseRoom = 4 << 30
	// basePrefix names a base's directory of roots in StoreConfig.BasesDir.
	basePrefix = "base-"
)

// StackBaseState is how far a channel's base is.
type StackBaseState string

// Values of StackBaseState.
const (
	BaseQueued   StackBaseState = "queued"
	BaseBuilding StackBaseState = "building"
	BaseReady    StackBaseState = "ready"
	BaseFailed   StackBaseState = "failed"
	BaseLowDisk  StackBaseState = "low_disk"
)

// StackBase is the stack base prepared for a channel's newest commit.
type StackBase struct {
	Channel string         `json:"channel" doc:"The nixpkgs channel the stacks follow."`
	Rev     string         `json:"rev" doc:"The channel's commit the base is for."`
	State   StackBaseState `json:"state" enum:"queued,building,ready,failed,low_disk" doc:"queued and building: on its way; a quiet update of a stack on the channel waits for it. ready: kept in the store until every stack on the channel runs the commit. failed: the build failed (see error); the next update check tries again. low_disk: not built, the store's disk had too little free; the next update check tries again."`
	At      *time.Time     `json:"at,omitempty" doc:"When it reached its state."`
	Error   string         `json:"error,omitempty" doc:"Why the build failed."`
}

// BasePair is a base wanted: a channel and its commit.
type BasePair struct{ Channel, Rev string }

// PrepareBases drops unused roots and queues missing bases. Only one
// worker builds them, even if another check runs during a build.
func (s *Store) PrepareBases(ctx context.Context, bases []BasePair) {
	if s.config.BasesDir == "" {
		return
	}
	s.SweepBases(bases)

	s.basesMu.Lock()
	for _, b := range bases {
		if rec, ok := s.bases[b.Rev]; ok && rec.State != BaseFailed && rec.State != BaseLowDisk && (rec.State != BaseReady || s.hasBaseRoots(b.Rev)) {
			continue
		}
		s.bases[b.Rev] = StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseQueued, At: s.timestamp()}
	}
	s.basesMu.Unlock()
	go s.runBases(ctx)
}

// runBases builds the queued bases one at a time. Asked while a run is on, it leaves the queue to that run.
func (s *Store) runBases(ctx context.Context) {
	s.basesMu.Lock()
	if s.basesRunning {
		s.basesMu.Unlock()
		return
	}
	s.basesRunning = true
	s.basesMu.Unlock()
	for {
		for ctx.Err() == nil {
			b, ok := s.nextQueued()
			if !ok {
				break
			}
			s.prepareBase(ctx, b)
		}
		s.basesMu.Lock()
		more := false
		for rev, rec := range s.bases {
			switch {
			case rec.State == BaseQueued && ctx.Err() == nil:
				more = true // queued during the last build
			case rec.State == BaseQueued || rec.State == BaseBuilding:
				// Stopped: a quiet update never waits on a run that ended.
				delete(s.bases, rev)
			}
		}
		if !more {
			s.basesRunning = false
			s.basesMu.Unlock()
			return
		}
		s.basesMu.Unlock()
	}
}

func (s *Store) nextQueued() (BasePair, bool) {
	s.basesMu.Lock()
	defer s.basesMu.Unlock()
	var revs []string
	for rev, rec := range s.bases {
		if rec.State == BaseQueued {
			revs = append(revs, rev)
		}
	}
	if len(revs) == 0 {
		return BasePair{}, false
	}
	slices.Sort(revs)
	rec := s.bases[revs[0]]
	return BasePair{Channel: rec.Channel, Rev: rec.Rev}, true
}

// prepareBase builds b's base and roots it, unless the disk is too low.
func (s *Store) prepareBase(ctx context.Context, b BasePair) {
	if _, free, err := s.config.Statfs(s.storeMount()); err == nil && free < storeFloor+baseRoom {
		s.config.Log.Info("stack base not built: the store's disk is low", "channel", b.Channel, "rev", short(b.Rev), "free_bytes", free)
		s.setBase(StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseLowDisk, At: s.timestamp()})
		return
	}
	s.setBase(StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseBuilding, At: s.timestamp()})
	start := s.config.Now()
	// The build roots its system itself (BuildBase), so a collection
	// the disk needs does not wait for it; one between the build and the
	// roots of its tools would delete them.
	paths, err := s.config.BuildBase(ctx, b.Rev)
	if err == nil {
		release := s.config.Gate.Hold()
		err = s.writeBaseRoots(b.Rev, paths)
		// The source stays while a stack builds with it (stacks/nixroots.go).
		s.config.RootNixpkgs(ctx, b.Rev)
		release()
	}
	s.dropBuildLink()
	if err != nil {
		s.config.Log.Warn("stack base not built", "channel", b.Channel, "rev", short(b.Rev), "error", err)
		s.setBase(StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseFailed, At: s.timestamp(), Error: err.Error()})
		return
	}
	s.config.Log.Info("stack base built", "channel", b.Channel, "rev", short(b.Rev), "paths", len(paths), "took", s.config.Now().Sub(start).Round(time.Second))
	if !s.setBase(StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseReady, At: s.timestamp()}) {
		// Swept while it was built: no stack wants it now.
		_ = os.RemoveAll(filepath.Join(s.config.BasesDir, basePrefix+b.Rev))
	}
}

// setBase records rec, unless its base stopped being wanted meanwhile, and
// reports whether it did.
func (s *Store) setBase(rec StackBase) bool {
	s.basesMu.Lock()
	_, ok := s.bases[rec.Rev]
	if ok {
		s.bases[rec.Rev] = rec
	}
	s.basesMu.Unlock()
	s.saveBases()
	return ok
}

// hasBaseRoots reports whether rev's base roots are in place.
func (s *Store) hasBaseRoots(rev string) bool {
	_, err := os.Stat(filepath.Join(s.config.BasesDir, basePrefix+rev))
	return err == nil
}

// baseLink is where BuildBase's build links the base system, a gc root
// until its roots are written.
func (s *Store) baseLink() string { return filepath.Join(s.config.BuildsDir, ".base", "result") }

func (s *Store) dropBuildLink() {
	if s.config.BuildsDir != "" {
		_ = os.Remove(s.baseLink())
	}
}

// writeBaseRoots replaces rev's base roots with one link per path.
func (s *Store) writeBaseRoots(rev string, paths []string) error {
	dir := filepath.Join(s.config.BasesDir, basePrefix+rev)
	tmp := dir + ".new"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	for _, p := range paths {
		if err := os.Symlink(p, filepath.Join(tmp, filepath.Base(p))); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}

// SweepBases drops the roots and records of the bases not wanted.
func (s *Store) SweepBases(bases []BasePair) {
	if s.config.BasesDir == "" {
		return
	}
	keep := map[string]bool{}
	for _, b := range bases {
		// A build writes its roots beside them and swaps them in.
		keep[basePrefix+b.Rev], keep[basePrefix+b.Rev+".new"] = true, true
	}
	entries, _ := os.ReadDir(s.config.BasesDir)
	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.config.BasesDir, e.Name())); err != nil {
			s.config.Log.Warn("stack base root not removed", "root", e.Name(), "error", err)
		} else {
			s.config.Log.Info("stack base no longer kept", "rev", short(strings.TrimPrefix(e.Name(), basePrefix)))
		}
	}
	s.basesMu.Lock()
	s.loadBasesLocked()
	for rev := range s.bases {
		if !keep[basePrefix+rev] {
			delete(s.bases, rev)
		}
	}
	s.basesMu.Unlock()
	s.saveBases()
}

// DropBases gives up every base's roots, for a disk under the floor. Their
// records say low_disk; the next check builds them again with room.
func (s *Store) DropBases() {
	if s.config.BasesDir == "" {
		return
	}
	entries, _ := os.ReadDir(s.config.BasesDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), basePrefix) {
			_ = os.RemoveAll(filepath.Join(s.config.BasesDir, e.Name()))
		}
	}
	s.basesMu.Lock()
	s.loadBasesLocked()
	for rev, rec := range s.bases {
		if rec.State == BaseReady {
			rec.State, rec.At = BaseLowDisk, s.timestamp()
			s.bases[rev] = rec
		}
	}
	s.basesMu.Unlock()
	s.saveBases()
}

// BaseWaiting reports whether the base for nixpkgs commit rev is queued or
// building: a quiet update to it waits.
func (s *Store) BaseWaiting(rev string) bool {
	s.basesMu.Lock()
	defer s.basesMu.Unlock()
	rec, ok := s.bases[rev]
	return ok && (rec.State == BaseQueued || rec.State == BaseBuilding)
}

// Bases lists the prepared bases by channel.
func (s *Store) Bases() []StackBase {
	s.basesMu.Lock()
	s.loadBasesLocked()
	out := make([]StackBase, 0, len(s.bases))
	for _, rec := range s.bases {
		out = append(out, rec)
	}
	s.basesMu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Channel != out[j].Channel {
			return out[i].Channel < out[j].Channel
		}
		return out[i].Rev < out[j].Rev
	})
	return out
}

// loadBasesLocked reads the records the store record keeps, once. A base
// that was on its way when the daemon stopped is queued again by the next
// check. basesMu is held.
func (s *Store) loadBasesLocked() {
	if s.bases != nil {
		return
	}
	s.bases = map[string]StackBase{}
	s.storeMu.Lock()
	rec := s.storeRecordLocked()
	s.storeMu.Unlock()
	for _, b := range rec.Bases {
		if b.State == BaseReady || b.State == BaseFailed || b.State == BaseLowDisk {
			s.bases[b.Rev] = b
		}
	}
}

// saveBases keeps the settled records in the store record.
// basesMu is held through the write, so saves land in order.
func (s *Store) saveBases() {
	s.basesMu.Lock()
	defer s.basesMu.Unlock()
	var settled []StackBase
	for _, rec := range s.bases {
		if rec.State != BaseQueued && rec.State != BaseBuilding {
			settled = append(settled, rec)
		}
	}
	sort.Slice(settled, func(i, j int) bool { return settled[i].Rev < settled[j].Rev })
	s.storeMu.Lock()
	rec := s.storeRecordLocked()
	rec.Bases = settled
	s.saveStoreLocked(rec)
	s.storeMu.Unlock()
}

func (s *Store) timestamp() *time.Time {
	t := s.config.Now()
	return &t
}

// BuildBase builds the base at nixpkgs commit rev and returns the paths
// to keep: the system and the build inputs its derivation used that are in
// the store, the tools a stack's own small builds use too.
func (s *Store) BuildBase(ctx context.Context, rev string) ([]string, error) {
	if s.config.BuildsDir == "" {
		return nil, errors.New("no directory for stack builds is configured")
	}
	flake, err := BaseFlake(rev, s.config.TimeZone())
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(s.config.BuildsDir, ".base")
	env := s.config.Env()
	files := map[string]string{"flake.nix": flake, BaseModuleFile: BaseModule}
	if err := WriteLockedFlake(ctx, s.config.Runner, dir, files, env); err != nil {
		return nil, err
	}
	client := iets.Client{Runner: s.config.Runner, Env: env}
	buildCtx, cancel := context.WithTimeout(ctx, Timeout)
	system, err := client.Build(buildCtx, iets.Build{Target: "path:" + dir + "#" + BaseSystem, OutLink: s.baseLink()})
	cancel()
	if errors.Is(err, iets.ErrBuildPath) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("building: %w", err)
	}
	keep := []string{system}
	drv, err := client.Deriver(ctx, system)
	if err != nil || !strings.HasSuffix(drv, ".drv") {
		s.config.Log.Warn("stack base's build tools not kept", "rev", short(rev), "error", err)
		return keep, nil
	}
	reqs, err := client.Requisites(ctx, drv)
	if err != nil {
		s.config.Log.Warn("stack base's build tools not kept", "rev", short(rev), "error", err)
		return keep, nil
	}
	for _, p := range reqs {
		p = strings.TrimSpace(p)
		if !strings.HasPrefix(p, "/nix/store/") || strings.HasSuffix(p, ".drv") || p == system {
			continue
		}
		keep = append(keep, p)
	}
	return keep, nil
}

// BasesRunning reports whether a worker is preparing bases.
func (s *Store) BasesRunning() bool {
	s.basesMu.Lock()
	defer s.basesMu.Unlock()
	return s.basesRunning
}

func short(rev string) string { return rev[:min(12, len(rev))] }

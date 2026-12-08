package stacks

// Prepared bases. When a channel that stacks follow moves to a new commit,
// the stacks' next updates all download the same NixOS base, most of a
// stack's system, and the build tools their own small builds need. The
// daemon builds that base ahead, in the background, after the update check
// that saw the channel move, and keeps it in the store with gc roots: the
// system and the build tools it used. The commit's nixpkgs source is kept
// as for a stack's build (nixroots.go). An update then downloads only the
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

	"homelab-ngx.com/core/internal/cmdrunner"
)

const (
	// baseRoom is what a base build needs free above storeFloor: a new
	// commit's base system, its build tools and the source.
	baseRoom = 4 << 30
	// baseHostName is the base system's hostname; a stack's is its name.
	baseHostName = "homelab-base"
	// BaseSystem is the system the base flake builds.
	BaseSystem = "nixosConfigurations.base.config.system.build.toplevel"
	// basePrefix names a base's directory of roots in Host.BasesDir.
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

// basePair is a base wanted: a channel and its commit.
type basePair struct{ Channel, Rev string }

// wantedBases are the bases the stacks want now, sorted: one for each
// channel commit a stack following it is to be built with and does not run
// yet.
func (s *Service) wantedBases(ctx context.Context) ([]basePair, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	var bases []basePair
	for _, r := range rows {
		g, err := s.generation(ctx, r)
		if err != nil || !commitRE.MatchString(r.NixpkgsRev) {
			continue
		}
		m, ok, err := s.approvedManifest(r)
		if err != nil || !ok {
			continue
		}
		spec := nixpkgsSpec(r, m)
		if !channelRE.MatchString(spec) || (g != nil && g.NixpkgsRev == r.NixpkgsRev) {
			continue
		}
		bases = append(bases, basePair{Channel: spec, Rev: r.NixpkgsRev})
	}
	sort.Slice(bases, func(i, j int) bool {
		if bases[i].Channel != bases[j].Channel {
			return bases[i].Channel < bases[j].Channel
		}
		return bases[i].Rev < bases[j].Rev
	})
	bases = slices.Compact(bases)
	// Two channels at one commit (a release as it branches off) share it.
	var out []basePair
	for _, b := range bases {
		if !slices.ContainsFunc(out, func(o basePair) bool { return o.Rev == b.Rev }) {
			out = append(out, b)
		}
	}
	return out, nil
}

// queueBases sweeps the roots no stack wants any more and queues the bases
// not built yet, which runBases then builds. It returns whether one is
// queued.
func (s *Service) queueBases(ctx context.Context) bool {
	if s.host.BasesDir == "" {
		return false
	}
	bases, err := s.wantedBases(ctx)
	if err != nil {
		s.log.Warn("stack bases not looked at", "error", err)
		return false
	}
	s.sweepBases(bases)
	queued := false
	s.basesMu.Lock()
	for _, b := range bases {
		if rec, ok := s.bases[b.Rev]; ok && rec.State != BaseFailed && rec.State != BaseLowDisk && (rec.State != BaseReady || s.hasBaseRoots(b.Rev)) {
			continue
		}
		s.bases[b.Rev] = StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseQueued, At: s.nowPtr()}
		queued = true
	}
	s.basesMu.Unlock()
	return queued
}

// prepareBasesSoon queues the bases the stacks want and builds them in the
// background.
func (s *Service) prepareBasesSoon(ctx context.Context) {
	if s.host.BasesDir == "" {
		return
	}
	s.mu.Lock()
	bg := s.ctx
	s.mu.Unlock()
	// Before the stacks start (StartWanted) there is no background context
	// yet: the next check queues them.
	if bg == nil {
		return
	}
	s.queueBases(ctx)
	go s.runBases(bg)
}

// runBases builds the queued bases one at a time. Asked while a run is on, it leaves the queue to that run.
func (s *Service) runBases(ctx context.Context) {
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

func (s *Service) nextQueued() (basePair, bool) {
	s.basesMu.Lock()
	defer s.basesMu.Unlock()
	var revs []string
	for rev, rec := range s.bases {
		if rec.State == BaseQueued {
			revs = append(revs, rev)
		}
	}
	if len(revs) == 0 {
		return basePair{}, false
	}
	slices.Sort(revs)
	rec := s.bases[revs[0]]
	return basePair{Channel: rec.Channel, Rev: rec.Rev}, true
}

// prepareBase builds b's base and roots it, unless the disk is too low.
func (s *Service) prepareBase(ctx context.Context, b basePair) {
	if _, free, err := s.statfs(s.storeMount()); err == nil && free < storeFloor+baseRoom {
		s.log.Info("stack base not built: the store's disk is low", "channel", b.Channel, "rev", short(b.Rev), "free_bytes", free)
		s.setBase(StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseLowDisk, At: s.nowPtr()})
		return
	}
	s.setBase(StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseBuilding, At: s.nowPtr()})
	start := s.now()
	// The build roots its system itself (nixBuildBase), so a collection
	// the disk needs does not wait for it; one between the build and the
	// roots of its tools would delete them.
	paths, err := s.buildBase(ctx, b.Rev)
	if err == nil {
		release := s.gate.hold()
		err = s.writeBaseRoots(b.Rev, paths)
		// The source stays while a stack builds with it (nixroots.go).
		s.rootNixpkgs(ctx, b.Rev)
		release()
	}
	s.dropBuildLink()
	if err != nil {
		s.log.Warn("stack base not built", "channel", b.Channel, "rev", short(b.Rev), "error", err)
		s.setBase(StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseFailed, At: s.nowPtr(), Error: err.Error()})
		return
	}
	s.log.Info("stack base built", "channel", b.Channel, "rev", short(b.Rev), "paths", len(paths), "took", s.now().Sub(start).Round(time.Second))
	if !s.setBase(StackBase{Channel: b.Channel, Rev: b.Rev, State: BaseReady, At: s.nowPtr()}) {
		// Swept while it was built: no stack wants it now.
		_ = os.RemoveAll(filepath.Join(s.host.BasesDir, basePrefix+b.Rev))
	}
}

// setBase records rec, unless its base stopped being wanted meanwhile, and
// reports whether it did.
func (s *Service) setBase(rec StackBase) bool {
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
func (s *Service) hasBaseRoots(rev string) bool {
	_, err := os.Stat(filepath.Join(s.host.BasesDir, basePrefix+rev))
	return err == nil
}

// baseLink is where nixBuildBase's build links the base system, a gc root
// until its roots are written.
func (s *Service) baseLink() string { return filepath.Join(s.host.BuildsDir, ".base", "result") }

func (s *Service) dropBuildLink() {
	if s.host.BuildsDir != "" {
		_ = os.Remove(s.baseLink())
	}
}

// writeBaseRoots replaces rev's base roots with one link per path.
func (s *Service) writeBaseRoots(rev string, paths []string) error {
	dir := filepath.Join(s.host.BasesDir, basePrefix+rev)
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

// sweepBases drops the roots and records of the bases not wanted.
func (s *Service) sweepBases(bases []basePair) {
	keep := map[string]bool{}
	for _, b := range bases {
		// A build writes its roots beside them and swaps them in.
		keep[basePrefix+b.Rev], keep[basePrefix+b.Rev+".new"] = true, true
	}
	entries, _ := os.ReadDir(s.host.BasesDir)
	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.host.BasesDir, e.Name())); err != nil {
			s.log.Warn("stack base root not removed", "root", e.Name(), "error", err)
		} else {
			s.log.Info("stack base no longer kept", "rev", short(strings.TrimPrefix(e.Name(), basePrefix)))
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

// sweepBasesNow drops what no stack wants any more: after a stack moved
// to its commit, before the collection.
func (s *Service) sweepBasesNow(ctx context.Context) {
	if s.host.BasesDir == "" {
		return
	}
	bases, err := s.wantedBases(ctx)
	if err != nil {
		return
	}
	s.sweepBases(bases)
}

// dropBases gives up every base's roots, for a disk under the floor. Their
// records say low_disk; the next check builds them again with room.
func (s *Service) dropBases() {
	if s.host.BasesDir == "" {
		return
	}
	entries, _ := os.ReadDir(s.host.BasesDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), basePrefix) {
			_ = os.RemoveAll(filepath.Join(s.host.BasesDir, e.Name()))
		}
	}
	s.basesMu.Lock()
	s.loadBasesLocked()
	for rev, rec := range s.bases {
		if rec.State == BaseReady {
			rec.State, rec.At = BaseLowDisk, s.nowPtr()
			s.bases[rev] = rec
		}
	}
	s.basesMu.Unlock()
	s.saveBases()
}

// baseWaiting reports whether the base for nixpkgs commit rev is queued or
// building: a quiet update to it waits.
func (s *Service) baseWaiting(rev string) bool {
	s.basesMu.Lock()
	defer s.basesMu.Unlock()
	rec, ok := s.bases[rev]
	return ok && (rec.State == BaseQueued || rec.State == BaseBuilding)
}

// Bases lists the prepared bases by channel.
func (s *Service) Bases() []StackBase {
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
func (s *Service) loadBasesLocked() {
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
func (s *Service) saveBases() {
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

func (s *Service) nowPtr() *time.Time {
	t := s.now()
	return &t
}

// baseFlake is the flake that builds the base alone at nixpkgs commit rev.
func baseFlake(rev, timeZone string) (string, error) {
	if !commitRE.MatchString(rev) {
		return "", fmt.Errorf("%q is not a nixpkgs commit", rev)
	}
	tz := "null"
	if timeZone != "" {
		tz = nixString(timeZone)
	}
	return `# Written by the homelab daemon: the stack base alone, built ahead of the
# stacks' updates to this nixpkgs commit.
{
  inputs.nixpkgs.url = ` + nixString("github:NixOS/nixpkgs/"+rev) + `;

  outputs = { nixpkgs, ... }: {
    nixosConfigurations.base = nixpkgs.lib.nixosSystem {
      system = "x86_64-linux";
      modules = [
        ./` + BaseModuleFile + `
        ({ lib, ... }: {
          networking.hostName = ` + nixString(baseHostName) + `;
          time.timeZone = lib.mkDefault ` + tz + `;
        })
      ];
    };
  };
}
`, nil
}

// nixBuildBase builds the base at nixpkgs commit rev and returns the paths
// to keep: the system and the build inputs its derivation used that are in
// the store, the tools a stack's own small builds use too.
func (s *Service) nixBuildBase(ctx context.Context, rev string) ([]string, error) {
	if s.host.BuildsDir == "" {
		return nil, errors.New("no directory for stack builds is configured")
	}
	flake, err := baseFlake(rev, s.timeZone())
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(s.host.BuildsDir, ".base")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for name, content := range map[string]string{"flake.nix": flake, BaseModuleFile: BaseModule} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			return nil, err
		}
	}
	env := nixEnv(s.host.GitHubTokenFiles)
	run := func(timeout time.Duration, name string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		res, err := s.r.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: name, Args: args, Env: env})
		return res.Stdout, err
	}
	// The link keeps the system until its roots are written (prepareBase).
	out, err := run(buildTimeout, "nix", "--extra-experimental-features", "nix-command flakes",
		"build", "--out-link", s.baseLink(), "--print-out-paths", "--no-write-lock-file", "--", "path:"+dir+"#"+BaseSystem)
	if err != nil {
		return nil, fmt.Errorf("building: %w", err)
	}
	system, err := buildPath(out)
	if err != nil {
		return nil, err
	}
	keep := []string{system}
	drv, err := run(time.Minute, "nix-store", "--query", "--deriver", system)
	drv = strings.TrimSpace(drv)
	if err != nil || !strings.HasSuffix(drv, ".drv") {
		s.log.Warn("stack base's build tools not kept", "rev", short(rev), "error", err)
		return keep, nil
	}
	reqs, err := run(5*time.Minute, "nix-store", "--query", "--requisites", "--include-outputs", drv)
	if err != nil {
		s.log.Warn("stack base's build tools not kept", "rev", short(rev), "error", err)
		return keep, nil
	}
	for p := range strings.SplitSeq(reqs, "\n") {
		p = strings.TrimSpace(p)
		if !strings.HasPrefix(p, "/nix/store/") || strings.HasSuffix(p, ".drv") || p == system {
			continue
		}
		keep = append(keep, p)
	}
	return keep, nil
}

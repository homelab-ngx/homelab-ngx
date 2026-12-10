package memprofile

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// Scratch in RAM: what the memory profile lends to Nix builds and to the
// stacks' declared scratch folders. Both are tmpfs with a size cap, taken
// only from spare RAM, and both fall back to disk: a build when the gate
// is shut, a stack's scratch when its cap is too small.

const (
	// buildMinSpare is the spare RAM below which builds stay on disk.
	buildMinSpare = 4 * gib
	// buildStallMax is the PSI memory "some" avg60, in percent, at or
	// above which a build goes to disk.
	buildStallMax = 5
	// buildZramMax is the share of zram's mem_limit in use at or above
	// which a build goes to disk.
	buildZramMax = 0.5
	// scratchMinSpareBalanced is the spare RAM below which Balanced keeps
	// the stacks' scratch on disk.
	scratchMinSpareBalanced = 3 * gib
)

// buildCap is the build tmpfs's size: a quarter of RAM or half the spare
// RAM, whichever is less.
func buildCap(total, spare int64) int64 { return min(total/4, spare/2) }

// stackScratchCap is how much RAM one stack's scratch folders may take
// together under profile prof: Generous lends a quarter of RAM or half the
// spare RAM, Balanced an eighth or a quarter, and only with 3 GiB spare.
func stackScratchCap(prof MemoryProfile, total, spare int64) int64 {
	switch {
	case prof == Generous:
		return max(0, min(total/4, spare/2))
	case prof == Balanced && spare >= scratchMinSpareBalanced:
		return max(0, min(total/8, spare/4))
	}
	return 0
}

// buildGate reports whether memory admits a build in RAM now, or why not:
// MemAvailable at least 4 GiB and a quarter of RAM, under 5% of the last
// minute stalled on memory, and zram under half full.
func buildGate(m meminfo, p psi, z MemoryZram) (bool, string) {
	switch {
	case m.Available < max(4*gib, m.Total/4):
		return false, "available memory under " + human(max(4*gib, m.Total/4))
	case p.avg60 >= buildStallMax:
		return false, fmt.Sprintf("memory stalls at %.1f%%", p.avg60)
	case z.Active && z.MemLimit > 0 && float64(z.MemUsed) >= buildZramMax*float64(z.MemLimit):
		return false, "zram half full"
	}
	return true, ""
}

// mountOps mount and unmount the build tmpfs; tests replace them.
type mountOps struct {
	mount   func(dir string, size int64) error
	unmount func(dir string) error
	mounted func(dir string) bool
}

func osMountOps() mountOps {
	return mountOps{
		mount: func(dir string, size int64) error {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			return unix.Mount("homelab-nix-builds", dir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV,
				fmt.Sprintf("size=%d,mode=0755", size))
		},
		// Detached: a process still in it keeps it until it leaves, and
		// the next build gets a mount of its own.
		unmount: func(dir string) error {
			if err := unix.Unmount(dir, unix.MNT_DETACH); err != nil {
				return err
			}
			_ = os.Remove(dir)
			return nil
		},
		mounted: isMountPoint,
	}
}

// isMountPoint reports whether dir is the root of a mount: its device is
// not its parent's.
func isMountPoint(dir string) bool {
	var a, b unix.Stat_t
	if unix.Lstat(dir, &a) != nil || unix.Lstat(filepath.Dir(dir), &b) != nil {
		return false
	}
	return a.Mode&syscall.S_IFMT == syscall.S_IFDIR && a.Dev != b.Dev
}

// BuildScratch lends the build tmpfs to one Nix build. dir is "" when the
// build goes to Nix's own build directory on disk: not Generous, under
// 4 GiB spare, backed off, or the gate shut. Otherwise the tmpfs is
// mounted for the first build that borrows it and unmounted after the
// last; release gives it back and must be called once.
func (s *Service) BuildScratch() (dir, why string, release func()) {
	none := func() {}
	if !s.image || s.paths.Builds == "" {
		return "", "", none
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.settings.Profile != Generous:
		return "", "", none
	case s.spare.Spare < buildMinSpare:
		return "", "spare RAM under " + human(buildMinSpare), none
	case s.backedOff:
		return "", "memory backed off", none
	}
	m := readMeminfo(s.paths.Proc)
	p, _ := readPSI(filepath.Join(s.paths.Proc, "pressure", "memory"))
	if ok, why := buildGate(m, p, s.paths.zramStatus()); !ok {
		return "", why, none
	}
	dir = s.paths.Builds
	if s.builds == 0 || !s.mounts.mounted(dir) {
		size := buildCap(m.Total, s.spare.Spare) / mib * mib
		if s.builds == 0 && s.mounts.mounted(dir) {
			// Left by a daemon that stopped mid-build.
			_ = s.mounts.unmount(dir)
		}
		if err := s.mounts.mount(dir, size); err != nil {
			s.log.Warn("nix build tmpfs not mounted, building on disk", "dir", dir, "error", err)
			return "", "tmpfs not mounted", none
		}
		if !s.mounts.mounted(dir) {
			s.log.Warn("nix build tmpfs missing after mount, building on disk", "dir", dir)
			return "", "tmpfs not mounted", none
		}
	}
	s.builds++
	done := false
	return dir, "", func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if done {
			return
		}
		done = true
		if s.builds--; s.builds == 0 {
			if err := s.mounts.unmount(dir); err != nil {
				s.log.Warn("nix build tmpfs not unmounted", "dir", dir, "error", err)
			}
		}
	}
}

// clearBuildsLocked unmounts a build tmpfs a stopped daemon left behind;
// no build of this daemon can be using it yet.
func (s *Service) clearBuildsLocked() {
	if s.image && s.builds == 0 && s.paths.Builds != "" && s.mounts.mounted(s.paths.Builds) {
		if err := s.mounts.unmount(s.paths.Builds); err != nil {
			s.log.Warn("stale nix build tmpfs not unmounted", "dir", s.paths.Builds, "error", err)
		}
	}
}

// StackScratch is how much RAM one stack's scratch folders may take
// together now, bytes; 0 keeps them on disk. A stack takes it at its start.
func (s *Service) StackScratch() int64 {
	if !s.image {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.backedOff {
		return 0
	}
	return stackScratchCap(s.settings.Profile, s.spare.Total, s.spare.Spare)
}

// scratchTunables report the build and stack scratch.
func (s *Service) scratchTunables() []MemoryTunable {
	prof, spare := s.settings.Profile, s.spare
	build := MemoryTunable{Name: "build_scratch", State: MemBoot}
	if prof == Generous {
		build.State, build.Value = MemSet, human(buildCap(spare.Total, spare.Spare))
		switch {
		case spare.Spare < buildMinSpare:
			build.State, build.Value, build.Detail = MemSkipped, "", "spare RAM under "+human(buildMinSpare)
		case s.backedOff:
			build.State = MemBackedOff
		}
	}
	stack := MemoryTunable{Name: "stack_scratch", State: MemBoot}
	if prof.tuned() {
		stack.State, stack.Value = MemSet, human(stackScratchCap(prof, spare.Total, spare.Spare))
		switch {
		case stackScratchCap(prof, spare.Total, spare.Spare) == 0:
			stack.State, stack.Value, stack.Detail = MemSkipped, "", "no spare RAM"
			if prof == Balanced {
				stack.Detail = "spare RAM under " + human(scratchMinSpareBalanced)
			}
		case s.backedOff:
			stack.State = MemBackedOff
		}
	}
	return []MemoryTunable{build, stack}
}

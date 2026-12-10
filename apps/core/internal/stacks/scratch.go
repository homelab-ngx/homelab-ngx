package stacks

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Memory is what the host's memory profile lends: RAM scratch for Nix
// builds and for the stacks' scratch folders. *memprofile.Service is one.
type Memory interface {
	// BuildScratch lends a directory for one build's scratch, or "" (and
	// why, when there is a reason worth logging) to build on disk.
	// release gives it back.
	BuildScratch() (dir, why string, release func())
	// StackScratch is how much RAM one stack's scratch folders may take
	// together, bytes; 0 keeps them on disk.
	StackScratch() int64
}

// UseMemory gives the service the memory profile. Without it builds and
// scratch folders stay on disk. Call it before the stacks start.
func (s *Service) UseMemory(m Memory) {
	s.mu.Lock()
	s.memory = m
	s.mu.Unlock()
}

func (s *Service) mem() Memory {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.memory
}

// buildScratch is where the next build's scratch goes: "" is Nix's own
// build directory on disk.
func (s *Service) buildScratch() (dir, why string, release func()) {
	if m := s.mem(); m != nil {
		return m.BuildScratch()
	}
	return "", "", func() {}
}

const (
	// maxScratch is how many scratch folders a manifest may declare.
	maxScratch = 8
	// maxScratchMB bounds max_mb: 1 TiB.
	maxScratchMB = 1 << 20
	// scratchDirName is the directory beside the stack's root that holds
	// the scratch folders on disk, one per declared folder by its index.
	scratchDirName = "scratch"
	mib            = 1 << 20
)

// validateScratch checks the manifest's scratch folders: each a mount the
// stack may have, clashing with no other mount, backup folder or scratch
// folder, with 1 <= min_mb <= max_mb <= 1 TiB.
func validateScratch(m Manifest) error {
	if len(m.Scratch) > maxScratch {
		return fmt.Errorf("scratch: at most %d folders", maxScratch)
	}
	others := m
	others.Scratch = nil
	claims := claimedMounts(others)
	keys := make([]string, 0, len(claims))
	for k := range claims {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, d := range m.Scratch {
		f := fmt.Sprintf("scratch[%d]", i)
		if err := validMount(d.Path); err != nil {
			return fmt.Errorf("%s.path: %w", f, err)
		}
		for _, k := range keys {
			if mountsClash(d.Path, k) {
				return fmt.Errorf("%s.path: %q clashes with %s", f, d.Path, claims[k])
			}
		}
		if h := m.AddedFolders; h != nil && mountsClash(d.Path, h.Under) {
			return fmt.Errorf("%s.path: %q clashes with added_folders.under", f, d.Path)
		}
		for j, o := range m.Scratch[:i] {
			if mountsClash(d.Path, o.Path) {
				return fmt.Errorf("%s.path: %q clashes with scratch[%d]", f, d.Path, j)
			}
		}
		if m.Backup != nil {
			for j, b := range m.Backup.Folders {
				if _, in := under(b.Path, []string{d.Path}); b.Path != "" && in {
					return fmt.Errorf("%s.path: backup.folders[%d] is in it, and scratch is never backed up", f, j)
				}
			}
		}
		if d.MinMB < 1 {
			return fmt.Errorf("%s.min_mb: must be at least 1", f)
		}
		if d.MaxMB < d.MinMB || d.MaxMB > maxScratchMB {
			return fmt.Errorf("%s.max_mb: must be from min_mb to %d", f, maxScratchMB)
		}
	}
	return nil
}

// scratchMount is where one scratch folder goes at a start: a tmpfs of
// SizeMB, or the folder on disk when SizeMB is 0.
type scratchMount struct {
	Path   string
	SizeMB int
}

// planScratch places m's scratch folders under a RAM budget of capBytes:
// in manifest order, each takes as much as it may up to its max_mb while
// the budget left covers its min_mb, and goes to disk otherwise.
func planScratch(m Manifest, capBytes int64) []scratchMount {
	left := max(0, capBytes/mib)
	out := make([]scratchMount, 0, len(m.Scratch))
	for _, d := range m.Scratch {
		sm := scratchMount{Path: d.Path}
		if left >= int64(d.MinMB) {
			sm.SizeMB = int(min(left, int64(d.MaxMB)))
			left -= int64(sm.SizeMB)
		}
		out = append(out, sm)
	}
	return out
}

// scratchPlan is m's scratch placed under what the memory profile lends
// now.
func (s *Service) scratchPlan(m Manifest) []scratchMount {
	if len(m.Scratch) == 0 {
		return nil
	}
	var capBytes int64
	if mem := s.mem(); mem != nil {
		capBytes = mem.StackScratch()
	}
	return planScratch(m, capBytes)
}

// scratchDiskDir is scratch folder i's directory on disk.
func scratchDiskDir(stateDir string, i int) string {
	return filepath.Join(stateDir, scratchDirName, strconv.Itoa(i))
}

// scratchArgs are the nspawn arguments of plan: a tmpfs with its own size
// cap (filling it never fills the stack's /run), or the folder on disk.
func scratchArgs(stateDir string, plan []scratchMount) []string {
	var a []string
	for i, sm := range plan {
		if sm.SizeMB > 0 {
			a = append(a, fmt.Sprintf("--tmpfs=%s:size=%dM,mode=0755,huge=advise", sm.Path, sm.SizeMB))
		} else {
			a = append(a, "--bind="+scratchDiskDir(stateDir, i)+":"+sm.Path+":idmap")
		}
	}
	return a
}

// withScratch puts plan's arguments before the container's init, the last
// argument.
func withScratch(args []string, stateDir string, plan []scratchMount) []string {
	if len(plan) == 0 {
		return args
	}
	last := len(args) - 1
	return append(append(slices.Clone(args[:last]), scratchArgs(stateDir, plan)...), args[last])
}

// scratchKey is a scratch argument as sameBoot compares it: by the folder
// in the stack only. Where it is (RAM or disk) and its size follow the
// spare RAM at each start, and are no reason to restart a stack. ok is
// false for any other argument. stateDir is the stack's, from -D.
func scratchKey(arg, stateDir string) (string, bool) {
	if rest, ok := strings.CutPrefix(arg, "--tmpfs="); ok {
		p, _, _ := strings.Cut(rest, ":")
		return "scratch:" + p, true
	}
	if stateDir == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(arg, "--bind="+filepath.Join(stateDir, scratchDirName)+"/")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, ":")
	if len(parts) != 3 || parts[2] != "idmap" {
		return "", false
	}
	if _, err := strconv.Atoi(parts[0]); err != nil {
		return "", false
	}
	return "scratch:" + parts[1], true
}

// prepareScratch empties the stack's scratch on disk and makes the folders
// plan puts there. Called before a boot, with the container down.
func prepareScratch(stateDir string, plan []scratchMount) error {
	if stateDir == "" {
		return errors.New("no state directory")
	}
	dir := filepath.Join(stateDir, scratchDirName)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	for i, sm := range plan {
		if sm.SizeMB == 0 {
			// Chmod as well: the daemon's umask would leave it closed to
			// the stack's users.
			d := scratchDiskDir(stateDir, i)
			if err := os.MkdirAll(d, 0o755); err != nil {
				return err
			}
			if err := os.Chmod(d, 0o755); err != nil {
				return err
			}
		}
	}
	return nil
}

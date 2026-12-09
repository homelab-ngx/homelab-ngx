package memprofile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// knob is one file and the value the profile wants in it; empty writes
// back the boot value.
type knob struct{ path, value string }

// fileGroup is one tunable written to files.
type fileGroup struct {
	name  string
	value string // what the tunable reports; empty for the boot value
	knobs []knob
	// skip says why the profile would set it but does not here.
	skip string
}

// bootState is what the host had before the profile first changed it:
// file values by path, unit properties by "unit property", and whether
// zram0 was swap already. It is kept in Paths.Boot.
type bootState struct {
	Files map[string]string `json:"files"`
	Props map[string]string `json:"props"`
	// Units are the units' active states ("active", "inactive"...).
	Units map[string]string `json:"units"`
	// ZramForeign: zram0 was in use as swap before the daemon touched it,
	// so the profile leaves it alone.
	ZramForeign *bool `json:"zram_foreign,omitempty"`
}

func loadBoot(path string) *bootState {
	b := &bootState{}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, b)
	}
	if b.Files == nil {
		b.Files = map[string]string{}
	}
	if b.Props == nil {
		b.Props = map[string]string{}
	}
	if b.Units == nil {
		b.Units = map[string]string{}
	}
	return b
}

func (b *bootState) save(path string) {
	if path == "" {
		return
	}
	if raw, err := json.Marshal(b); err == nil {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		_ = os.WriteFile(path, raw, 0o600)
	}
}

// recordFiles keeps the current value of every path not seen before. It
// runs before any write: writing vm.dirty_bytes zeroes vm.dirty_ratio.
func (b *bootState) recordFiles(paths []string) bool {
	added := false
	for _, p := range paths {
		if _, ok := b.Files[p]; ok {
			continue
		}
		if v, ok := current(p); ok {
			b.Files[p] = v
			added = true
		}
	}
	return added
}

// applyFiles writes the groups and reports each. Only files whose value
// differs are written, so a sweep over an applied host writes nothing.
func applyFiles(boot *bootState, write func(path, value string) error, groups []fileGroup) []MemoryTunable {
	out := make([]MemoryTunable, 0, len(groups))
	for _, g := range groups {
		t := MemoryTunable{Name: g.name, Value: g.value, Detail: g.skip}
		files, refused := 0, 0
		for _, k := range g.knobs {
			cur, ok := current(k.path)
			if !ok {
				continue
			}
			files++
			want := k.value
			if want == "" {
				want = boot.Files[k.path]
			}
			if want == "" || cur == want {
				continue
			}
			if err := write(k.path, want); err != nil {
				refused++
				if t.Detail == "" {
					t.Detail = describe(err)
				}
			}
		}
		switch {
		case g.skip != "":
			t.State = MemSkipped
		case files == 0:
			t.State = MemUnsupported
		case refused > 0:
			t.State = MemRefused
		case g.value == "":
			t.State = MemBoot
		default:
			t.State = MemSet
		}
		out = append(out, t)
	}
	return out
}

// describe says why the kernel refused a write.
func describe(err error) string {
	switch {
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES):
		return "not allowed"
	case errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.EOPNOTSUPP), errors.Is(err, syscall.ENODEV):
		return "not supported"
	case errors.Is(err, syscall.EBUSY):
		return "busy"
	case errors.Is(err, syscall.ENOMEM):
		return "out of memory"
	}
	return err.Error()
}

// The dirty limits: above dirtyBytesAbove of RAM the percentages let
// gigabytes wait unwritten, so the profile caps them in bytes.
const (
	dirtyBytesAbove      = 16 * gib
	dirtyBackgroundBytes = 128 * mib
	dirtyBytes           = 512 * mib
)

// sysctlPaths are every /proc/sys file the profile may touch, recorded
// before the first write.
func (p Paths) sysctlPaths() []string {
	vm := filepath.Join(p.ProcSys, "vm")
	return []string{
		filepath.Join(vm, "swappiness"), filepath.Join(vm, "page-cluster"), filepath.Join(vm, "vfs_cache_pressure"),
		filepath.Join(vm, "dirty_background_ratio"), filepath.Join(vm, "dirty_ratio"),
		filepath.Join(vm, "dirty_background_bytes"), filepath.Join(vm, "dirty_bytes"),
	}
}

func (p Paths) zswapEnabled() string { return filepath.Join(p.Zswap, "enabled") }

func (p Paths) btreeSeeks() []string {
	return glob(filepath.Join(p.Bcachefs, "*", "options", "btree_cache_shrinker_seeks"))
}

// filePlan is the file tunables of a profile. zramOn says whether zram is
// in use as swap: zswap is off while it is, since it would only stand in
// front of it.
func (p Paths) filePlan(prof MemoryProfile, total int64, zramOn bool, boot *bootState) []fileGroup {
	vm := func(n string) string { return filepath.Join(p.ProcSys, "vm", n) }
	on := prof.tuned()
	one := func(name, path, value string) fileGroup {
		if !on {
			value = ""
		}
		return fileGroup{name: name, value: value, knobs: []knob{{path, value}}}
	}
	swappiness := map[MemoryProfile]string{Balanced: "100", Generous: "150"}[prof]
	out := []fileGroup{
		one("swappiness", vm("swappiness"), swappiness),
		one("page_cluster", vm("page-cluster"), "0"),
		one("vfs_cache_pressure", vm("vfs_cache_pressure"), "50"),
	}

	// Writing either kind zeroes the other, and 0 is not a valid byte
	// limit: going back writes whichever kind the host booted with.
	dirty := fileGroup{name: "dirty_bytes"}
	bootBytes := boot.Files[vm("dirty_bytes")]
	switch {
	case on && total > dirtyBytesAbove:
		dirty.value = sizeLabel(dirtyBackgroundBytes) + "/" + sizeLabel(dirtyBytes)
		dirty.knobs = []knob{
			{vm("dirty_background_bytes"), strconv.Itoa(dirtyBackgroundBytes)},
			{vm("dirty_bytes"), strconv.Itoa(dirtyBytes)},
		}
	case bootBytes != "" && bootBytes != "0":
		dirty.knobs = []knob{{vm("dirty_background_bytes"), ""}, {vm("dirty_bytes"), ""}}
	default:
		dirty.knobs = []knob{{vm("dirty_background_ratio"), ""}, {vm("dirty_ratio"), ""}}
	}
	if on && total <= dirtyBytesAbove {
		dirty.skip = "16 GiB of RAM or less"
	}
	out = append(out, dirty)

	zs := fileGroup{name: "zswap", knobs: []knob{{p.zswapEnabled(), ""}}}
	if on && zramOn {
		zs.value, zs.knobs[0].value = "N", "N"
	}
	out = append(out, zs)

	seeks := fileGroup{name: "btree_seeks"}
	for _, f := range p.btreeSeeks() {
		k := knob{path: f}
		if prof == Generous {
			k.value = "8"
		}
		seeks.knobs = append(seeks.knobs, k)
	}
	if prof == Generous {
		seeks.value = "8"
	}
	out = append(out, seeks)
	return out
}

// sizeLabel is a size in the kernel's short form: 128M, 8G.
func sizeLabel(n int64) string {
	switch {
	case n >= gib && n%gib == 0:
		return strconv.FormatInt(n/gib, 10) + "G"
	case n >= mib:
		return strconv.FormatInt(n/mib, 10) + "M"
	}
	return strconv.FormatInt(n, 10)
}

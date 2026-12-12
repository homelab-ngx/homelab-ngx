// Package memprofile keeps the host's memory profile: compressed swap in
// RAM (zram), the kernel's reclaim tunables, cgroup memory protection for
// the stacks and limits on the work that can wait (backups, Nix builds),
// systemd-oomd for that work, the journal's sync interval, the bcachefs
// btree cache's shrinker, and warming the page cache with what the core and
// the running stacks execute. Nothing it does pins memory: every page it
// helps keep is one the kernel can still drop. Minimal puts back what the
// host booted with.
//
// It also works out how much RAM is spare (SpareRAM) and backs off when
// memory runs short, every 10 s, until the pressure has been gone for 5
// minutes.
package memprofile

import (
	"github.com/danielgtaylor/huma/v2"
)

// MemoryProfile is one of the three memory profiles.
type MemoryProfile string

const (
	// Minimal leaves the kernel and systemd as the host booted.
	Minimal MemoryProfile = "off"
	// Balanced compresses cold memory into zram, protects the stacks' cache
	// and limits the work that can wait.
	Balanced MemoryProfile = "balanced"
	// Generous is Balanced, leaning harder on zram and the caches, and
	// warming the page cache after a start.
	Generous MemoryProfile = "generous"
)

// Schema documents MemoryProfile as its enum.
func (MemoryProfile) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Enum: []any{string(Minimal), string(Balanced), string(Generous)}}
}

func (p MemoryProfile) valid() bool {
	return p == Minimal || p == Balanced || p == Generous
}

// tuned reports whether the profile changes anything.
func (p MemoryProfile) tuned() bool { return p == Balanced || p == Generous }

// MemoryProfileSettings are what the operator chooses. They are kept in the
// memory section of host_settings.
type MemoryProfileSettings struct {
	Profile MemoryProfile `json:"profile"`
}

// MemoryTunableState is how a tunable stands after the last apply.
type MemoryTunableState string

const (
	// MemSet: the profile's value is in force.
	MemSet MemoryTunableState = "set"
	// MemBoot: the profile leaves it as the host booted.
	MemBoot MemoryTunableState = "boot"
	// MemSkipped: the profile would use it, but not on this host (too
	// little RAM, or nothing to act on).
	MemSkipped MemoryTunableState = "skipped"
	// MemBackedOff: set, and held back while memory is short.
	MemBackedOff MemoryTunableState = "backed_off"
	// MemRefused: the kernel or systemd refused the value.
	MemRefused MemoryTunableState = "refused"
	// MemUnsupported: the host has no such file or unit.
	MemUnsupported MemoryTunableState = "unsupported"
)

// Schema documents MemoryTunableState as its enum.
func (MemoryTunableState) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Enum: []any{
		string(MemSet), string(MemBoot), string(MemSkipped), string(MemBackedOff), string(MemRefused), string(MemUnsupported),
	}}
}

// MemoryTunable is one thing the profile sets.
type MemoryTunable struct {
	Name   string             `json:"name" enum:"zram,zswap,swappiness,page_cluster,vfs_cache_pressure,dirty_bytes,stacks_low,backup_limit,nix_limit,eval_limit,core_min,oomd,journal_sync,btree_seeks,preload,build_scratch,stack_scratch"`
	Value  string             `json:"value" doc:"The value in force, or empty when the profile leaves the boot value."`
	State  MemoryTunableState `json:"state"`
	Detail string             `json:"detail" doc:"Why the value was refused or skipped."`
}

// MemoryPressure is how the back-off stands.
type MemoryPressure string

const (
	// PressureNone: memory is not short; everything runs as set.
	PressureNone MemoryPressure = "none"
	// PressureBackedOff: memory ran short; preloading stops and backups get
	// less room until it has been fine for 5 minutes.
	PressureBackedOff MemoryPressure = "backed_off"
)

// Schema documents MemoryPressure as its enum.
func (MemoryPressure) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Enum: []any{string(PressureNone), string(PressureBackedOff)}}
}

// WorkingSetSource is where the working set figure comes from.
type WorkingSetSource string

const (
	// FromHistory: the 95th percentile of the last 7 days in metrics.db.
	FromHistory WorkingSetSource = "history"
	// FromEstimate: less than a day of history; an estimate from now.
	FromEstimate WorkingSetSource = "estimate"
)

// Schema documents WorkingSetSource as its enum.
func (WorkingSetSource) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Enum: []any{string(FromHistory), string(FromEstimate)}}
}

// MemorySpare is how much RAM the host can lend to caches and RAM scratch.
type MemorySpare struct {
	Total      int64            `json:"total" doc:"MemTotal, bytes."`
	WorkingSet int64            `json:"working_set" doc:"Memory the host needs at a busy moment, bytes: the 95th percentile of the last 7 days."`
	Source     WorkingSetSource `json:"source"`
	Floor      int64            `json:"floor" doc:"Kept free for spikes and the kernel, bytes: 2 GiB or a quarter of RAM, whichever is more."`
	Spare      int64            `json:"spare" doc:"Total less the working set and the floor, bytes; never below 0."`
}

// MemoryZram is the compressed swap device.
type MemoryZram struct {
	Active     bool   `json:"active" doc:"Whether /dev/zram0 is in use as swap."`
	Algorithm  string `json:"algorithm"`
	DiskSize   int64  `json:"disk_size" doc:"Uncompressed capacity, bytes."`
	MemLimit   int64  `json:"mem_limit" doc:"Most RAM the compressed pages may take, bytes; 0 is no limit."`
	Stored     int64  `json:"stored" doc:"Uncompressed bytes stored."`
	Compressed int64  `json:"compressed" doc:"Bytes they take compressed."`
	MemUsed    int64  `json:"mem_used" doc:"RAM the device takes, bytes, with its overhead."`
}

// MemorySwap is the host's swap, all devices together.
type MemorySwap struct {
	Total int64 `json:"total" doc:"Bytes."`
	Used  int64 `json:"used" doc:"Bytes."`
}

// MemoryProfileStatus is the profile in effect and what it does on this
// host.
type MemoryProfileStatus struct {
	MemoryProfileSettings
	// ReadOnly: the host is not on the image, so nothing is written.
	ReadOnly  bool            `json:"read_only"`
	Spare     MemorySpare     `json:"spare"`
	Available int64           `json:"available" doc:"MemAvailable, bytes."`
	Zram      MemoryZram      `json:"zram"`
	Swap      MemorySwap      `json:"swap"`
	Pressure  MemoryPressure  `json:"pressure"`
	Tunables  []MemoryTunable `json:"tunables"`
}

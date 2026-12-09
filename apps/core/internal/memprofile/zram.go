package memprofile

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	zramName = "zram0"
	zramDev  = "/dev/" + zramName
	// zramMaxDisk caps the device's uncompressed capacity; it is half of RAM
	// below that.
	zramMaxDisk = 8 * gib
	// zramPriority puts zram ahead of any swap on disk.
	zramPriority = 100
	// zramFullAt is the share of mem_limit at which zram counts as full for
	// the back-off.
	zramFullAt = 0.6
)

// zramAlgorithms are tried in order: zstd compresses cold server pages
// best for a small CPU cost.
var zramAlgorithms = []string{"zstd", "lz4", "lzo-rle"}

// zramSize is the device's uncompressed capacity and the most RAM its
// compressed pages may take, for a host with total bytes of RAM.
func zramSize(total int64) (disk, memLimit int64) {
	disk = min(total/2, zramMaxDisk)
	disk -= disk % 4096
	return disk, total / 4
}

// zramOps are the steps that are not file writes, so tests can stand in.
type zramOps struct {
	// load loads the zram module; zram0 exists after it.
	load func(ctx context.Context) error
	// mkswap writes a swap signature on the device.
	mkswap  func(ctx context.Context, dev string) error
	swapon  func(dev string, prio int) error
	swapoff func(dev string) error
}

// swapFlagPrefer and swapFlagDiscard are swapon(2)'s flags: use the given
// priority, and discard freed pages, which hands their memory back to the
// kernel at once.
const (
	swapFlagPrefer  = 0x8000
	swapFlagPrioMsk = 0x7fff
	swapFlagDiscard = 0x10000
)

func osSwapon(dev string, prio int) error {
	return swapCall(unix.SYS_SWAPON, dev, swapFlagPrefer|(prio&swapFlagPrioMsk)|swapFlagDiscard)
}

func osSwapoff(dev string) error { return swapCall(unix.SYS_SWAPOFF, dev, 0) }

// swapCall is swapon(2) or swapoff(2); x/sys/unix has neither.
func swapCall(nr uintptr, dev string, flags int) error {
	p, err := unix.BytePtrFromString(dev)
	if err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(nr, uintptr(unsafe.Pointer(p)), uintptr(flags), 0); errno != 0 {
		return errno
	}
	return nil
}

func (p Paths) zramDir() string { return filepath.Join(p.Block, zramName) }

// zramStatus reads zram0. Its mm_stat starts orig_data_size
// compr_data_size mem_used_total mem_limit.
func (p Paths) zramStatus() MemoryZram {
	var z MemoryZram
	dir := p.zramDir()
	z.Active = swapsHas(p.Proc, zramDev)
	z.Algorithm, _ = current(filepath.Join(dir, "comp_algorithm"))
	if v, ok := read(filepath.Join(dir, "disksize")); ok {
		z.DiskSize, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := read(filepath.Join(dir, "mm_stat")); ok {
		f := strings.Fields(v)
		n := func(i int) int64 {
			if i >= len(f) {
				return 0
			}
			x, _ := strconv.ParseInt(f[i], 10, 64)
			return x
		}
		z.Stored, z.Compressed, z.MemUsed, z.MemLimit = n(0), n(1), n(2), n(3)
	}
	return z
}

// zramFull reports whether the compressed pages take more than zramFullAt
// of the device's memory limit.
func zramFull(z MemoryZram) bool {
	return z.Active && z.MemLimit > 0 && float64(z.MemUsed) > zramFullAt*float64(z.MemLimit)
}

// ensureZram makes zram0 a swap device of the right size, or, with on
// false, takes it down. A zram0 that was swap before the daemon first
// looked belongs to someone else and is left alone.
func (p Paths) ensureZram(ctx context.Context, ops zramOps, boot *bootState, on bool, total int64) MemoryTunable {
	t := MemoryTunable{Name: "zram"}
	dir := p.zramDir()
	active := swapsHas(p.Proc, zramDev)
	if boot.ZramForeign == nil {
		foreign := active
		boot.ZramForeign = &foreign
	}
	if *boot.ZramForeign {
		t.State, t.Detail = MemSkipped, "zram0 is set up by the host"
		return t
	}
	disk, limit := zramSize(total)
	if !on {
		t.State = MemBoot
		if !active {
			if _, err := os.Stat(dir); err == nil {
				// A device the daemon sized and never swapped on, or left
				// behind: reset it to hand back its memory.
				if v, _ := read(filepath.Join(dir, "disksize")); v != "" && v != "0" {
					_ = writeFile(filepath.Join(dir, "reset"), "1")
				}
			}
			return t
		}
		if err := ops.swapoff(zramDev); err != nil {
			// The pages it holds need RAM to come back to; without it the
			// device stays.
			t.State, t.Detail = MemRefused, describe(err)
			return t
		}
		if err := writeFile(filepath.Join(dir, "reset"), "1"); err != nil {
			t.State, t.Detail = MemRefused, describe(err)
		}
		return t
	}

	t.Value = sizeLabel(disk)
	if _, err := os.Stat(dir); err != nil {
		if err := ops.load(ctx); err != nil {
			t.State, t.Detail = MemUnsupported, "no zram module"
			return t
		}
		if _, err := os.Stat(dir); err != nil {
			t.State, t.Detail = MemUnsupported, "no zram0"
			return t
		}
	}
	// The limit can change on a live device.
	limitFile := filepath.Join(dir, "mem_limit")
	if cur, _ := read(limitFile); cur != strconv.FormatInt(limit, 10) {
		if err := writeFile(limitFile, strconv.FormatInt(limit, 10)); err != nil {
			t.State, t.Detail = MemRefused, "mem_limit: "+describe(err)
			return t
		}
	}
	if active {
		t.State = MemSet
		return t
	}
	if err := p.setupZram(ctx, ops, disk, limit); err != nil {
		t.State, t.Detail = MemRefused, err.Error()
		return t
	}
	t.State = MemSet
	return t
}

// setupZram sizes an unused zram0 and swaps on it. The algorithm has to be
// chosen before the size.
func (p Paths) setupZram(ctx context.Context, ops zramOps, disk, limit int64) error {
	dir := p.zramDir()
	if v, _ := read(filepath.Join(dir, "disksize")); v != "" && v != "0" {
		if err := writeFile(filepath.Join(dir, "reset"), "1"); err != nil {
			return fmt.Errorf("reset: %s", describe(err))
		}
	}
	if avail, ok := read(filepath.Join(dir, "comp_algorithm")); ok {
		offered := strings.Fields(strings.NewReplacer("[", "", "]", "").Replace(avail))
		for _, a := range zramAlgorithms {
			if slices.Contains(offered, a) {
				if err := writeFile(filepath.Join(dir, "comp_algorithm"), a); err != nil {
					return fmt.Errorf("comp_algorithm: %s", describe(err))
				}
				break
			}
		}
	}
	if err := writeFile(filepath.Join(dir, "mem_limit"), strconv.FormatInt(limit, 10)); err != nil {
		return fmt.Errorf("mem_limit: %s", describe(err))
	}
	if err := writeFile(filepath.Join(dir, "disksize"), strconv.FormatInt(disk, 10)); err != nil {
		return fmt.Errorf("disksize: %s", describe(err))
	}
	if err := ops.mkswap(ctx, zramDev); err != nil {
		return fmt.Errorf("mkswap: %w", err)
	}
	if err := ops.swapon(zramDev, zramPriority); err != nil {
		return fmt.Errorf("swapon: %s", describe(err))
	}
	return nil
}

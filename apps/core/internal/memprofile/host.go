package memprofile

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	kib = 1 << 10
	mib = 1 << 20
	gib = 1 << 30
)

// Paths are the kernel files and the run-time drop-ins the profile reads
// and writes.
type Paths struct {
	Proc    string // /proc: meminfo, swaps, pressure/memory, <pid>/maps
	ProcSys string // /proc/sys
	Block   string // /sys/block: zram0
	Zswap   string // /sys/module/zswap/parameters
	// Bcachefs holds a directory per mounted bcachefs file system.
	Bcachefs string // /sys/fs/bcachefs
	Cgroup   string // the cgroup v2 root
	// Journald is the host journal's drop-in; journald reads
	// /run/systemd/journald.conf.d after /etc, so it wins over the image.
	Journald string
	// Boot keeps the values the host booted with. It lives on /run, so it
	// outlasts a daemon restart and is gone after a reboot.
	Boot string
	// Core are the files of the core the preload warms; a directory is
	// warmed whole.
	Core []string
	// Builds is where the build tmpfs is mounted for Nix builds in RAM.
	// Mode 0755: Nix's manual warns against a build directory others can
	// write.
	Builds string
}

// DefaultPaths is the layout on the homelab host.
func DefaultPaths() Paths {
	return Paths{
		Proc: "/proc", ProcSys: "/proc/sys", Block: "/sys/block", Zswap: "/sys/module/zswap/parameters",
		Bcachefs: "/sys/fs/bcachefs", Cgroup: "/sys/fs/cgroup",
		Journald: "/run/systemd/journald.conf.d/50-homelab-memory.conf",
		Boot:     "/run/homelab/memory-profile-boot.json",
		Builds:   "/run/homelab-nix-builds",
		Core: []string{
			"/usr/bin/homelab-daemon", "/usr/bin/homelab", "/usr/bin/caddy", "/usr/bin/bcdu",
			"/usr/bin/homelab-backup-runner", "/usr/bin/homelab-stack-relay", "/usr/share/homelab/dashboard",
		},
	}
}

// read is a small kernel file's value without the trailing newline.
func read(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

// current is the value a file holds now. A choice file lists every option
// and brackets the one in effect ("lzo [zstd] lz4").
func current(path string) (string, bool) {
	v, ok := read(path)
	if !ok {
		return "", false
	}
	if i := strings.IndexByte(v, '['); i >= 0 {
		if j := strings.IndexByte(v[i:], ']'); j > 0 {
			return v[i+1 : i+j], true
		}
	}
	return v, true
}

// writeFile writes an existing kernel file. O_TRUNC is what a shell's
// redirection passes too; sysfs and /proc/sys ignore it.
func writeFile(path, value string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func glob(pattern string) []string {
	m, _ := filepath.Glob(pattern)
	slices.Sort(m)
	return m
}

// meminfo is what the profile reads of /proc/meminfo, in bytes.
type meminfo struct {
	Total, Available, Anon, Shmem, SUnreclaim, SwapTotal, SwapFree int64
	ok                                                             bool
}

// nonReclaimable is the memory the kernel cannot drop or write out without
// swap: anonymous pages, tmpfs and unreclaimable slab.
func (m meminfo) nonReclaimable() int64 { return m.Anon + m.Shmem + m.SUnreclaim }

func readMeminfo(proc string) meminfo {
	var m meminfo
	b, err := os.ReadFile(filepath.Join(proc, "meminfo"))
	if err != nil {
		return m
	}
	for line := range bytes.Lines(b) {
		f := bytes.Fields(line)
		if len(f) < 2 {
			continue
		}
		n, err := strconv.ParseInt(string(f[1]), 10, 64)
		if err != nil {
			continue
		}
		n *= kib
		switch string(f[0]) {
		case "MemTotal:":
			m.Total, m.ok = n, true
		case "MemAvailable:":
			m.Available = n
		case "AnonPages:":
			m.Anon = n
		case "Shmem:":
			m.Shmem = n
		case "SUnreclaim:":
			m.SUnreclaim = n
		case "SwapTotal:":
			m.SwapTotal = n
		case "SwapFree:":
			m.SwapFree = n
		}
	}
	return m
}

// psi is the "some" line of a pressure file: the share of time, in
// percent, some task stalled.
type psi struct{ avg10, avg60, avg300 float64 }

func readPSI(path string) (psi, bool) {
	v, ok := read(path)
	if !ok {
		return psi{}, false
	}
	var p psi
	found := false
	sc := bufio.NewScanner(strings.NewReader(v))
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) == 0 || fs[0] != "some" {
			continue
		}
		found = true
		for _, kv := range fs[1:] {
			k, val, _ := strings.Cut(kv, "=")
			n, _ := strconv.ParseFloat(val, 64)
			switch k {
			case "avg10":
				p.avg10 = n
			case "avg60":
				p.avg60 = n
			case "avg300":
				p.avg300 = n
			}
		}
	}
	return p, found
}

// swapsHas reports whether /proc/swaps lists dev.
func swapsHas(proc, dev string) bool {
	v, ok := read(filepath.Join(proc, "swaps"))
	if !ok {
		return false
	}
	for _, line := range strings.Split(v, "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == dev {
			return true
		}
	}
	return false
}

// btreeCacheLive is the bytes the bcachefs btree caches hold, over every
// mounted file system: the "live:" line of internal/btree_cache, such as
// "284M (1136)".
func btreeCacheLive(sysfs string) int64 {
	var total int64
	for _, f := range glob(filepath.Join(sysfs, "*", "internal", "btree_cache")) {
		v, ok := read(f)
		if !ok {
			continue
		}
		for _, line := range strings.Split(v, "\n") {
			rest, ok := strings.CutPrefix(strings.TrimSpace(line), "live:")
			if !ok {
				continue
			}
			if fs := strings.Fields(rest); len(fs) > 0 {
				total += parseSize(fs[0])
			}
		}
	}
	return total
}

// parseSize reads a size bcachefs prints: a number with an optional unit
// letter, k, M, G or T (powers of 1024).
func parseSize(s string) int64 {
	mult := 1.0
	if n := len(s); n > 0 {
		switch s[n-1] {
		case 'k', 'K':
			mult, s = kib, s[:n-1]
		case 'M':
			mult, s = mib, s[:n-1]
		case 'G':
			mult, s = gib, s[:n-1]
		case 'T':
			mult, s = 1<<40, s[:n-1]
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return int64(f * mult)
}

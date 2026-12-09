package memprofile

import (
	"bufio"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// The preload reads what the core and the running stacks execute into the
// page cache, with posix_fadvise(POSIX_FADV_WILLNEED): clean file pages the
// kernel drops first when memory runs short, never locked. It runs once,
// preloadDelay after the daemon starts (a boot or a core update), and again
// after a stack starts, at idle I/O priority, and stops at once when memory
// runs short.

// preloadTargets are the files to warm, in order: the core's, then the
// Nix store files mapped executable by the stacks' processes (binaries and
// shared libraries). A stack's /nix/store is the host's, bound read-only.
func (p Paths) preloadTargets() []string {
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, c := range p.Core {
		_ = filepath.WalkDir(c, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				add(path)
			}
			return nil
		})
	}
	for _, pid := range cgroupPIDs(filepath.Join(p.Cgroup, machineSlice)) {
		for _, f := range mappedStoreFiles(filepath.Join(p.Proc, strconv.Itoa(pid), "maps")) {
			add(f)
		}
	}
	return out
}

// cgroupPIDs are the processes in a cgroup and every cgroup below it.
func cgroupPIDs(dir string) []int {
	var out []int
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "cgroup.procs" {
			return nil
		}
		v, ok := read(path)
		if !ok {
			return nil
		}
		for _, f := range strings.Fields(v) {
			if n, err := strconv.Atoi(f); err == nil {
				out = append(out, n)
			}
		}
		return nil
	})
	return out
}

// mappedStoreFiles are the /nix/store files a process maps executable.
func mappedStoreFiles(maps string) []string {
	f, err := os.Open(maps)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// address perms offset dev inode path
		fs := strings.Fields(sc.Text())
		if len(fs) < 6 || !strings.Contains(fs[1], "x") || !strings.HasPrefix(fs[5], "/nix/store/") {
			continue
		}
		out = append(out, fs[5])
	}
	return out
}

// preloadResult is what one preload did.
type preloadResult struct {
	files int
	bytes int64
	// stopped: memory ran short or the profile changed before the end.
	stopped bool
}

// ioprioIdle is ioprio_set(2)'s value for the idle class.
const (
	ioprioWhoProcess = 1
	ioprioClassIdle  = 3
	ioprioClassShift = 13
)

// warm advises the kernel to read targets, up to budget bytes, until stop
// is set or ctx ends. It runs on a thread of its own at idle I/O priority
// and the lowest CPU priority; the readahead WILLNEED starts is issued
// from that thread, at its priority. The thread is never handed back to
// the Go runtime: it ends with the goroutine.
func warm(ctx context.Context, targets []string, budget int64, stop *atomic.Bool) preloadResult {
	done := make(chan preloadResult, 1)
	go func() {
		runtime.LockOSThread() // no unlock: the thread exits with its priorities
		_, _, _ = unix.Syscall(unix.SYS_IOPRIO_SET, ioprioWhoProcess, 0, ioprioClassIdle<<ioprioClassShift)
		_ = unix.Setpriority(unix.PRIO_PROCESS, 0, 19)
		done <- advise(ctx, targets, budget, stop)
	}()
	return <-done
}

func advise(ctx context.Context, targets []string, budget int64, stop *atomic.Bool) preloadResult {
	var r preloadResult
	for _, path := range targets {
		if stop.Load() || ctx.Err() != nil {
			r.stopped = true
			return r
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			f.Close()
			continue
		}
		if r.bytes+st.Size() > budget {
			f.Close()
			continue
		}
		if unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_WILLNEED) == nil {
			r.files++
			r.bytes += st.Size()
		}
		f.Close()
	}
	return r
}

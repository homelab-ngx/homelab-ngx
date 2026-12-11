package memprofile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/store/storetest"
)

// fakeHost is /proc, /sys and the run-time files in a temp dir.
type fakeHost struct {
	t     *testing.T
	root  string
	paths Paths
	// mkswaps counts mkswap runs.
	mkswaps int
}

func newFakeHost(t *testing.T, total int64) *fakeHost {
	t.Helper()
	root := t.TempDir()
	j := func(s ...string) string { return filepath.Join(append([]string{root}, s...)...) }
	h := &fakeHost{t: t, root: root, paths: Paths{
		Proc: j("proc"), ProcSys: j("proc", "sys"), Block: j("block"), Zswap: j("zswap"),
		Bcachefs: j("bcachefs"), Cgroup: j("cgroup"), Journald: j("run", "journald.conf.d", "50-homelab-memory.conf"),
		Boot: j("run", "boot.json"),
	}}
	h.meminfo(total, total*6/10, gib, 0, 0)
	h.write("proc/swaps", "Filename\tType\tSize\tUsed\tPriority")
	h.write("proc/pressure/memory", "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0")
	for f, v := range map[string]string{
		"swappiness": "60", "page-cluster": "3", "vfs_cache_pressure": "100",
		"dirty_ratio": "20", "dirty_background_ratio": "10", "dirty_bytes": "0", "dirty_background_bytes": "0",
	} {
		h.write("proc/sys/vm/"+f, v)
	}
	h.write("zswap/enabled", "Y")
	h.write("bcachefs/uuid1/options/btree_cache_shrinker_seeks", "4")
	h.write("bcachefs/uuid1/internal/btree_cache", "live:                          284M (1136)\npinned:                        0 (0)")
	if err := os.MkdirAll(j("cgroup", "machine.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *fakeHost) write(rel, body string) {
	h.t.Helper()
	p := filepath.Join(h.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body+"\n"), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHost) get(rel string) string {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.root, rel))
	if err != nil {
		h.t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func (h *fakeHost) meminfo(total, avail, anon, swapTotal, swapFree int64) {
	h.write("proc/meminfo", fmt.Sprintf("MemTotal: %d kB\nMemFree: 1000 kB\nMemAvailable: %d kB\nAnonPages: %d kB\nShmem: 0 kB\nSUnreclaim: 0 kB\nSwapTotal: %d kB\nSwapFree: %d kB",
		total/kib, avail/kib, anon/kib, swapTotal/kib, swapFree/kib))
}

// kernelWrite writes like the kernel: a byte dirty limit zeroes its ratio
// and the other way round, and 0 is not a byte limit.
func kernelWrite(path, value string) error {
	base, dir := filepath.Base(path), filepath.Dir(path)
	other := map[string]string{
		"dirty_bytes": "dirty_ratio", "dirty_ratio": "dirty_bytes",
		"dirty_background_bytes": "dirty_background_ratio", "dirty_background_ratio": "dirty_background_bytes",
	}[base]
	if strings.HasSuffix(base, "_bytes") && value == "0" {
		return errors.New("invalid argument")
	}
	if err := os.WriteFile(path, []byte(value+"\n"), 0o644); err != nil {
		return err
	}
	if other != "" {
		return os.WriteFile(filepath.Join(dir, other), []byte("0\n"), 0o644)
	}
	return nil
}

// zramOps load the module (zram0 appears) and keep /proc/swaps.
func (h *fakeHost) zramOps() zramOps {
	swaps := filepath.Join(h.paths.Proc, "swaps")
	return zramOps{
		load: func(context.Context) error {
			for f, v := range map[string]string{
				"comp_algorithm": "[lzo-rle] lzo lz4 zstd", "disksize": "0", "mem_limit": "0", "reset": "0",
				"mm_stat": "0 0 0 0 0 0 0 0 0",
			} {
				h.write("block/zram0/"+f, v)
			}
			return nil
		},
		mkswap: func(context.Context, string) error { h.mkswaps++; return nil },
		swapon: func(dev string, prio int) error {
			b, _ := os.ReadFile(swaps)
			return os.WriteFile(swaps, append(b, []byte(fmt.Sprintf("%s partition 8388604 0 %d\n", dev, prio))...), 0o644)
		},
		swapoff: func(dev string) error {
			b, _ := os.ReadFile(swaps)
			var keep []string
			for _, l := range strings.Split(string(b), "\n") {
				if !strings.HasPrefix(l, dev+" ") {
					keep = append(keep, l)
				}
			}
			return os.WriteFile(swaps, []byte(strings.Join(keep, "\n")), 0o644)
		},
	}
}

// fakeSystemd answers systemctl from a table of unit properties.
type fakeSystemd struct {
	props map[string]map[string]string
	calls [][]string
}

func newFakeSystemd() *fakeSystemd {
	def := func() map[string]string {
		return map[string]string{
			"LoadState": "loaded", "ActiveState": "active", "MemoryMin": "0", "MemoryLow": "0", "MemoryHigh": "infinity",
			"MemoryMax": "infinity", "ManagedOOMMemoryPressure": "auto", "ManagedOOMMemoryPressureLimit": "0",
		}
	}
	f := &fakeSystemd{props: map[string]map[string]string{}}
	for _, u := range []string{machineSlice, backupSlice, nixDaemon, nixEval, oomdService, oomdSocket, journald, "homelab-daemon.service", "sshd.service"} {
		f.props[u] = def()
	}
	f.props[oomdService]["ActiveState"] = "inactive"
	f.props[oomdSocket]["ActiveState"] = "inactive"
	f.props[nixDaemon]["MemoryHigh"] = "3G" // a unit's own value comes back after Minimal
	return f
}

func (f *fakeSystemd) runner() *cmdrunnertest.Fake {
	r := cmdrunnertest.NewFake()
	r.On("systemctl").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		f.calls = append(f.calls, c.Args)
		a := c.Args
		switch a[0] {
		case "show":
			u := f.props[a[1]]
			var b strings.Builder
			keys := strings.Split(strings.TrimPrefix(a[2], "--property="), ",")
			for _, k := range keys {
				if u == nil {
					if k == "LoadState" {
						b.WriteString("LoadState=not-found\n")
					}
					continue
				}
				fmt.Fprintf(&b, "%s=%s\n", k, u[k])
			}
			return cmdrunner.Result{Stdout: b.String()}, nil
		case "set-property":
			for _, kv := range a[3:] {
				k, v, _ := strings.Cut(kv, "=")
				if k == "ManagedOOMMemoryPressureLimit" && v == "0%" {
					v = "0"
				}
				f.props[a[2]][k] = v
			}
		case "start":
			for _, u := range a[1:] {
				f.props[u]["ActiveState"] = "active"
			}
		case "stop":
			for _, u := range a[1:] {
				f.props[u]["ActiveState"] = "inactive"
			}
		}
		return cmdrunner.Result{}, nil
	})
	return r
}

func (f *fakeSystemd) count(verb string) int {
	n := 0
	for _, c := range f.calls {
		if c[0] == verb {
			n++
		}
	}
	return n
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func (h *fakeHost) service(t *testing.T, sd *fakeSystemd, opt Options) *Service {
	t.Helper()
	st, _ := storetest.Open(t)
	opt.Runner = sd.runner()
	s := New(h.paths, st, true, opt, quiet())
	s.write = kernelWrite
	s.ops = h.zramOps()
	return s
}

func byName(ts []MemoryTunable) map[string]MemoryTunable {
	m := map[string]MemoryTunable{}
	for _, t := range ts {
		m[t.Name] = t
	}
	return m
}

func TestSpareRAM(t *testing.T) {
	for _, c := range []struct{ total, ws, want int64 }{
		{16 * gib, 7 * gib, 5 * gib},
		{8 * gib, 4*gib + gib/2, gib + gib/2},
		{4 * gib, 3 * gib, 0},
		{64 * gib, 12 * gib, 36 * gib},
	} {
		if got := SpareRAM(c.total, c.ws); got != c.want {
			t.Errorf("SpareRAM(%s, %s) = %s, want %s", human(c.total), human(c.ws), human(got), human(c.want))
		}
	}
}

type fakeHistory struct {
	v       float64
	minutes int
}

func (f fakeHistory) HostMemoryQuantile(context.Context, time.Duration, float64) (float64, int, error) {
	return f.v, f.minutes, nil
}

func TestSpareFromHistoryOrEstimate(t *testing.T) {
	m := meminfo{Total: 16 * gib, Anon: 5 * gib, Shmem: gib, SUnreclaim: 0}
	// Less than a day: (anon + shmem) × 1.25 = 7.5 GiB, over 35% of 16 GiB.
	got := spareOf(context.Background(), fakeHistory{v: 7 * gib, minutes: 600}, m)
	if got.Source != FromEstimate || got.WorkingSet != 15*gib/2 || got.Spare != 9*gib/2 || got.Floor != 4*gib {
		t.Errorf("estimate: %+v", got)
	}
	got = spareOf(context.Background(), fakeHistory{v: 7 * gib, minutes: 2000}, m)
	if got.Source != FromHistory || got.WorkingSet != 7*gib || got.Spare != 5*gib {
		t.Errorf("history: %+v", got)
	}
	// Almost nothing in use: at least 35% of RAM.
	got = spareOf(context.Background(), nil, meminfo{Total: 10 * gib})
	if got.WorkingSet != 35*gib/10 {
		t.Errorf("floor of the estimate: %+v", got)
	}
}

func TestBalancedThenMinimalRestoresBoot(t *testing.T) {
	h := newFakeHost(t, 32*gib)
	sd := newFakeSystemd()
	s := h.service(t, sd, Options{})
	ctx := context.Background()

	got, err := s.Set(ctx, MemoryProfileSettings{Profile: Balanced})
	if err != nil {
		t.Fatal(err)
	}
	ts := byName(got.Tunables)
	for rel, want := range map[string]string{
		"proc/sys/vm/swappiness": "100", "proc/sys/vm/page-cluster": "0", "proc/sys/vm/vfs_cache_pressure": "50",
		"proc/sys/vm/dirty_bytes": "536870912", "proc/sys/vm/dirty_background_bytes": "134217728",
		"zswap/enabled": "N", "bcachefs/uuid1/options/btree_cache_shrinker_seeks": "4",
		"block/zram0/disksize": "8589934592", "block/zram0/mem_limit": "8589934592", "block/zram0/comp_algorithm": "zstd",
	} {
		if g := h.get(rel); g != want {
			t.Errorf("balanced: %s = %q, want %q", rel, g, want)
		}
	}
	if !swapsHas(h.paths.Proc, zramDev) || h.mkswaps != 1 {
		t.Errorf("zram0 not swap: mkswap %d", h.mkswaps)
	}
	for _, n := range []string{"zram", "swappiness", "dirty_bytes", "zswap", "stacks_low", "backup_limit", "nix_limit", "core_min", "oomd", "journal_sync"} {
		if ts[n].State != MemSet {
			t.Errorf("balanced: %s %+v", n, ts[n])
		}
	}
	if ts["btree_seeks"].State != MemBoot || ts["preload"].State != MemBoot {
		t.Errorf("balanced leaves btree seeks and preload: %+v %+v", ts["btree_seeks"], ts["preload"])
	}
	// The working set is estimated at 35% of 32 GiB (11.2 GiB): MemoryLow
	// is that and 1 GiB in 64 MiB steps.
	if v := sd.props[machineSlice]["MemoryLow"]; v != "13086228480" {
		t.Errorf("machine.slice MemoryLow = %s", v)
	}
	b := sd.props[backupSlice]
	if b["MemoryHigh"] != "2147483648" || b["MemoryMax"] != "4294967296" || b["ManagedOOMMemoryPressure"] != "kill" || b["ManagedOOMMemoryPressureLimit"] != "50%" {
		t.Errorf("backup.slice: %+v", b)
	}
	if n := sd.props[nixDaemon]; n["ManagedOOMMemoryPressure"] != "kill" || n["MemoryMax"] == "infinity" {
		t.Errorf("nix-daemon: %+v", n)
	}
	if e, n := sd.props[nixEval], sd.props[nixDaemon]; e["ManagedOOMMemoryPressure"] != "kill" || e["MemoryMax"] != n["MemoryMax"] || e["MemoryHigh"] != n["MemoryHigh"] {
		t.Errorf("nix-eval.slice: %+v, nix-daemon: %+v", e, n)
	}
	for _, u := range coreUnits {
		if v := sd.props[u]["MemoryMin"]; v != "67108864" {
			t.Errorf("%s MemoryMin = %s", u, v)
		}
		if v := sd.props[u]["ManagedOOMMemoryPressure"]; v != "auto" {
			t.Errorf("%s may be killed by oomd: %s", u, v)
		}
	}
	if v := sd.props[machineSlice]["ManagedOOMMemoryPressure"]; v != "auto" {
		t.Errorf("machine.slice may be killed by oomd: %s", v)
	}
	if sd.props[oomdService]["ActiveState"] != "active" {
		t.Error("systemd-oomd not started")
	}
	if c, _ := os.ReadFile(h.paths.Journald); string(c) != "[Journal]\nSyncIntervalSec=15m\n" {
		t.Errorf("journald drop-in: %q", c)
	}

	// A sweep over an applied host changes nothing.
	sets := sd.count("set-property")
	writes := 0
	s.write = func(p, v string) error { writes++; return kernelWrite(p, v) }
	s.mu.Lock()
	s.applyLocked(ctx)
	s.mu.Unlock()
	if writes != 0 || sd.count("set-property") != sets || h.mkswaps != 1 {
		t.Errorf("sweep: %d writes, %d set-property", writes, sd.count("set-property")-sets)
	}

	// Minimal puts back the boot values, the ratios included.
	s.write = kernelWrite
	got, err = s.Set(ctx, MemoryProfileSettings{Profile: Minimal})
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{
		"proc/sys/vm/swappiness": "60", "proc/sys/vm/page-cluster": "3", "proc/sys/vm/vfs_cache_pressure": "100",
		"proc/sys/vm/dirty_ratio": "20", "proc/sys/vm/dirty_background_ratio": "10", "proc/sys/vm/dirty_bytes": "0",
		"zswap/enabled": "Y",
	} {
		if g := h.get(rel); g != want {
			t.Errorf("minimal: %s = %q, want %q", rel, g, want)
		}
	}
	if swapsHas(h.paths.Proc, zramDev) {
		t.Error("minimal: zram0 still swap")
	}
	if sd.props[machineSlice]["MemoryLow"] != "0" || sd.props[backupSlice]["MemoryHigh"] != "infinity" ||
		sd.props[backupSlice]["ManagedOOMMemoryPressure"] != "auto" || sd.props[nixDaemon]["MemoryHigh"] != "3G" ||
		sd.props["homelab-daemon.service"]["MemoryMin"] != "0" {
		t.Errorf("minimal: units %+v %+v", sd.props[backupSlice], sd.props[machineSlice])
	}
	if sd.props[oomdService]["ActiveState"] != "inactive" {
		t.Error("minimal: systemd-oomd still runs")
	}
	if _, err := os.Stat(h.paths.Journald); !os.IsNotExist(err) {
		t.Errorf("minimal: journald drop-in left: %v", err)
	}
	for _, tu := range got.Tunables {
		if tu.State != MemBoot {
			t.Errorf("minimal: %+v", tu)
		}
	}
}

func TestMinimalOnAFreshHostWritesNothing(t *testing.T) {
	h := newFakeHost(t, 16*gib)
	sd := newFakeSystemd()
	s := h.service(t, sd, Options{})
	writes := 0
	s.write = func(p, v string) error { writes++; return kernelWrite(p, v) }
	if _, err := s.Set(context.Background(), MemoryProfileSettings{Profile: Minimal}); err != nil {
		t.Fatal(err)
	}
	if writes != 0 || sd.count("set-property") != 0 || sd.count("start") != 0 || sd.count("try-reload-or-restart") != 0 {
		t.Errorf("minimal changed a fresh host: %d writes, calls %v", writes, sd.calls)
	}
	if _, err := os.Stat(filepath.Join(h.paths.Block, "zram0")); err == nil {
		t.Error("minimal loaded zram")
	}
}

func TestGenerousOnASmallHost(t *testing.T) {
	h := newFakeHost(t, 8*gib)
	sd := newFakeSystemd()
	s := h.service(t, sd, Options{})
	got, err := s.Set(context.Background(), MemoryProfileSettings{Profile: Generous})
	if err != nil {
		t.Fatal(err)
	}
	ts := byName(got.Tunables)
	if h.get("proc/sys/vm/swappiness") != "150" || h.get("bcachefs/uuid1/options/btree_cache_shrinker_seeks") != "8" {
		t.Errorf("generous: swappiness %s, seeks %s", h.get("proc/sys/vm/swappiness"), h.get("bcachefs/uuid1/options/btree_cache_shrinker_seeks"))
	}
	// 8 GiB: no byte dirty limits; zram is half of RAM, its limit a quarter.
	if ts["dirty_bytes"].State != MemSkipped || h.get("proc/sys/vm/dirty_ratio") != "20" {
		t.Errorf("dirty on 8 GiB: %+v", ts["dirty_bytes"])
	}
	if h.get("block/zram0/disksize") != "4294967296" || h.get("block/zram0/mem_limit") != "2147483648" {
		t.Errorf("zram on 8 GiB: %s %s", h.get("block/zram0/disksize"), h.get("block/zram0/mem_limit"))
	}
	if c, _ := os.ReadFile(h.paths.Journald); string(c) != "[Journal]\nSyncIntervalSec=30m\n" {
		t.Errorf("journald drop-in: %q", c)
	}
	// 8 GiB less 35% and the 2 GiB floor leaves 3.2 GiB to preload into.
	if p := ts["preload"]; p.State != MemSet || got.Spare.Spare <= 0 {
		t.Errorf("preload: %+v spare %+v", p, got.Spare)
	}
}

func TestForeignZramIsLeftAlone(t *testing.T) {
	h := newFakeHost(t, 16*gib)
	h.zramOps().load(context.Background())
	h.write("proc/swaps", "Filename\tType\tSize\tUsed\tPriority\n/dev/zram0 partition 100 0 5")
	sd := newFakeSystemd()
	s := h.service(t, sd, Options{})
	got, _ := s.Set(context.Background(), MemoryProfileSettings{Profile: Balanced})
	if z := byName(got.Tunables)["zram"]; z.State != MemSkipped {
		t.Errorf("foreign zram: %+v", z)
	}
	s.Set(context.Background(), MemoryProfileSettings{Profile: Minimal})
	if !swapsHas(h.paths.Proc, zramDev) {
		t.Error("minimal took down a zram0 it did not set up")
	}
}

func TestBackOff(t *testing.T) {
	h := newFakeHost(t, 16*gib)
	sd := newFakeSystemd()
	shrinks := 0
	s := h.service(t, sd, Options{ShrinkBtree: func() error { shrinks++; return nil }})
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	if _, err := s.Set(ctx, MemoryProfileSettings{Profile: Generous}); err != nil {
		t.Fatal(err)
	}
	check := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		changed := s.checkPressureLocked()
		if changed {
			s.applyLocked(ctx)
		}
		return changed
	}
	// Memory is fine: nothing moves.
	if check() || s.BackedOff() {
		t.Fatal("backed off with memory fine")
	}
	// MemAvailable under 15% of 16 GiB, and a btree cache over a tenth of
	// RAM: back off, tighten backups, shrink once.
	h.meminfo(16*gib, 2*gib, 8*gib, 0, 0)
	h.write("bcachefs/uuid1/internal/btree_cache", "live: 2.0G (8000)")
	stop := &atomic.Bool{}
	s.stopPreload = stop
	if !check() || !s.BackedOff() {
		t.Fatal("did not back off")
	}
	if !stop.Load() {
		t.Error("the preload goes on")
	}
	if shrinks != 1 || sd.props[backupSlice]["MemoryHigh"] != "536870912" {
		t.Errorf("shrinks %d, backup.slice MemoryHigh %s", shrinks, sd.props[backupSlice]["MemoryHigh"])
	}
	st, _ := s.Status(ctx)
	if st.Pressure != PressureBackedOff || byName(st.Tunables)["backup_limit"].State != MemBackedOff || byName(st.Tunables)["preload"].State != MemBackedOff {
		t.Errorf("status: %+v", st)
	}
	check()
	if shrinks != 1 {
		t.Errorf("shrank %d times in one episode", shrinks)
	}
	// Fine again: the back-off holds for 5 minutes.
	h.meminfo(16*gib, 10*gib, 4*gib, 0, 0)
	check()
	now = now.Add(4 * time.Minute)
	if check() || !s.BackedOff() {
		t.Fatal("back-off ended before 5 minutes")
	}
	now = now.Add(time.Minute)
	if !check() || s.BackedOff() {
		t.Fatal("back-off did not end")
	}
	if sd.props[backupSlice]["MemoryHigh"] != "2147483648" {
		t.Errorf("backup.slice MemoryHigh after: %s", sd.props[backupSlice]["MemoryHigh"])
	}
	// Pressure alone counts too.
	h.write("proc/pressure/memory", "some avg10=9.00 avg60=6.00 avg300=2.00 total=1")
	if !check() {
		t.Error("PSI did not back off")
	}
}

func TestZramFull(t *testing.T) {
	if !zramFull(MemoryZram{Active: true, MemLimit: 100, MemUsed: 61}) || zramFull(MemoryZram{Active: true, MemLimit: 100, MemUsed: 60}) ||
		zramFull(MemoryZram{Active: true, MemUsed: 99}) {
		t.Error("zramFull")
	}
}

func TestServiceRefusesWhatItCannotDo(t *testing.T) {
	h := newFakeHost(t, 16*gib)
	st, _ := storetest.Open(t)
	s := New(h.paths, st, true, Options{Runner: newFakeSystemd().runner()}, quiet())
	if _, err := s.Set(context.Background(), MemoryProfileSettings{Profile: "max"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad profile: %v", err)
	}
	nix := New(h.paths, st, false, Options{Runner: newFakeSystemd().runner()}, quiet())
	if _, err := nix.Set(context.Background(), MemoryProfileSettings{Profile: Balanced}); !errors.Is(err, ErrManaged) {
		t.Errorf("NixOS host: %v", err)
	}
	got, err := nix.Status(context.Background())
	if err != nil || !got.ReadOnly || got.Profile != Balanced || len(got.Tunables) != 0 || got.Spare.Total != 16*gib {
		t.Errorf("NixOS status: %+v %v", got, err)
	}
	if nix.StackJournald() != "[Journal]\n" {
		t.Errorf("NixOS stack journald: %q", nix.StackJournald())
	}
}

func TestSettingIsKept(t *testing.T) {
	h := newFakeHost(t, 16*gib)
	st, _ := storetest.Open(t)
	sd := newFakeSystemd()
	s := New(h.paths, st, true, Options{Runner: sd.runner()}, quiet())
	s.ops = h.zramOps()
	journals := 0
	s.opt.OnJournald = func(context.Context) { journals++ }
	if _, err := s.Set(context.Background(), MemoryProfileSettings{Profile: Generous}); err != nil {
		t.Fatal(err)
	}
	if journals != 1 || s.StackJournald() != "[Journal]\nSyncIntervalSec=30m\n" {
		t.Errorf("stacks told %d times: %q", journals, s.StackJournald())
	}
	again := New(h.paths, st, true, Options{Runner: sd.runner()}, quiet())
	if got, _ := again.Status(context.Background()); got.Profile != Generous {
		t.Errorf("reloaded: %s", got.Profile)
	}
}

func TestPreloadTargetsAndBudget(t *testing.T) {
	h := newFakeHost(t, 16*gib)
	h.write("usr/bin/homelab", strings.Repeat("x", 100))
	h.write("usr/share/dash/index.html", strings.Repeat("y", 50))
	h.write("usr/share/dash/app.js", strings.Repeat("z", 5000))
	h.paths.Core = []string{filepath.Join(h.root, "usr/bin/homelab"), filepath.Join(h.root, "usr/share/dash"), filepath.Join(h.root, "missing")}
	h.write("cgroup/machine.slice/immich.scope/payload/cgroup.procs", "42\n43")
	h.write("proc/42/maps", strings.Join([]string{
		"55d0-55d1 r--p 00000000 00:20 1 /nix/store/abc-node/bin/node",
		"55d1-55d2 r-xp 00001000 00:20 1 /nix/store/abc-node/bin/node",
		"7f00-7f01 r-xp 00000000 00:20 2 /nix/store/def-glibc/lib/libc.so.6",
		"7f02-7f03 rw-p 00000000 00:00 0 [heap]",
		"7f04-7f05 r-xp 00000000 00:20 3 /var/lib/x.so",
	}, "\n"))
	h.write("proc/43/maps", "7f00-7f01 r-xp 00000000 00:20 2 /nix/store/def-glibc/lib/libc.so.6")
	got := h.paths.preloadTargets()
	want := []string{
		filepath.Join(h.root, "usr/bin/homelab"), filepath.Join(h.root, "usr/share/dash/app.js"), filepath.Join(h.root, "usr/share/dash/index.html"),
		"/nix/store/abc-node/bin/node", "/nix/store/def-glibc/lib/libc.so.6",
	}
	if !slices.Equal(got, want) {
		t.Errorf("targets:\n%v\nwant\n%v", got, want)
	}

	var stop atomic.Bool
	r := warm(context.Background(), got[:3], 200, &stop)
	// Each file holds a newline too: 101 and 51 bytes fit, 5001 does not.
	if r.files != 2 || r.bytes != 152 || r.stopped {
		t.Errorf("budget: %+v", r)
	}
	stop.Store(true)
	if r := warm(context.Background(), got[:3], 1<<20, &stop); !r.stopped || r.files != 0 {
		t.Errorf("stopped: %+v", r)
	}
}

func TestParse(t *testing.T) {
	for in, want := range map[string]int64{"284M": 284 * mib, "36.0M": 36 * mib, "1.5G": 3 * gib / 2, "0": 0, "12k": 12 * kib} {
		if got := parseSize(in); got != want {
			t.Errorf("parseSize(%q) = %d, want %d", in, got, want)
		}
	}
	h := newFakeHost(t, 16*gib)
	if got := btreeCacheLive(h.paths.Bcachefs); got != 284*mib {
		t.Errorf("btree cache: %d", got)
	}
	p, ok := readPSI(filepath.Join(h.paths.Proc, "pressure", "memory"))
	if !ok || p.avg60 != 0 {
		t.Errorf("psi: %+v %v", p, ok)
	}
	if v := bootValue("ManagedOOMMemoryPressureLimit", "0"); v != "0%" {
		t.Errorf("bootValue: %s", v)
	}
	if stacksLow(16*gib, 7*gib) != 8*gib || stacksLow(16*gib, 12*gib) != (16*gib*60/100)-(16*gib*60/100)%(64*mib) {
		t.Error("stacksLow")
	}
	if backupHigh(4*gib) != gib || backupHigh(64*gib) != 2*gib || nixMax(16*gib, 0) != 2*gib || nixMax(16*gib, 20*gib) != 16*gib*60/100 {
		t.Error("limits")
	}
}

// TestRunnerKnowsTheModule: cmdrunner panics on a caller module it does
// not list, which took the daemon down at its first command.
func TestRunnerKnowsTheModule(t *testing.T) {
	cmdrunner.New(module, "true")
}

func TestBuildGate(t *testing.T) {
	m := meminfo{Total: 16 * gib, Available: 6 * gib}
	if ok, why := buildGate(m, psi{}, MemoryZram{}); !ok {
		t.Errorf("open gate shut: %s", why)
	}
	for _, c := range []struct {
		name string
		m    meminfo
		p    psi
		z    MemoryZram
	}{
		{"under 4 GiB", meminfo{Total: 8 * gib, Available: 4*gib - 1}, psi{}, MemoryZram{}},
		{"under a quarter", meminfo{Total: 64 * gib, Available: 15 * gib}, psi{}, MemoryZram{}},
		{"stalls", m, psi{avg60: 5}, MemoryZram{}},
		{"zram half full", m, psi{}, MemoryZram{Active: true, MemLimit: 100, MemUsed: 50}},
	} {
		if ok, why := buildGate(c.m, c.p, c.z); ok || why == "" {
			t.Errorf("%s: gate open", c.name)
		}
	}
}

func TestScratchCaps(t *testing.T) {
	for _, c := range []struct {
		prof         MemoryProfile
		total, spare int64
		want         int64
	}{
		{Generous, 16 * gib, 4 * gib, 2 * gib},
		{Generous, 32 * gib, 17 * gib, 8 * gib},
		{Balanced, 16 * gib, 4 * gib, gib},
		{Balanced, 16 * gib, 3*gib - 1, 0},
		{Minimal, 64 * gib, 36 * gib, 0},
	} {
		if got := stackScratchCap(c.prof, c.total, c.spare); got != c.want {
			t.Errorf("stackScratchCap(%s, %s, %s) = %s, want %s", c.prof, human(c.total), human(c.spare), human(got), human(c.want))
		}
	}
	if got := buildCap(16*gib, 4*gib+gib/2); got != 2*gib+gib/4 {
		t.Errorf("buildCap = %s", human(got))
	}
}

// fakeMounts keeps the build tmpfs in a map.
type fakeMounts struct {
	at       map[string]int64
	mounts   int
	unmounts int
	fail     error
}

func (f *fakeMounts) ops() mountOps {
	return mountOps{
		mount: func(dir string, size int64) error {
			if f.fail != nil {
				return f.fail
			}
			f.mounts++
			f.at[dir] = size
			return nil
		},
		unmount: func(dir string) error { f.unmounts++; delete(f.at, dir); return nil },
		mounted: func(dir string) bool { _, ok := f.at[dir]; return ok },
	}
}

func TestBuildScratchIsLentOnlyWhenRAMAllows(t *testing.T) {
	h := newFakeHost(t, 16*gib)
	h.paths.Builds = filepath.Join(h.root, "run", "builds")
	s := h.service(t, newFakeSystemd(), Options{})
	fm := &fakeMounts{at: map[string]int64{}}
	s.mounts = fm.ops()
	s.settings.Profile, s.loaded = Generous, true
	s.spare = MemorySpare{Total: 16 * gib, Spare: 4*gib + gib/2}
	h.meminfo(16*gib, 9*gib, gib, 0, 0)

	dir, _, rel1 := s.BuildScratch()
	if dir != h.paths.Builds || fm.at[dir] != 2*gib+gib/4 {
		t.Fatalf("first lease %q, mounts %v", dir, fm.at)
	}
	dir2, _, rel2 := s.BuildScratch()
	if dir2 != dir || fm.mounts != 1 {
		t.Errorf("second lease %q mounted %d times", dir2, fm.mounts)
	}
	rel1()
	rel1()
	if fm.unmounts != 0 {
		t.Error("unmounted while a build still uses it")
	}
	rel2()
	if fm.unmounts != 1 || len(fm.at) != 0 {
		t.Errorf("unmounts %d, left %v", fm.unmounts, fm.at)
	}

	for _, c := range []struct {
		name string
		set  func()
		why  string
	}{
		{"balanced", func() { s.settings.Profile = Balanced }, ""},
		{"little spare", func() { s.spare.Spare = 3 * gib }, "spare RAM under 4.0G"},
		{"backed off", func() { s.backedOff = true }, "memory backed off"},
		{"gate shut", func() { h.meminfo(16*gib, 3*gib, gib, 0, 0) }, "available memory under 4.0G"},
		{"mount fails", func() { fm.fail = errors.New("EPERM") }, "tmpfs not mounted"},
	} {
		s.settings.Profile, s.spare.Spare, s.backedOff, fm.fail = Generous, 4*gib+gib/2, false, nil
		h.meminfo(16*gib, 9*gib, gib, 0, 0)
		c.set()
		dir, why, rel := s.BuildScratch()
		rel()
		if dir != "" || why != c.why {
			t.Errorf("%s: %q, %q", c.name, dir, why)
		}
	}
	if fm.mounts != 1 {
		t.Errorf("mounted %d times", fm.mounts)
	}

	// A tmpfs a stopped daemon left is unmounted at the start.
	fm.at[h.paths.Builds] = gib
	s.clearBuildsLocked()
	if len(fm.at) != 0 {
		t.Errorf("stale mount kept: %v", fm.at)
	}

	nix := New(h.paths, nil, false, Options{Runner: newFakeSystemd().runner()}, quiet())
	if d, _, _ := nix.BuildScratch(); d != "" || nix.StackScratch() != 0 {
		t.Error("a NixOS host lends RAM")
	}
}

func TestStackScratchAndItsTunables(t *testing.T) {
	h := newFakeHost(t, 16*gib)
	s := h.service(t, newFakeSystemd(), Options{})
	s.loaded = true
	s.spare = MemorySpare{Total: 16 * gib, Spare: 4 * gib}
	for _, c := range []struct {
		prof       MemoryProfile
		backed     bool
		want       int64
		build, stk MemoryTunableState
	}{
		{Minimal, false, 0, MemBoot, MemBoot},
		{Balanced, false, gib, MemBoot, MemSet},
		{Generous, false, 2 * gib, MemSet, MemSet},
		{Generous, true, 0, MemBackedOff, MemBackedOff},
	} {
		s.settings.Profile, s.backedOff = c.prof, c.backed
		if got := s.StackScratch(); got != c.want {
			t.Errorf("%s backed off %v: %s", c.prof, c.backed, human(got))
		}
		ts := byName(s.scratchTunables())
		if ts["build_scratch"].State != c.build || ts["stack_scratch"].State != c.stk {
			t.Errorf("%s backed off %v: %+v", c.prof, c.backed, ts)
		}
	}
	s.settings.Profile, s.backedOff = Balanced, false
	s.spare.Spare = 2 * gib
	if st := byName(s.scratchTunables())["stack_scratch"]; st.State != MemSkipped || st.Detail != "spare RAM under 3.0G" {
		t.Errorf("little spare: %+v", st)
	}
}

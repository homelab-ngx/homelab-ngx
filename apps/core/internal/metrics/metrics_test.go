package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// fakeHost is a /proc, cgroup and /sys tree in a temp dir.
type fakeHost struct {
	t     *testing.T
	paths Paths
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	root := t.TempDir()
	h := &fakeHost{t: t, paths: Paths{
		Proc: filepath.Join(root, "proc"), Cgroup: filepath.Join(root, "cg"),
		Machines: filepath.Join(root, "cg", "machine.slice"), Net: filepath.Join(root, "net"),
		Services: filepath.Join(root, "cg", "system.slice"),
		Init:     filepath.Join(root, "cg", "init.scope"), Sessions: filepath.Join(root, "cg", "user.slice"),
		Backups: filepath.Join(root, "cg", "backup.slice"),
		Hwmon:   filepath.Join(root, "hwmon"), DevBlock: filepath.Join(root, "block"),
		Powercap: filepath.Join(root, "powercap"),
	}}
	h.write("proc/stat", "cpu  1 2 3\ncpu0 1 2 3\ncpu1 1 2 3\ncpu2 1 2 3\ncpu3 1 2 3\nbtime 1700000000\n")
	// Disks: sda is real, zram0 is not, nvme0n1p1 is a partition.
	h.mkdir("block/8:0/device")
	h.mkdir("block/253:0")
	h.mkdir("block/259:1/device")
	h.write("block/259:1/partition", "1\n")
	h.mkdir("net/eth0/device")
	h.mkdir("net/lo")
	h.write("hwmon/hwmon0/name", "nvme\n")
	h.write("hwmon/hwmon0/temp1_input", "41850\n")
	h.write("hwmon/hwmon1/name", "coretemp\n")
	h.write("hwmon/hwmon1/temp1_label", "Core 0\n")
	h.write("hwmon/hwmon1/temp1_input", "90000\n")
	h.write("hwmon/hwmon1/temp2_label", "Package id 0\n")
	h.write("hwmon/hwmon1/temp2_input", "55000\n")
	return h
}

func (h *fakeHost) path(rel string) string {
	return filepath.Join(filepath.Dir(h.paths.Proc), rel)
}

func (h *fakeHost) mkdir(rel string) {
	h.t.Helper()
	if err := os.MkdirAll(h.path(rel), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHost) write(rel, body string) {
	h.t.Helper()
	h.mkdir(filepath.Dir(rel))
	if err := os.WriteFile(h.path(rel), []byte(body), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// state sets every counter. Units are µs for CPU and pressure, bytes for
// the rest.
type state struct {
	hostCPU, hostPSI, hostDisk, hostNet uint64
	memAvailKB                          uint64
	stackCPU, stackPSI, stackDisk       uint64
	stackMem, stackInactive             uint64
	vethRx, vethTx                      uint64 // host end
	unitCPU, unitMem                    uint64
	// The parts of core. svcVmalloc stands for the btree cache the daemon,
	// inside system.slice, was charged for.
	svcCPU, svcDisk, svcMem, svcVmalloc uint64
	sessCPU, sessMem                    uint64
	// backup.slice: backup runs, counted with the services.
	bakCPU, bakDisk uint64
}

func (h *fakeHost) set(s state) {
	psi := func(v uint64) string {
		return fmt.Sprintf("some avg10=0.00 avg60=0.00 avg300=0.00 total=%d\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n", v)
	}
	h.write("cg/cpu.stat", fmt.Sprintf("usage_usec %d\nuser_usec 1\n", s.hostCPU))
	for _, f := range []string{"cpu", "memory", "io"} {
		h.write("cg/"+f+".pressure", psi(s.hostPSI))
	}
	h.write("cg/io.stat", fmt.Sprintf("253:0 rbytes=999999 wbytes=999999\n8:0 rbytes=%d wbytes=%d rios=1\n259:0 rbytes=0 wbytes=0\n", s.hostDisk, 2*s.hostDisk))
	h.write("proc/meminfo", fmt.Sprintf("MemTotal:       16000000 kB\nMemFree:  1 kB\nMemAvailable:   %d kB\n", s.memAvailKB))
	h.write("proc/net/dev", fmt.Sprintf("Inter-|   Receive\n face |bytes packets errs drop fifo frame compressed multicast|bytes\n"+
		"    lo: 5000 0 0 0 0 0 0 0 5000 0 0 0 0 0 0 0\n eth0: %d 0 0 0 0 0 0 0 %d 0 0 0 0 0 0 0\n", s.hostNet, s.hostNet/2))

	scope := "cg/machine.slice/immich.scope/"
	h.write(scope+"cpu.stat", fmt.Sprintf("usage_usec %d\n", s.stackCPU))
	h.write(scope+"memory.current", fmt.Sprintf("%d\n", s.stackMem))
	h.write(scope+"memory.stat", fmt.Sprintf("anon 1\ninactive_file %d\n", s.stackInactive))
	for _, f := range []string{"cpu", "memory", "io"} {
		h.write(scope+f+".pressure", psi(s.stackPSI))
	}
	h.write(scope+"io.stat", fmt.Sprintf("8:0 rbytes=%d wbytes=0\n", s.stackDisk))
	h.write("net/ve-immich/statistics/rx_bytes", fmt.Sprintf("%d\n", s.vethRx))
	h.write("net/ve-immich/statistics/tx_bytes", fmt.Sprintf("%d\n", s.vethTx))
	unit := scope + "payload/system.slice/immich-server.service/"
	h.write(unit+"cpu.stat", fmt.Sprintf("usage_usec %d\n", s.unitCPU))
	h.write(unit+"memory.current", fmt.Sprintf("%d\n", s.unitMem))

	cgroup := func(dir string, cpu, mem, vmalloc, disk uint64) {
		h.write(dir+"cpu.stat", fmt.Sprintf("usage_usec %d\n", cpu))
		h.write(dir+"memory.current", fmt.Sprintf("%d\n", mem))
		h.write(dir+"memory.stat", fmt.Sprintf("anon 1\ninactive_file 0\nvmalloc %d\n", vmalloc))
		h.write(dir+"io.stat", fmt.Sprintf("8:0 rbytes=%d wbytes=0\n", disk))
	}
	cgroup("cg/system.slice/", s.svcCPU, s.svcMem, s.svcVmalloc, s.svcDisk)
	cgroup("cg/init.scope/", 0, 0, 0, 0)
	cgroup("cg/user.slice/", s.sessCPU, s.sessMem, 0, 0)
	cgroup("cg/backup.slice/", s.bakCPU, 0, 0, s.bakDisk)
}

type oneStack struct{}

func (oneStack) Scopes(context.Context) []Scope {
	return []Scope{{Name: "immich", Iface: "ve-immich", Units: []string{"immich-server.service"}}, {Name: "stopped"}}
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.01*math.Max(1, math.Abs(want)) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestTickTurnsCountersIntoRates(t *testing.T) {
	t.Parallel()
	h := newFakeHost(t)
	m := New(h.paths, oneStack{}, nil, nil)
	now := time.Unix(1_700_000_000, 0)
	m.now = func() time.Time { return now }
	m.SetWall(func() (float64, bool) { return 14.5, true })
	ctx := context.Background()

	h.set(state{memAvailKB: 12000000, stackMem: 1000, unitMem: 100})
	h.write("powercap/intel-rapl:0/energy_uj", "1000000\n")
	h.write("powercap/intel-rapl:0:0/energy_uj", "500000\n")
	m.tick(ctx)
	if len(m.ring) != 0 || m.Usage("immich") != nil {
		t.Fatal("the first reading has no rates")
	}

	now = now.Add(2 * time.Second)
	h.set(state{
		hostCPU: 4_000_000, hostPSI: 200_000, hostDisk: 2000, hostNet: 4000, memAvailKB: 12000000,
		stackCPU: 1_000_000, stackPSI: 1_000_000, stackDisk: 500, stackMem: 3000, stackInactive: 1000,
		vethRx: 600, vethTx: 200, unitCPU: 500_000, unitMem: 600,
		svcCPU: 1_200_000, svcDisk: 400, svcMem: 3e9, svcVmalloc: 1.5e9,
		sessCPU: 800_000, sessMem: 1e9,
		bakCPU: 400_000, bakDisk: 100,
	})
	h.write("powercap/intel-rapl:0/energy_uj", "5000000\n")
	m.tick(ctx)
	if len(m.ring) != 1 {
		t.Fatalf("ring has %d samples", len(m.ring))
	}
	s := m.ring[0]
	// 4 core-seconds over 2 s on 4 cores is half the machine.
	near(t, "host cpu", s.host[figCPU], 50)
	near(t, "host memory", s.host[figMemory], 4000000*1024)
	near(t, "host pressure", s.host[figPressureIO], 10)
	near(t, "host disk read (zram left out)", s.host[figDiskRead], 1000)
	near(t, "host disk write", s.host[figDiskWrite], 2000)
	near(t, "host net rx (lo left out)", s.host[figNetRx], 2000)
	near(t, "cpu temp", s.host[figTempCPU], 55)
	near(t, "disk temp", s.host[figTempDisk], 41.85)
	near(t, "cpu package power (its parts left out)", s.host[figPowerCPU], 2)
	near(t, "the power meter", s.host[figPowerWall], 14.5)

	st, ok := s.stacks["immich"]
	if !ok {
		t.Fatal("no immich point")
	}
	if _, ok := s.stacks["stopped"]; ok {
		t.Error("a stack without a cgroup has a point")
	}
	near(t, "stack cpu", st[figCPU], 12.5)
	near(t, "stack memory less inactive_file", st[figMemory], 2000)
	near(t, "stack pressure", st[figPressureCPU], 50)
	near(t, "stack disk", st[figDiskRead], 250)
	near(t, "stack rx is the host end's tx", st[figNetRx], 100)
	near(t, "stack tx is the host end's rx", st[figNetTx], 300)
	if !math.IsNaN(st[figTempCPU]) {
		t.Error("a stack has a temperature")
	}

	// system.slice 15% (the daemon among it) and backup.slice 5% are the
	// services' 20%; sessions 10%; the kernel is the 7.5% left of the host's
	// 50% after the stack's 12.5%.
	svc, sess, kernel := s.parts[partServices], s.parts[partSessions], s.parts[partKernel]
	near(t, "services cpu (backups included)", svc[figCPU], 20)
	near(t, "sessions cpu", sess[figCPU], 10)
	near(t, "kernel cpu", kernel[figCPU], 7.5)
	// The 1.5 GB of vmalloc (btree cache the daemon was charged for) is the kernel's.
	near(t, "services memory less vmalloc", svc[figMemory], 1.5e9)
	near(t, "sessions memory", sess[figMemory], 1e9)
	near(t, "kernel memory", kernel[figMemory], 4000000*1024-2000-2.5e9)
	near(t, "services disk (backups included)", svc[figDiskRead], 250)
	near(t, "kernel disk", kernel[figDiskRead], 500)
	for i, p := range s.parts {
		if !math.IsNaN(p[figPressureCPU]) || !math.IsNaN(p[figNetRx]) {
			t.Errorf("part %s has pressure or network", partScopes[i])
		}
	}

	if u := m.Usage("immich"); u == nil || math.Abs(float64(u.CpuPercent)-50) > 0.1 || u.MemoryBytes != 2000 {
		t.Errorf("stack usage = %+v (top-style: half a core is 50)", u)
	}
	if u := m.Usage("immich/immich-server.service"); u == nil || math.Abs(float64(u.CpuPercent)-25) > 0.1 || u.MemoryBytes != 600 {
		t.Errorf("unit usage = %+v", u)
	}
}

func TestMinutesAreStoredAndReadBack(t *testing.T) {
	t.Parallel()
	h := newFakeHost(t)
	ctx := context.Background()
	db, err := OpenDB(ctx, filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := New(h.paths, oneStack{}, db, nil)
	start := time.Now().Truncate(time.Minute).Add(-5 * time.Minute)
	now := start.Add(54 * time.Second) // ticks at :54 :56 :58 and :00 of the next minute
	m.now = func() time.Time { return now }

	// 10% then 30% of the machine in the first minute, 20% in the next.
	var cpu uint64
	for _, pct := range []uint64{0, 10, 30, 20} {
		cpu += pct * 80_000 // pct% of 4 cores over 2 s
		h.set(state{hostCPU: cpu, memAvailKB: 12000000, stackCPU: cpu / 2, stackMem: 1000, sessCPU: cpu / 4})
		m.tick(ctx)
		now = now.Add(2 * time.Second)
	}
	m.flushMinute(ctx)
	// Rows of an older layout's parts are skipped.
	old := emptyPoint()
	old[figCPU] = 99
	if err := db.write(ctx, start, map[string]point{"@core": old, "@daemon": old}, ""); err != nil {
		t.Fatal(err)
	}

	f, err := m.History(ctx, Range24h)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.At) != 2 || f.At[0] != start.Unix() || f.Step != 60 {
		t.Fatalf("at = %v step %d", f.At, f.Step)
	}
	near(t, "first minute's average", float64(f.Host.CPU[0]), 20)
	near(t, "first minute's highest", float64(f.Host.CPUMax[0]), 30)
	near(t, "second minute", float64(f.Host.CPU[1]), 20)
	if _, ok := f.Stacks["immich"]; !ok {
		t.Errorf("no immich in history: %v", f.Stacks)
	}
	if len(f.Stacks) != 1 {
		t.Errorf("an old part reads as a stack: %v", f.Stacks)
	}
	near(t, "sessions are stored", float64(f.Sessions.CPU[0]), 5)
	near(t, "the kernel is stored", float64(f.Kernel.CPU[0]), 5)

	// A restart fills the live ring from the stored minutes.
	m2 := New(h.paths, oneStack{}, db, nil)
	m2.now = func() time.Time { return now }
	m2.seed(ctx)
	snap, _, cancel := m2.Subscribe()
	cancel()
	if len(snap.At) != 2 || snap.Host.CPUMax != nil {
		t.Errorf("seeded snapshot = %+v", snap.At)
	}

	if err := db.prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	if f, _ := m.History(ctx, Range24h); len(f.At) != 0 {
		t.Errorf("pruned history still has %v", f.At)
	}
}

func TestSubscribersGetEverySample(t *testing.T) {
	t.Parallel()
	h := newFakeHost(t)
	m := New(h.paths, nil, nil, nil)
	now := time.Unix(1_700_000_000, 0)
	m.now = func() time.Time { return now }
	ctx := context.Background()
	h.set(state{memAvailKB: 1})
	m.tick(ctx)
	_, ch, cancel := m.Subscribe()
	defer cancel()
	now = now.Add(2 * time.Second)
	h.set(state{hostCPU: 80_000, memAvailKB: 1})
	m.tick(ctx)
	select {
	case s := <-ch:
		near(t, "sample cpu", s.host[figCPU], 1)
	default:
		t.Fatal("no sample")
	}
}

func TestNumIsRoundedAndNullable(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal([]Num{Num(nan), 12.345, 3})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "[null,12.3,3]" {
		t.Errorf("json = %s", b)
	}
}

func TestRAPLWraps(t *testing.T) {
	got := watts(rapl{uj: 900, wrap: 1000, ok: true}, rapl{uj: 100, wrap: 1000, ok: true}, 1)
	near(t, "watts across the wrap", got, 200e-6)
	if !math.IsNaN(watts(rapl{}, rapl{uj: 1, ok: true}, 1)) {
		t.Error("watts without a first reading")
	}
}

// TestOpenDBAddsColumns opens a metrics.db made before power_cpu,
// power_wall and profile.
func TestOpenDBAddsColumns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "metrics.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, `CREATE TABLE metrics_minute (
  scope TEXT NOT NULL, ts INTEGER NOT NULL,
  cpu REAL, memory REAL, pressure_cpu REAL, pressure_memory REAL, pressure_io REAL,
  disk_read REAL, disk_write REAL, net_rx REAL, net_tx REAL, temp_cpu REAL, temp_disk REAL,
  cpu_max REAL, memory_max REAL,
  PRIMARY KEY (ts, scope)) WITHOUT ROWID`); err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, "INSERT INTO metrics_minute (scope, ts, cpu) VALUES (?, 60, 5)", hostScope); err != nil {
		t.Fatal(err)
	}
	old.Close()
	db, err := OpenDB(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, err := db.samples(ctx, time.Unix(0, 0), 60)
	if err != nil || len(got) != 1 || !math.IsNaN(got[0].host[figPowerCPU]) || !math.IsNaN(got[0].host[figPowerWall]) || got[0].host[figCPU] != 5 {
		t.Fatalf("samples: %+v %v", got, err)
	}
	if err := db.write(ctx, time.Unix(120, 0), map[string]point{hostScope: emptyPoint()}, "balanced"); err != nil {
		t.Fatalf("write after the columns were added: %v", err)
	}
}

func TestPowerPerProfile(t *testing.T) {
	ctx := context.Background()
	db, err := OpenDB(ctx, filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Now().Truncate(time.Minute)
	m := New(DefaultPaths(), nil, db, nil)
	m.now = func() time.Time { return now }

	// Two balanced minutes before the range, then in the range: balanced
	// (one busy), power saver, a minute with no profile, balanced again.
	row := func(ago time.Duration, profile string, cpu, wall, pkg float64) {
		t.Helper()
		p := emptyPoint()
		p[figCPU], p[figPowerCPU] = cpu, pkg
		if wall > 0 {
			p[figPowerWall] = wall
		}
		part := emptyPoint()
		part[figCPU] = 1
		if err := db.write(ctx, now.Add(-ago), map[string]point{hostScope: p, partScopes[partServices]: part}, profile); err != nil {
			t.Fatal(err)
		}
	}
	row(25*time.Hour, "balanced", 1, 20, 3)
	row(10*time.Minute, "balanced", 1, 20, 3)
	row(9*time.Minute, "balanced", 50, 40, 15)
	row(8*time.Minute, "power-saver", 1, 14, 1)
	row(7*time.Minute, "power-saver", 2, 0, 1)
	row(6*time.Minute, "", 1, 30, 3)
	row(5*time.Minute, "balanced", 1, 20, 3)

	got, err := m.PowerProfiles(ctx, Range24h, false)
	if err != nil || len(got.Profiles) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	b, ps := got.Profiles[0], got.Profiles[1]
	if b.Profile != "balanced" || b.Minutes != 3 || b.WallMinutes != 3 || ps.Profile != "power-saver" || ps.Minutes != 2 || ps.WallMinutes != 1 {
		t.Errorf("minutes: %+v", got.Profiles)
	}
	near(t, "balanced wall", float64(b.Wall), 80.0/3)
	near(t, "power saver wall (the minute without a reading left out)", float64(ps.Wall), 14)
	near(t, "power saver cpu", float64(ps.CPU), 1)

	idle, _ := m.PowerProfiles(ctx, Range24h, true)
	near(t, "balanced wall, idle only", float64(idle.Profiles[0].Wall), 20)
	if idle.Profiles[0].Minutes != 2 || !idle.IdleOnly {
		t.Errorf("idle only: %+v", idle)
	}

	ch, err := m.ProfileChanges(ctx, Range24h)
	if err != nil {
		t.Fatal(err)
	}
	want := []MetricsProfileChange{{now.Add(-8 * time.Minute).Unix(), "power-saver"}, {now.Add(-5 * time.Minute).Unix(), "balanced"}}
	if !slices.Equal(ch, want) {
		t.Errorf("changes = %v, want %v", ch, want)
	}
}

func TestSwapAndZram(t *testing.T) {
	h := newFakeHost(t)
	h.write("proc/meminfo", "MemTotal: 16000000 kB\nMemAvailable: 8000000 kB\nSwapTotal: 8388604 kB\nSwapFree: 7340028 kB\n")
	h.write("sysblock/zram0/mm_stat", "2147483648 715827882 750000000 4294967296 760000000 0 0 0 0\n")
	h.write("sysblock/loop0/stat", "0\n")
	swap, zram := hostSwap(h.paths.Proc, h.path("sysblock"))
	near(t, "swap", swap, (8388604-7340028)*1024)
	near(t, "zram", zram, 750000000)
	// Without a device zram is 0; without SwapTotal swap is no reading.
	h.write("proc/meminfo", "MemTotal: 16000000 kB\nMemAvailable: 8000000 kB\n")
	swap, zram = hostSwap(h.paths.Proc, h.path("nothing"))
	if !math.IsNaN(swap) || zram != 0 {
		t.Errorf("no swap: %v %v", swap, zram)
	}
}

func TestHostMemoryQuantile(t *testing.T) {
	ctx := context.Background()
	m := New(DefaultPaths(), nil, nil, nil)
	if v, n, err := m.HostMemoryQuantile(ctx, time.Hour, 0.95); v != 0 || n != 0 || err != nil {
		t.Errorf("without metrics.db: %v %d %v", v, n, err)
	}
	db, err := OpenDB(ctx, filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Now().Truncate(time.Minute)
	m = New(DefaultPaths(), nil, db, nil)
	m.now = func() time.Time { return now }
	// 100 minutes of 1..100 GB, and one older minute out of the span.
	for i := 1; i <= 101; i++ {
		p := emptyPoint()
		p[figMemory] = float64(i) * 1e9
		if err := db.write(ctx, now.Add(-time.Duration(i)*time.Minute), map[string]point{hostScope: p}, ""); err != nil {
			t.Fatal(err)
		}
	}
	v, n, err := m.HostMemoryQuantile(ctx, 100*time.Minute, 0.95)
	if err != nil || n != 100 {
		t.Fatalf("%v %d %v", v, n, err)
	}
	near(t, "p95", v, 95e9)
}

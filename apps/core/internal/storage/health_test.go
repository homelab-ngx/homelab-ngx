package storage

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/notifications"
)

// problemSink keeps what the last reconcile left open, by key.
type problemSink struct {
	mu    sync.Mutex
	open  map[string]notifications.Problem
	calls int
}

func (p *problemSink) Reconcile(_ context.Context, scope string, current []notifications.Problem) (notifications.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	for k := range p.open {
		if strings.HasPrefix(k, scope) {
			delete(p.open, k)
		}
	}
	for _, c := range current {
		if !strings.HasPrefix(c.Key, scope) {
			panic("problem " + c.Key + " outside its scope " + scope)
		}
		p.open[c.Key] = c
	}
	return notifications.Result{}, nil
}

func (p *problemSink) keys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for k := range p.open {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (p *problemSink) get(key string) notifications.Problem {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.open[key]
}

// healthWorld is the harness's pool, recorded to mount at boot, with its
// mount, read-only flag, members, fill and error counters scripted.
type healthWorld struct {
	*harness
	sink    *problemSink
	events  *recordedMountEvents
	meta    *memMeta
	hostDir string
	now     time.Time

	mu       sync.Mutex
	mounted  bool
	readOnly bool
	members  []string
	usedPct  uint64 // of 100 blocks
	fsErrors string // the errors section show-super prints
}

func newHealthWorld(t *testing.T) *healthWorld {
	t.Helper()
	h := newHarness(t)
	ctx := context.Background()
	p := h.pool(t)
	p.AutoMount = true
	if _, err := h.cfg.UpsertPool(ctx, p); err != nil {
		t.Fatal(err)
	}
	w := &healthWorld{
		harness: h, sink: &problemSink{open: map[string]notifications.Problem{}},
		events: &recordedMountEvents{stacks: map[string][]string{}}, meta: &memMeta{m: map[string]string{}},
		hostDir: filepath.Dir(h.svc.mountinfo), now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
		mounted: true, members: []string{"sda", "sdb", "sdc", "sdd"}, usedPct: 50,
		fsErrors: "errors_v2 (size 8):\n",
	}
	h.fake.On("lsblk").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		all := lsblk(w.mounted)
		// Leave out the members that are not here.
		for _, n := range []string{"sda", "sdb", "sdc", "sdd"} {
			if !slices.Contains(w.members, n) {
				start := strings.Index(all, `{"name":"`+n+`"`)
				end := start + strings.Index(all[start:], "}") + 1
				all = all[:start] + all[end:]
				all = strings.ReplaceAll(strings.ReplaceAll(all, ",,", ","), "[,", "[")
				all = strings.ReplaceAll(all, ",]", "]")
			}
		}
		return cmdrunner.Result{Stdout: all}, nil
	})
	h.fake.On("bcachefs", "subvolume", "list").Reply("Path ID Created Flags Size\n")
	h.fake.On("bcachefs", "fs", "usage").Reply("")
	h.fake.On("bcachefs", "show-super", "-f").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return cmdrunner.Result{Stdout: w.fsErrors}, nil
	})
	h.svc.bc.StubStatfs(func(_ string, st *syscall.Statfs_t) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		st.Bsize, st.Blocks = 1<<30, 100
		st.Bfree = 100 - w.usedPct
		st.Bavail = st.Bfree
		return nil
	})
	h.svc.now = func() time.Time { return w.now }
	h.svc.UseStore(w.meta)
	h.svc.UseProblems(w.sink)
	h.svc.UseMountListener(w.events)
	w.setIOErrors(t, 0)
	return w
}

func (w *healthWorld) set(fn func()) {
	w.mu.Lock()
	fn()
	w.mu.Unlock()
}

// setIOErrors writes sdb's I/O error counters into the stubbed sysfs.
func (w *healthWorld) setIOErrors(t *testing.T, read int) {
	t.Helper()
	dev := filepath.Join(w.hostDir, "sys-bcachefs", poolUUID, "dev-0")
	if err := os.MkdirAll(dev, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "IO errors since filesystem creation\n  read:    " + strconv.Itoa(read) + "\n  write:   0\n  checksum:0\nIO errors since 8 y ago\n  read:    0\n  write:   0\n  checksum:0\n"
	if err := os.WriteFile(filepath.Join(dev, "io_errors"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dev, "block")); err != nil {
		if err := os.Symlink("../../../devices/block/sdb", filepath.Join(dev, "block")); err != nil {
			t.Fatal(err)
		}
	}
}

// check runs one reconcile on a fresh reading and returns the open keys.
func (w *healthWorld) check(t *testing.T) []string {
	t.Helper()
	mi := ""
	w.mu.Lock()
	if w.mounted {
		opt := "rw"
		if w.readOnly {
			opt = "ro"
		}
		mi = "55 29 0:44 / /var/mnt/pool " + opt + ",relatime - bcachefs /dev/sdb " + opt + "\n"
	}
	w.mu.Unlock()
	writeMountInfo(t, w.svc.mountinfo, mi)
	w.svc.invalidate()
	w.svc.CheckProblems(context.Background())
	return w.sink.keys()
}

func TestStorageProblemsRaisedAndCleared(t *testing.T) {
	t.Parallel()
	w := newHealthWorld(t)

	if got := w.check(t); len(got) != 0 {
		t.Fatalf("a healthy array opened %v", got)
	}

	// Missing: warn alone, bad with the stacks that wait on it, nothing once
	// the operator unmounted it.
	w.set(func() { w.mounted = false })
	if got := w.check(t); !slices.Equal(got, []string{"storage-missing:var/mnt/pool"}) {
		t.Fatalf("unmounted: %v", got)
	}
	if p := w.sink.get("storage-missing:var/mnt/pool"); p.Fields["level"] != "warn" || p.Fields["stacks"] != "" || p.Code != notifications.CodeStorageMissing {
		t.Errorf("missing without stacks = %+v", p)
	}
	w.events.stacks["/var/mnt/pool"] = []string{"immich", "actual"}
	w.check(t)
	if p := w.sink.get("storage-missing:var/mnt/pool"); p.Fields["level"] != "bad" || p.Fields["stacks"] != "actual,immich" || !strings.Contains(p.Detail, "actual, immich") {
		t.Errorf("missing with stacks = %+v", p)
	}
	p := w.pool(t)
	p.AutoMount = false
	if _, err := w.cfg.UpsertPool(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := w.check(t); len(got) != 0 {
		t.Fatalf("unmounted by the operator: %v", got)
	}
	p.AutoMount = true
	if _, err := w.cfg.UpsertPool(context.Background(), p); err != nil {
		t.Fatal(err)
	}

	// Read-only names the stacks it stopped, and clears once read-write.
	w.set(func() { w.mounted, w.readOnly = true, true })
	if got := w.check(t); !slices.Equal(got, []string{"storage-readonly:var/mnt/pool"}) {
		t.Fatalf("read-only: %v", got)
	}
	if p := w.sink.get("storage-readonly:var/mnt/pool"); p.Fields["stacks"] != "actual,immich" || p.Code != notifications.CodeStorageReadOnly {
		t.Errorf("read-only = %+v", p)
	}
	w.set(func() { w.readOnly = false })
	if got := w.check(t); len(got) != 0 {
		t.Fatalf("read-write again: %v", got)
	}

	// Degraded while a member is missing.
	w.set(func() { w.members = []string{"sda", "sdb", "sdc"} })
	if got := w.check(t); !slices.Equal(got, []string{"storage-degraded:var/mnt/pool"}) {
		t.Fatalf("a member missing: %v", got)
	}
	if p := w.sink.get("storage-degraded:var/mnt/pool"); p.Fields["disks"] == "" || !strings.Contains(p.Detail, p.Fields["disks"]) {
		t.Errorf("degraded = %+v", p)
	}
	w.set(func() { w.members = []string{"sda", "sdb", "sdc", "sdd"} })
	if got := w.check(t); len(got) != 0 {
		t.Fatalf("the member back: %v", got)
	}

	// Full: warn at 90 %, bad at 97 %, clear below.
	for _, c := range []struct {
		pct   uint64
		level string
	}{{89, ""}, {90, "warn"}, {96, "warn"}, {97, "bad"}, {50, ""}} {
		w.set(func() { w.usedPct = c.pct })
		got := w.check(t)
		if c.level == "" {
			if len(got) != 0 {
				t.Errorf("%d %%: %v", c.pct, got)
			}
			continue
		}
		if !slices.Equal(got, []string{"storage-full:var/mnt/pool"}) || w.sink.get("storage-full:var/mnt/pool").Fields["level"] != c.level {
			t.Errorf("%d %%: %v %+v, want level %s", c.pct, got, w.sink.get("storage-full:var/mnt/pool"), c.level)
		}
	}
}

func TestStorageErrorCountersRaiseOnARise(t *testing.T) {
	t.Parallel()
	w := newHealthWorld(t)

	// The first reading is the baseline, whatever it says.
	w.set(func() { w.fsErrors = "errors_v2 (size 24):\n  journal_entry_bad   2 Tue Nov 25 10:01:02 2026\n" })
	w.setIOErrors(t, 1)
	if got := w.check(t); len(got) != 0 {
		t.Fatalf("the first reading opened %v", got)
	}
	w.now = w.now.Add(time.Minute)
	w.set(func() { w.fsErrors = "errors_v2 (size 24):\n  journal_entry_bad   5 Tue Nov 25 10:01:02 2026\n" })
	if got := w.check(t); !slices.Equal(got, []string{"storage-errors:var/mnt/pool"}) {
		t.Fatalf("the filesystem's counters rose: %v", got)
	}
	if p := w.sink.get("storage-errors:var/mnt/pool"); p.Fields["count"] != "3" || p.Fields["total"] != "5" || p.Code != notifications.CodeStorageErrors {
		t.Errorf("errors = %+v", p)
	}
	w.setIOErrors(t, 3)
	if got := w.check(t); !slices.Equal(got, []string{"storage-errors:var/mnt/pool", "storage-io:sdb"}) {
		t.Fatalf("sdb's counters rose: %v", got)
	}
	if p := w.sink.get("storage-io:sdb"); p.Fields["disk"] != "sdb" || p.Fields["count"] != "2" || p.Code != notifications.CodeStorageIO {
		t.Errorf("io = %+v", p)
	}

	// A restart keeps the counters: the problems stay open, and a rise while
	// the daemon was down is seen.
	w2 := newHealthWorld(t)
	w2.meta, w2.now = w.meta, w.now.Add(time.Hour)
	w2.svc.UseStore(w2.meta)
	w2.set(func() { w2.fsErrors = "errors_v2 (size 24):\n  journal_entry_bad   5 Tue Nov 25 10:01:02 2026\n" })
	w2.setIOErrors(t, 3)
	if got := w2.check(t); !slices.Equal(got, []string{"storage-errors:var/mnt/pool", "storage-io:sdb"}) {
		t.Fatalf("after a restart: %v", got)
	}

	// Flat for a day, they clear.
	w.now = w.now.Add(24 * time.Hour)
	if got := w.check(t); len(got) != 0 {
		t.Fatalf("a day without a rise: %v", got)
	}
}

func TestStorageProblemsAfterAMountChange(t *testing.T) {
	t.Parallel()
	w := newHealthWorld(t)
	w.check(t)
	calls := w.sink.calls
	w.svc.seedMountStates()
	w.svc.CheckMountsOnce(context.Background())
	if w.sink.calls != calls {
		t.Fatalf("an unchanged mount reconciled the problems")
	}
	writeMountInfo(t, w.svc.mountinfo, "55 29 0:44 / /var/mnt/pool ro,relatime - bcachefs /dev/sdb ro\n")
	w.svc.CheckMountsOnce(context.Background())
	if !slices.Equal(w.events.readOnly, []string{"/var/mnt/pool:pool"}) {
		t.Fatalf("read-only events = %v", w.events.readOnly)
	}
	if got := w.sink.keys(); !slices.Equal(got, []string{"storage-readonly:var/mnt/pool"}) {
		t.Fatalf("after going read-only: %v", got)
	}
}

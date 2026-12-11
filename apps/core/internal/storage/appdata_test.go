package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/config"
)

func writeMountInfo(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestParseMountInfo(t *testing.T) {
	t.Parallel()
	mi := filepath.Join(t.TempDir(), "mountinfo")
	sample := strings.Join([]string{
		"29 1 0:26 / / rw,relatime shared:1 - btrfs /dev/nvme0n1p2 rw,ssd",
		"55 29 0:44 / /cache rw,relatime shared:30 - bcachefs /dev/nvme0n1p3 rw,compression=lz4",
		"56 29 0:45 / /pool ro,relatime shared:31 - bcachefs /dev/sda:/dev/sdb rw",
		"57 29 0:46 / /pool2 rw,relatime shared:32 - bcachefs /dev/sdc ro,errors=remount-ro",
		"58 29 0:47 / /var/mnt/my\\040disk rw,relatime - ext4 /dev/sdd1 rw",
	}, "\n")
	writeMountInfo(t, mi, sample)
	m := parseMountInfo(mi)

	if st, ok := m["/cache"]; !ok || !st.mounted || st.readOnly {
		t.Errorf("/cache = %+v, want mounted rw", st)
	}
	if st, ok := m["/pool"]; !ok || !st.mounted || !st.readOnly {
		t.Errorf("/pool = %+v, want mounted ro (mount option)", st)
	}
	if st, ok := m["/pool2"]; !ok || !st.mounted || !st.readOnly {
		t.Errorf("/pool2 = %+v, want mounted ro (superblock emergency read-only)", st)
	}
	if st, ok := m["/var/mnt/my disk"]; !ok || !st.mounted || st.readOnly {
		t.Errorf("/var/mnt/my disk = %+v, want mounted rw", st)
	}
	if _, ok := m["/cache2"]; ok {
		t.Errorf("/cache2 should not be present")
	}
}

type fakeAppDataUsers struct {
	onAppData int
	onSystem  int
	users     []string
}

func (f *fakeAppDataUsers) AppDataSummary(context.Context) (int, int, []string, error) {
	return f.onAppData, f.onSystem, slices.Clone(f.users), nil
}

type recordedMountEvents struct {
	mounted   []string
	readOnly  []string
	readWrite []string
	changed   int
	stacks    map[string][]string // by mount path
}

func (r *recordedMountEvents) StacksOn(_ context.Context, mp string) []string {
	return slices.Clone(r.stacks[mp])
}

func (r *recordedMountEvents) OnArrayMounted(_ context.Context, mp, label string) {
	r.mounted = append(r.mounted, mp+":"+label)
}
func (r *recordedMountEvents) OnArrayReadOnly(_ context.Context, mp, label string) {
	r.readOnly = append(r.readOnly, mp+":"+label)
}
func (r *recordedMountEvents) OnArrayReadWrite(_ context.Context, mp, label string) {
	r.readWrite = append(r.readWrite, mp+":"+label)
}
func (r *recordedMountEvents) OnAppDataChanged(context.Context) { r.changed++ }

func TestSuggestedAppDataPool(t *testing.T) {
	t.Parallel()
	if got := SuggestedAppDataPool(nil); got != "" {
		t.Fatalf("empty = %q, want empty", got)
	}
	pools := []Pool{
		{Uuid: "p1", Role: RolePool, MountPath: "/pool", State: Mounted},
		{Uuid: "c2", Role: RoleCache, MountPath: "/cache2", State: Mounted},
		{Uuid: "c1", Role: RoleCache, MountPath: "/cache", State: Unmounted},
	}
	// Mounted Cache preferred over unmounted Cache and over Pool.
	if got := SuggestedAppDataPool(pools); got != "c2" {
		t.Errorf("got %q, want c2", got)
	}
	// When c1 is mounted too, lowest mount_path (/cache) wins.
	pools[2].State = Mounted
	if got := SuggestedAppDataPool(pools); got != "c1" {
		t.Errorf("got %q, want c1", got)
	}
	// With only Pools, mounted Pool wins.
	onlyPools := []Pool{
		{Uuid: "p2", Role: RolePool, MountPath: "/pool2", State: Mounted},
		{Uuid: "p1", Role: RolePool, MountPath: "/pool", State: Mounted},
	}
	if got := SuggestedAppDataPool(onlyPools); got != "p1" {
		t.Errorf("only pools = %q, want p1", got)
	}
}

func TestAppDataSettingValidationAndLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, false, false)
	_, _ = w.cfg.DeletePool(ctx, poolUUID)

	cacheDir := filepath.Join(t.TempDir(), "cache")
	poolDir := filepath.Join(t.TempDir(), "pool")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(poolDir, 0o755); err != nil {
		t.Fatal(err)
	}

	const cacheUUID = "aaaaaaaa-1111-2222-3333-444444444444"
	const secondUUID = "bbbbbbbb-1111-2222-3333-444444444444"
	w.disks = []*tdisk{
		{name: "nvme0n1", rota: false, fstype: "bcachefs", label: "cache", uuid: cacheUUID, mount: cacheDir},
		{name: "nvme1n1", rota: true, fstype: "bcachefs", label: "pool", uuid: secondUUID, mount: poolDir},
	}
	baseSuper := superFixture(t)
	w.fake.On("bcachefs", "show-super").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		dev := c.Args[len(c.Args)-1]
		switch dev {
		case "/dev/nvme0n1":
			return cmdrunner.Result{Stdout: strings.ReplaceAll(baseSuper, poolUUID, cacheUUID)}, nil
		case "/dev/nvme1n1":
			return cmdrunner.Result{Stdout: strings.ReplaceAll(baseSuper, poolUUID, secondUUID)}, nil
		default:
			return cmdrunner.Result{Stdout: baseSuper}, nil
		}
	})
	w.svc.mkdir = func(p string) error { return os.MkdirAll(p, 0o755) }
	if _, err := w.cfg.UpsertPool(ctx, config.Pool{UUID: cacheUUID, Role: RoleCache, Label: "Cache", Mountpoint: cacheDir, AutoMount: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.cfg.UpsertPool(ctx, config.Pool{UUID: secondUUID, Role: RolePool, Label: "Pool", Mountpoint: poolDir, AutoMount: true}); err != nil {
		t.Fatal(err)
	}

	mi := filepath.Join(t.TempDir(), "mountinfo")
	writeMountInfo(t, mi, "55 29 0:44 / "+cacheDir+" rw,relatime - bcachefs /dev/sda rw\n"+
		"56 29 0:45 / "+poolDir+" rw,relatime - bcachefs /dev/sdb rw\n")
	w.svc.mountinfo = mi

	users := &fakeAppDataUsers{onSystem: 2}
	events := &recordedMountEvents{}
	w.svc.UseAppDataUsers(users)
	w.svc.UseMountListener(events)

	// Unset initially: suggests Cache and counts stacks on /var.
	st, err := w.svc.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.AppData.Path != "" || st.AppData.SuggestedPoolUUID != cacheUUID || st.AppData.StacksOnSystem != 2 {
		t.Fatalf("initial AppData = %+v", st.AppData)
	}

	// Reject invalid folder names and unknown pool UUIDs.
	for _, bad := range []string{"..", "a/b", ".snapshots", "-dash"} {
		if _, err := w.svc.SetAppData(ctx, AppDataSetRequest{PoolUUID: cacheUUID, Folder: bad}); !errors.Is(err, ErrInvalidFolder) {
			t.Errorf("folder %q: err = %v, want ErrInvalidFolder", bad, err)
		}
	}
	if _, err := w.svc.SetAppData(ctx, AppDataSetRequest{PoolUUID: "no-such-uuid"}); !errors.Is(err, ErrUnknownPool) {
		t.Errorf("unknown uuid: err = %v, want ErrUnknownPool", err)
	}

	// Setting on Cache defaults folder to "appdata" and creates plain directory.
	ad, err := w.svc.SetAppData(ctx, AppDataSetRequest{PoolUUID: cacheUUID})
	if err != nil {
		t.Fatalf("SetAppData: %v", err)
	}
	wantPath := filepath.Join(cacheDir, "appdata")
	if ad.Path != wantPath || ad.PoolUUID != cacheUUID || ad.Folder != "appdata" || !ad.Mounted || ad.ReadOnly {
		t.Fatalf("AppData = %+v", ad)
	}
	if fi, err := os.Stat(wantPath); err != nil || !fi.IsDir() {
		t.Fatalf("expected plain appdata folder at %s: %v", wantPath, err)
	}
	if events.changed != 1 {
		t.Errorf("OnAppDataChanged calls = %d, want 1", events.changed)
	}

	// DeletePool refuses deleting the array configured as the app-data folder.
	if err := w.svc.DeletePool(ctx, cacheUUID, "Cache"); !errors.Is(err, ErrPoolInUse) {
		t.Errorf("DeletePool on app-data array: err = %v, want ErrPoolInUse", err)
	}

	// Refuses changing while stacks use the current app-data folder.
	users.onAppData = 1
	users.users = []string{"immich"}
	if _, err := w.svc.SetAppData(ctx, AppDataSetRequest{PoolUUID: secondUUID}); !errors.Is(err, ErrAppDataInUse) {
		t.Errorf("SetAppData while in use: err = %v, want ErrAppDataInUse", err)
	}

	// Allows changing once no stacks use it.
	users.onAppData = 0
	users.users = nil
	ad, err = w.svc.SetAppData(ctx, AppDataSetRequest{PoolUUID: secondUUID, Folder: "stacks-data"})
	if err != nil {
		t.Fatalf("SetAppData change when empty: %v", err)
	}
	if ad.Path != filepath.Join(poolDir, "stacks-data") || ad.PoolUUID != secondUUID {
		t.Fatalf("changed AppData = %+v", ad)
	}

	// Refuses setting onto a read-only array.
	writeMountInfo(t, mi, "55 29 0:44 / "+cacheDir+" rw,relatime - bcachefs /dev/nvme0n1 ro,errors=remount-ro\n"+
		"56 29 0:45 / "+poolDir+" rw,relatime - bcachefs /dev/sdb rw\n")
	if _, err := w.svc.SetAppData(ctx, AppDataSetRequest{PoolUUID: cacheUUID}); !errors.Is(err, ErrReadOnly) {
		t.Errorf("SetAppData on ro array: err = %v, want ErrReadOnly", err)
	}

	// Refuses setting onto an unmounted array.
	w.disk("nvme0n1").mount = ""
	writeMountInfo(t, mi, "56 29 0:45 / "+poolDir+" rw,relatime - bcachefs /dev/sdb rw\n")
	if _, err := w.svc.SetAppData(ctx, AppDataSetRequest{PoolUUID: cacheUUID}); !errors.Is(err, ErrPoolState) {
		t.Errorf("SetAppData on unmounted array: err = %v, want ErrPoolState", err)
	}
}

func TestMountWatcherTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, false, false)
	_, _ = w.cfg.DeletePool(ctx, poolUUID)

	const cacheUUID = "aaaaaaaa-1111-2222-3333-444444444444"
	if _, err := w.cfg.UpsertPool(ctx, config.Pool{UUID: cacheUUID, Role: RoleCache, Label: "Cache", Mountpoint: "/cache", AutoMount: true}); err != nil {
		t.Fatal(err)
	}
	events := &recordedMountEvents{}
	w.svc.UseMountListener(events)

	mi := filepath.Join(t.TempDir(), "mountinfo")
	writeMountInfo(t, mi, "")
	w.svc.mountinfo = mi

	// Seed initially unmounted.
	w.svc.seedMountStates()

	// Transition 1: unmounted -> mounted rw.
	writeMountInfo(t, mi, "55 29 0:44 / /cache rw,relatime - bcachefs /dev/sda rw\n")
	w.svc.CheckMountsOnce(ctx)
	if !slices.Equal(events.mounted, []string{"/cache:Cache"}) {
		t.Errorf("mounted = %v, want [/cache:Cache]", events.mounted)
	}

	// Transition 2: rw -> emergency superblock ro.
	writeMountInfo(t, mi, "55 29 0:44 / /cache rw,relatime - bcachefs /dev/sda ro,errors=remount-ro\n")
	w.svc.CheckMountsOnce(ctx)
	if !slices.Equal(events.readOnly, []string{"/cache:Cache"}) {
		t.Errorf("readOnly = %v, want [/cache:Cache]", events.readOnly)
	}

	// Transition 3: ro -> rw.
	writeMountInfo(t, mi, "55 29 0:44 / /cache rw,relatime - bcachefs /dev/sda rw\n")
	w.svc.CheckMountsOnce(ctx)
	if !slices.Equal(events.readWrite, []string{"/cache:Cache"}) {
		t.Errorf("readWrite = %v, want [/cache:Cache]", events.readWrite)
	}
}

func TestAppDataSubvolumesExcludedFromSubvolumeList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, false, false)
	_, _ = w.cfg.DeletePool(ctx, poolUUID)

	cacheDir := filepath.Join(t.TempDir(), "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const cacheUUID = "aaaaaaaa-1111-2222-3333-444444444444"
	w.disks = []*tdisk{
		{name: "nvme0n1", rota: false, fstype: "bcachefs", label: "cache", uuid: cacheUUID, mount: cacheDir},
	}
	baseSuper := superFixture(t)
	w.fake.On("bcachefs", "show-super").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		return cmdrunner.Result{Stdout: strings.ReplaceAll(baseSuper, poolUUID, cacheUUID)}, nil
	})
	if _, err := w.cfg.UpsertPool(ctx, config.Pool{UUID: cacheUUID, Role: RoleCache, Label: "Cache", Mountpoint: cacheDir, AutoMount: true}); err != nil {
		t.Fatal(err)
	}
	mi := filepath.Join(t.TempDir(), "mountinfo")
	writeMountInfo(t, mi, "55 29 0:44 / "+cacheDir+" rw,relatime - bcachefs /dev/sda rw\n")
	w.svc.mountinfo = mi
	w.fake.On("bcachefs", "subvolume", "list").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		return cmdrunner.Result{Stdout: "Path ID Created Flags Size\nmedia 256 2026-05-27 23:47 -\nappdata/immich 257 2026-05-27 23:47 -\nappdata/jellyfin 258 2026-05-27 23:47 -\n.snapshots/s1 259 2026-05-27 23:47 -\n"}, nil
	})
	if _, err := w.svc.SetAppData(ctx, AppDataSetRequest{PoolUUID: cacheUUID}); err != nil {
		t.Fatal(err)
	}

	st, err := w.svc.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Subvolumes) != 1 || st.Subvolumes[0].Path != filepath.Join(cacheDir, "media") {
		t.Errorf("Subvolumes = %+v, want only media (appdata/* and .snapshots/* excluded)", st.Subvolumes)
	}
}

func TestDeleteAppDataSubvolume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, false, false)

	// Non-bcachefs directory: removed directly with os.RemoveAll.
	plain := filepath.Join(t.TempDir(), "app.old")
	if err := os.MkdirAll(filepath.Join(plain, "root"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plain, "root", "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.DeleteAppDataSubvolume(ctx, plain); err != nil {
		t.Fatalf("DeleteAppDataSubvolume(plain): %v", err)
	}
	if _, err := os.Stat(plain); !os.IsNotExist(err) {
		t.Fatalf("expected plain dir deleted, stat err = %v", err)
	}
}

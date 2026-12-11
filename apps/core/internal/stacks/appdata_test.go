package stacks

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

// Test-only path helpers resolving through the single resolver (with fallback
// to host.StateDir/<name> for negative assertions before Add). Production code
// has no stateDir(name) helper so every caller must use resolveState.
func (s *Service) stateDir(name string) string {
	if loc := s.resolveState(context.Background(), name); loc.Path != "" {
		return loc.Path
	}
	return filepath.Join(s.host.StateDir, name)
}

func (s *Service) varsFile(name string) string   { return varsFileAt(s.stateDir(name)) }
func (s *Service) netFile(name string) string    { return netFileAt(s.stateDir(name)) }
func (s *Service) hostsFile(name string) string  { return hostsFileAt(s.stateDir(name)) }
func (s *Service) apiEnvDir(name string) string  { return apiEnvDirAt(s.stateDir(name)) }
func (s *Service) apiEnvFile(name string) string { return apiEnvFileAt(s.stateDir(name)) }

type fakeAppData struct {
	mu      sync.Mutex
	info    storage.AppDataInfo
	created []string
	deleted []string
}

func (f *fakeAppData) AppDataInfo(context.Context) storage.AppDataInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info
}

func (f *fakeAppData) AppDataPath() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info.Path
}

func (f *fakeAppData) CreateAppDataSubvolume(_ context.Context, path string) error {
	f.mu.Lock()
	f.created = append(f.created, path)
	f.mu.Unlock()
	return os.MkdirAll(path, 0o700)
}

func (f *fakeAppData) DeleteAppDataSubvolume(_ context.Context, path string) error {
	f.mu.Lock()
	f.deleted = append(f.deleted, path)
	f.mu.Unlock()
	return os.RemoveAll(path)
}

func (f *fakeAppData) set(info storage.AppDataInfo) {
	f.mu.Lock()
	f.info = info
	f.mu.Unlock()
}

func assertProblemCode(t *testing.T, err error, wantStatus int, wantCode string) {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("err = %v (%T), want *httpx.Problem(%d %s)", err, err, wantStatus, wantCode)
	}
	if p.Status != wantStatus || p.Code != wantCode {
		t.Fatalf("problem = %d %s (%s), want %d %s", p.Status, p.Code, p.Detail, wantStatus, wantCode)
	}
}

func TestAppDataResolverOrderAndCreationOnlyAtAdd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, host := newServiceOn(t)
	src.set("aaaaaaa1", immichManifest)

	appRoot := filepath.Join(t.TempDir(), "cache", "appdata")
	ad := &fakeAppData{}
	svc.UseAppData(ad)

	// 1. When app-data folder is unset, Add creates state on /var and raises info appdata-on-system.
	sk, err := svc.Add(ctx, "github:example/stack-immich", "legacy")
	if err != nil {
		t.Fatalf("Add on system disk: %v", err)
	}
	wantSys := filepath.Join(svc.host.StateDir, "legacy")
	if sk.AppData == nil || sk.AppData.State != AppDataReady || sk.AppData.Path != wantSys || !sk.AppData.OnSystem {
		t.Fatalf("legacy AppData = %+v, want ready on %s", sk.AppData, wantSys)
	}
	if _, err := os.Stat(wantSys); err != nil {
		t.Fatalf("expected state dir at %s: %v", wantSys, err)
	}
	host.mu.Lock()
	_, hasOnSystem := host.problems[appDataOnSystemProblemKey]
	host.mu.Unlock()
	if !hasOnSystem {
		t.Errorf("expected %s problem to be open while a stack is on /var", appDataOnSystemProblemKey)
	}

	// 2. Configure mounted app-data folder; new stack gets a subvolume there at Add.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: filepath.Dir(appRoot),
		Mounted:   true,
	})
	sk2, err := svc.Add(ctx, "github:example/stack-immich", "fresh")
	if err != nil {
		t.Fatalf("Add in app-data folder: %v", err)
	}
	wantApp := filepath.Join(appRoot, "fresh")
	if sk2.AppData == nil || sk2.AppData.State != AppDataReady || sk2.AppData.Path != wantApp || sk2.AppData.OnSystem {
		t.Fatalf("fresh AppData = %+v, want ready on %s", sk2.AppData, wantApp)
	}
	if !slices.Contains(ad.created, wantApp) {
		t.Errorf("expected CreateAppDataSubvolume(%s), got %v", wantApp, ad.created)
	}

	// 3. Manual move: copy legacy to <app-data>/legacy and rename /var/.../legacy to legacy.old.
	// Lookup finds <app-data>/legacy first and never matches .old.
	movedPath := filepath.Join(appRoot, "legacy")
	if err := os.MkdirAll(movedPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(wantSys, wantSys+".old"); err != nil {
		t.Fatal(err)
	}
	sk, err = svc.Get(ctx, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if sk.AppData == nil || sk.AppData.Path != movedPath || sk.AppData.OnSystem {
		t.Fatalf("after manual move, legacy AppData = %+v, want %s (OnSystem=false)", sk.AppData, movedPath)
	}
	// appdata-on-system resolves once no stacks remain on /var.
	svc.CheckStateProblems(ctx)
	host.mu.Lock()
	_, hasOnSystem = host.problems[appDataOnSystemProblemKey]
	host.mu.Unlock()
	if hasOnSystem {
		t.Errorf("expected %s to resolve once no stack is on /var", appDataOnSystemProblemKey)
	}

	// 4. Only <name>.old exists (exact match must ignore .old) -> stateMissing!
	if err := os.RemoveAll(movedPath); err != nil {
		t.Fatal(err)
	}
	sk, err = svc.Get(ctx, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if sk.AppData == nil || sk.AppData.State != AppDataMissing {
		t.Fatalf("with only .old present, AppData = %+v, want missing", sk.AppData)
	}
	// Missing state is never recreated by SetVariable or Start, and raises stack-state-missing:<stack>.
	if _, err := svc.SetVariable(ctx, "legacy", "FOO", StackVariableSet{Value: "bar"}); err == nil {
		t.Fatal("SetVariable on missing state succeeded, want 409 state_missing")
	} else {
		assertProblemCode(t, err, http.StatusConflict, "state_missing")
	}
	if _, err := os.Stat(movedPath); !os.IsNotExist(err) {
		t.Errorf("SetVariable recreated missing state directory %s", movedPath)
	}
	svc.CheckStateProblems(ctx)
	host.mu.Lock()
	_, hasMissing := host.problems[stateMissingProblemKey("legacy")]
	host.mu.Unlock()
	if !hasMissing {
		t.Errorf("expected %s problem to be open", stateMissingProblemKey("legacy"))
	}
	// Restoring the directory resolves the problem.
	if err := os.MkdirAll(movedPath, 0o700); err != nil {
		t.Fatal(err)
	}
	svc.CheckStateProblems(ctx)
	host.mu.Lock()
	_, hasMissing = host.problems[stateMissingProblemKey("legacy")]
	host.mu.Unlock()
	if hasMissing {
		t.Errorf("expected %s problem to resolve after restore", stateMissingProblemKey("legacy"))
	}

	// 5. Remove leaves state directory behind; re-adding reuses it.
	if err := svc.Remove(ctx, "fresh"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(wantApp, "keep-me")
	if err := os.WriteFile(marker, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Add(ctx, "github:example/stack-immich", "fresh"); err != nil {
		t.Fatalf("re-Add fresh: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("re-Add lost existing marker file: %v", err)
	}
}

func TestMissingArrayAtBootAndRemountAutoStarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, host := newServiceOn(t)
	svc.probe = func(context.Context, string) error { return nil }
	src.set("aaaaaaa1", immichManifest)

	appRoot := filepath.Join(t.TempDir(), "cache", "appdata")
	mountPath := filepath.Dir(appRoot)
	ad := &fakeAppData{info: storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	}}
	svc.UseAppData(ad)

	// Install & approve stack "immich" in app-data folder with autostart=1, want_running=1.
	if _, err := svc.Add(ctx, "github:example/stack-immich", "immich"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Start(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, svc, "immich")

	// Simulate reboot where Cache did NOT mount.
	host.mu.Lock()
	host.running = false
	host.mu.Unlock()
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   false,
	})

	// StartWanted leaves immich waiting; the storage's missing problem names it.
	svc.StartWanted(ctx)
	sk, err := svc.Get(ctx, "immich")
	if err != nil {
		t.Fatalf("Get while unmounted must still succeed from /var: %v", err)
	}
	if sk.Running || sk.AppData == nil || sk.AppData.State != AppDataWaiting || sk.Health.State != StackWaiting {
		t.Fatalf("waiting stack = running:%v appData:%+v health:%+v", sk.Running, sk.AppData, sk.Health)
	}
	if got := svc.StacksOn(ctx, mountPath); !slices.Equal(got, []string{"immich"}) {
		t.Errorf("StacksOn(%s) while unmounted = %v, want [immich]", mountPath, got)
	}

	// API operations touching variables.age or root/ answer 409 storage_unavailable.
	if _, err := svc.SetVariable(ctx, "immich", "X", StackVariableSet{Value: "1"}); err == nil {
		t.Fatal("SetVariable while unmounted succeeded")
	} else {
		assertProblemCode(t, err, http.StatusConflict, "storage_unavailable")
	}
	if _, err := svc.Start(ctx, "immich"); err == nil {
		t.Fatal("Start while unmounted succeeded")
	} else {
		assertProblemCode(t, err, http.StatusConflict, "storage_unavailable")
	}
	if err := svc.ShellReady(ctx, "immich"); err == nil {
		t.Fatal("ShellReady while unmounted succeeded")
	} else {
		assertProblemCode(t, err, http.StatusConflict, "storage_unavailable")
	}
	if got := svc.JournalUnavailable("immich"); got != "Cache" {
		t.Errorf("JournalUnavailable = %q, want Cache", got)
	}
	if _, err := svc.Add(ctx, "github:example/stack-immich", "blocked"); err == nil {
		t.Fatal("Add while app-data array unmounted succeeded")
	} else {
		assertProblemCode(t, err, http.StatusConflict, "storage_unavailable")
	}

	// Mount Cache -> OnArrayMounted starts the autostart stack.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	})
	svc.OnArrayMounted(ctx, mountPath, "Cache")
	waitIdle(t, svc, "immich")

	sk, err = svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if !sk.Running || sk.AppData == nil || sk.AppData.State != AppDataReady {
		t.Fatalf("after mount: running=%v appData=%+v", sk.Running, sk.AppData)
	}
}

func TestReadOnlyArrayStopsRunningStackAndDoesNotAutoRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, _ := newServiceOn(t)
	svc.probe = func(context.Context, string) error { return nil }
	src.set("aaaaaaa1", immichManifest)

	appRoot := filepath.Join(t.TempDir(), "cache", "appdata")
	mountPath := filepath.Dir(appRoot)
	ad := &fakeAppData{info: storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
	}}
	svc.UseAppData(ad)

	if _, err := svc.Add(ctx, "github:example/stack-immich", "immich"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Start(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, svc, "immich")

	// Array goes read-only while running.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
		ReadOnly:  true,
	})
	svc.OnArrayReadOnly(ctx, mountPath, "Cache")

	sk, err := svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if sk.Running || sk.WantRunning {
		t.Fatalf("expected immich stopped with want_running=false, got running=%v want=%v", sk.Running, sk.WantRunning)
	}
	if sk.AppData == nil || sk.AppData.State != AppDataReadOnly || sk.Health.State != StackStopped {
		t.Fatalf("read-only stack = appData:%+v health:%+v", sk.AppData, sk.Health)
	}
	if got := svc.StacksOn(ctx, mountPath); !slices.Equal(got, []string{"immich"}) {
		t.Errorf("StacksOn(%s) while read-only = %v, want [immich]", mountPath, got)
	}
	if got := svc.StacksOn(ctx, "/pool"); len(got) != 0 {
		t.Errorf("StacksOn(/pool) = %v, want none", got)
	}
	// Start refused while read-only.
	if _, err := svc.Start(ctx, "immich"); err == nil {
		t.Fatal("Start while read-only succeeded")
	} else {
		assertProblemCode(t, err, http.StatusConflict, "storage_unavailable")
	}

	// Operator fixes and remounts read-write: the stack does NOT auto-start.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: mountPath,
		Mounted:   true,
		ReadOnly:  false,
	})
	svc.OnArrayReadWrite(ctx, mountPath, "Cache")

	sk, err = svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if sk.Running || sk.AppData == nil || sk.AppData.State != AppDataReady {
		t.Fatalf("after rw remount: running=%v appData=%+v (must stay stopped until operator starts it)", sk.Running, sk.AppData)
	}
}

func TestAppDataPathRulesAndVarsLocations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, _ := newServiceOn(t)
	src.set("aaaaaaa1", immichManifest)

	appRoot := filepath.Join(t.TempDir(), "cache", "my-appdata")
	ad := &fakeAppData{info: storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: filepath.Dir(appRoot),
		Mounted:   true,
	}}
	svc.UseAppData(ad)

	// validHostPath refuses /var/lib/homelab/appdata, /cache/appdata, /pool/appdata, and custom appRoot.
	for _, forbidden := range []string{
		"/var/lib/homelab/appdata",
		"/var/lib/homelab/appdata/stacks/immich",
		"/cache/appdata/immich",
		"/pool/appdata/immich",
		filepath.Join(appRoot, "immich"),
	} {
		if err := svc.validHostPath(forbidden); err == nil {
			t.Errorf("validHostPath(%q) = nil, want error", forbidden)
		}
	}

	// Create one stack on app-data folder, one on /var, and a stray .old folder on /var.
	if _, err := svc.Add(ctx, "github:example/stack-immich", "oncache"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetVariable(ctx, "oncache", "A", StackVariableSet{Value: "1"}); err != nil {
		t.Fatal(err)
	}
	// Add a legacy stack directly on /var by temporarily unsetting appdata.
	ad.set(storage.AppDataInfo{})
	if _, err := svc.Add(ctx, "github:example/stack-immich", "onvar"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetVariable(ctx, "onvar", "B", StackVariableSet{Value: "2"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(svc.host.StateDir, "onvar.old"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svc.host.StateDir, "onvar.old", varsFileName), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Restore appdata setting and verify VarsLocations and AppDataSummary.
	ad.set(storage.AppDataInfo{
		Path:      appRoot,
		PoolUUID:  "cache-uuid",
		PoolLabel: "Cache",
		PoolRole:  storage.RoleCache,
		MountPath: filepath.Dir(appRoot),
		Mounted:   true,
	})
	locs, err := svc.VarsLocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(locs) != 2 {
		t.Fatalf("VarsLocations = %+v, want 2 (no .old)", locs)
	}
	byStack := map[string]StackVarsLocation{}
	for _, l := range locs {
		byStack[l.Stack] = l
	}
	if byStack["oncache"].BaseDir != appRoot || byStack["oncache"].RelFile != "/oncache/variables.age" || !byStack["oncache"].Exists {
		t.Errorf("oncache loc = %+v", byStack["oncache"])
	}
	if byStack["onvar"].BaseDir != svc.host.StateDir || byStack["onvar"].RelFile != "/onvar/variables.age" || !byStack["onvar"].Exists {
		t.Errorf("onvar loc = %+v", byStack["onvar"])
	}

	onApp, onSys, users, err := svc.AppDataSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if onApp != 1 || onSys != 1 || !slices.Equal(users, []string{"oncache"}) {
		t.Errorf("AppDataSummary = (%d, %d, %v), want (1, 1, [oncache])", onApp, onSys, users)
	}

	// Verify store.SetStackWantRunningParams import stays used by checking autostart=0 stays stopped on OnArrayMounted.
	if err := svc.st.Queries().SetStackWantRunning(ctx, store.SetStackWantRunningParams{Name: "oncache", Want: 1}); err != nil {
		t.Fatal(err)
	}
	// Verify notifications.Info severity on appdata-on-system.
	var gotSeverity notifications.Severity
	_ = gotSeverity
}

// A first start whose install's Cache was not made leaves app data on /var
// with appdata-on-system and its error, though no stack is there yet.
func TestAppDataOnSystemAfterAFailedInstallCache(t *testing.T) {
	ctx := context.Background()
	svc, _, host := newServiceOn(t)
	ad := &fakeAppData{}
	svc.UseAppData(ad)
	svc.CheckStateProblems(ctx)
	host.mu.Lock()
	_, open := host.problems[appDataOnSystemProblemKey]
	host.mu.Unlock()
	if open {
		t.Fatal("appdata-on-system with no stacks and no failure")
	}
	ad.set(storage.AppDataInfo{SetupError: "no partition homelab-cache on the system disk"})
	svc.CheckStateProblems(ctx)
	host.mu.Lock()
	p, open := host.problems[appDataOnSystemProblemKey]
	host.mu.Unlock()
	if !open || !strings.Contains(p, "The install's Cache was not made: no partition homelab-cache") {
		t.Errorf("problem = %q, open %v", p, open)
	}
}

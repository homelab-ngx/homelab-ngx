package backups

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/storage"
)

// fakeSnapshots implements Snapshots over real temporary directories so
// os.ReadDir, os.Stat, and stub creation behave just like on a host.
type fakeSnapshots struct {
	mu      sync.Mutex
	arrays  []MountedArray
	subs    map[string][]Subvolume
	listErr map[string]error
	snapErr map[string]error // keyed by src path
	delErr  map[string]error // keyed by snapshot path

	events []string // ordered log: "snap:ro:src->dst", "snap:rw:src->dst", "del:path"
	snaps  []snapCall
	dels   []string
	onSnap func(src, dst string, ro bool)
}

type snapCall struct {
	src, dst string
	readOnly bool
}

func newFakeSnapshots(arrays ...MountedArray) *fakeSnapshots {
	return &fakeSnapshots{
		arrays:  arrays,
		subs:    map[string][]Subvolume{},
		listErr: map[string]error{},
		snapErr: map[string]error{},
		delErr:  map[string]error{},
	}
}

func (f *fakeSnapshots) BcachefsMount(path string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	path = filepath.Clean(path)
	var best string
	for _, a := range f.arrays {
		mp := filepath.Clean(a.Mountpoint)
		if (path == mp || strings.HasPrefix(path, mp+"/")) && len(mp) > len(best) {
			best = mp
		}
	}
	return best
}

func (f *fakeSnapshots) MountedArrays(context.Context) []MountedArray {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]MountedArray(nil), f.arrays...)
}

func (f *fakeSnapshots) ListSubvolumesRecursive(_ context.Context, mountpoint string) ([]Subvolume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.listErr[mountpoint]; err != nil {
		return nil, err
	}
	return append([]Subvolume(nil), f.subs[mountpoint]...), nil
}

func (f *fakeSnapshots) SnapshotSubvolume(_ context.Context, src, dst string, readOnly bool) error {
	f.mu.Lock()
	cb := f.onSnap
	err := f.snapErr[src]
	mode := "rw"
	if readOnly {
		mode = "ro"
	}
	f.snaps = append(f.snaps, snapCall{src: src, dst: dst, readOnly: readOnly})
	f.events = append(f.events, "snap:"+mode+":"+src+"->"+dst)
	f.mu.Unlock()
	if cb != nil {
		cb(src, dst, readOnly)
	}
	if err != nil {
		return err
	}
	return os.MkdirAll(dst, 0o755)
}

func (f *fakeSnapshots) DeleteSnapshot(_ context.Context, path string) error {
	f.mu.Lock()
	err := f.delErr[path]
	f.dels = append(f.dels, path)
	f.events = append(f.events, "del:"+path)
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return os.RemoveAll(path)
}

func bindArgs(cmd cmdrunner.Cmd) []string {
	var out []string
	for i := 0; i < len(cmd.Args)-1; i++ {
		if cmd.Args[i] == "-p" && strings.HasPrefix(cmd.Args[i+1], "BindReadOnlyPaths=") {
			out = append(out, strings.TrimPrefix(cmd.Args[i+1], "BindReadOnlyPaths="))
		}
	}
	return out
}

func propArgs(cmd cmdrunner.Cmd) []string {
	var out []string
	for i := 0; i < len(cmd.Args)-1; i++ {
		if cmd.Args[i] == "-p" {
			out = append(out, cmd.Args[i+1])
		}
	}
	return out
}

func TestSnapshotSetOrderAndBinds(t *testing.T) {
	h := newHarness(t)
	pool := filepath.Join(h.dir, "pool")
	cache := filepath.Join(h.dir, "cache")
	ext4 := filepath.Join(h.dir, "var-ext4", "legacy")

	// Create real directories on disk:
	// - /pool/media (subvol 2) holding two sources: photos and videos
	// - /pool/data (subvol 3) with nested subvolume /pool/data/sub/nested (subvol 4)
	// - /pool/plain (plain folder on root subvol 1)
	// - /cache/appdata/pg (subvol 5) with a stack prepare unit
	// - /var-ext4/legacy (ext4, read live)
	for _, d := range []string{
		filepath.Join(pool, "media", "photos"),
		filepath.Join(pool, "media", "videos"),
		filepath.Join(pool, "data", "sub", "nested"),
		filepath.Join(pool, "plain"),
		filepath.Join(cache, "appdata", "pg"),
		ext4,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	fs := newFakeSnapshots(
		MountedArray{Mountpoint: pool, Role: storage.RolePool, Label: "Pool"},
		MountedArray{Mountpoint: cache, Role: storage.RoleCache, Label: "Cache"},
	)
	fs.subs[pool] = []Subvolume{
		{ID: "2", Path: filepath.Join(pool, "media")},
		{ID: "3", Path: filepath.Join(pool, "data")},
		{ID: "4", Path: filepath.Join(pool, "data", "sub", "nested")},
		// Existing snapshot under .snapshots must be ignored when finding nested subvolumes.
		{ID: "99", Path: filepath.Join(pool, storage.SnapshotsDir, "2@run-1")},
	}
	fs.subs[cache] = []Subvolume{
		{ID: "5", Path: filepath.Join(cache, "appdata", "pg")},
	}
	h.svc.SetSnapshots(fs)

	// Record relative order across prepare -> snapshots -> launch -> delete.
	var order []string
	var orderMu sync.Mutex
	addOrder := func(e string) {
		orderMu.Lock()
		order = append(order, e)
		orderMu.Unlock()
	}

	h.stacks.folders = []StackFolders{{
		Stack:   "pg",
		Running: true,
		Prepare: "pg-dump.service",
		Folders: []StackFolder{{
			Key:      "data",
			Label:    "Postgres data",
			HostPath: filepath.Join(cache, "appdata", "pg"),
		}},
	}}
	// Track prepare timing via wrapper.
	origStacks := h.stacks
	h.svc.stacks = &orderStacks{Stacks: origStacks, onPrepare: func(stack, unit string) {
		addOrder("prepare:" + stack + "/" + unit)
	}}
	fs.onSnap = func(src, dst string, ro bool) {
		if ro {
			addOrder("snap:" + filepath.Base(dst))
		}
	}

	h.setState(func(spec *runfile.Spec) *runfile.State {
		addOrder("launch")
		// Snapshots must exist on disk while the runner is running.
		if _, err := os.Stat(filepath.Join(pool, storage.SnapshotsDir, "2@run-1")); err != nil {
			t.Errorf("snapshot 2@run-1 missing during runner execution: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cache, storage.SnapshotsDir, "5@run-1")); err != nil {
			t.Errorf("snapshot 5@run-1 missing during runner execution: %v", err)
		}
		return succeed(spec)
	})

	d := h.dest(resticInput("Repo", "/tmp/repo", resticPass))
	b, err := h.svc.Create(context.Background(), BackupInput{
		Name: "Nightly", DestinationIds: []int64{d.Id},
		Sources: []SourceInput{
			{Kind: SourceStack, Stack: "pg"},
			{Kind: SourcePath, Path: filepath.Join(pool, "media", "photos")},
			{Kind: SourcePath, Path: filepath.Join(pool, "media", "videos")},
			{Kind: SourcePath, Path: filepath.Join(pool, "data")},
			{Kind: SourcePath, Path: filepath.Join(pool, "plain")},
			{Kind: SourcePath, Path: ext4},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	r := h.run(b.Id)
	if r.Result != ResultSuccess {
		t.Fatalf("result = %s, error = %s", r.Result, r.Error)
	}

	// Verify exact ordering: prepare before any snapshot, snapshots before launch.
	if len(order) == 0 || order[0] != "prepare:pg/pg-dump.service" {
		t.Fatalf("prepare did not run first: %v", order)
	}
	launchIdx := slices.Index(order, "launch")
	if launchIdx < 6 {
		t.Fatalf("expected 5 RO snapshots before launch, got order=%v", order)
	}

	// Verify BindReadOnlyPaths on the runner unit:
	// - media (subvol 2) snapshotted once, bound twice for photos and videos
	// - data (subvol 3) bound BEFORE nested subvol 4
	// - plain (root subvol 1) bound with rel path
	// - pg (subvol 5) bound
	// - ext4 NOT bound
	h.mu.Lock()
	cmd := h.launches[len(h.launches)-1]
	h.mu.Unlock()
	binds := bindArgs(cmd)
	spec := h.lastSpec()
	wantBinds := []string{
		filepath.Join(cache, storage.SnapshotsDir, "5@run-1") + ":" + filepath.Join(cache, "appdata", "pg"),
		filepath.Join(cache, storage.SnapshotsDir, "5@run-1") + ":" + filepath.Join(spec.Stacks[0].StageDir, "stack", "data"),
		filepath.Join(pool, storage.SnapshotsDir, "3@run-1") + ":" + filepath.Join(pool, "data"),
		filepath.Join(pool, storage.SnapshotsDir, "1@run-1", "plain") + ":" + filepath.Join(pool, "plain"),
		filepath.Join(pool, storage.SnapshotsDir, "2@run-1", "photos") + ":" + filepath.Join(pool, "media", "photos"),
		filepath.Join(pool, storage.SnapshotsDir, "2@run-1", "videos") + ":" + filepath.Join(pool, "media", "videos"),
		filepath.Join(pool, storage.SnapshotsDir, "4@run-1") + ":" + filepath.Join(pool, "data", "sub", "nested"),
	}
	slices.SortFunc(wantBinds, func(a, b string) int {
		_, da, _ := strings.Cut(a, ":")
		_, db, _ := strings.Cut(b, ":")
		if len(da) != len(db) {
			return len(da) - len(db)
		}
		return strings.Compare(da, db)
	})
	if !reflect.DeepEqual(binds, wantBinds) {
		t.Fatalf("BindReadOnlyPaths:\n got: %v\nwant: %v", binds, wantBinds)
	}

	// Priority group and time limit remain on the runner unit.
	props := propArgs(cmd)
	if !slices.Contains(props, "KillMode=mixed") || !slices.Contains(cmd.Args, "--slice="+Slice) {
		t.Fatalf("runner unit lost slice or KillMode=mixed: %v", cmd.Args)
	}

	// Subvolume 3 had a nested subvolume 4, so it was staged (RW -> RO -> delete stage).
	var sawStageRW, sawStageRO, sawStageDel bool
	for _, sc := range fs.snaps {
		if sc.src == filepath.Join(pool, "data") && !sc.readOnly && strings.HasSuffix(sc.dst, "3-stage@run-1") {
			sawStageRW = true
		}
		if strings.HasSuffix(sc.src, "3-stage@run-1") && sc.readOnly && strings.HasSuffix(sc.dst, "3@run-1") {
			sawStageRO = true
		}
	}
	for _, dp := range fs.dels {
		if strings.HasSuffix(dp, "3-stage@run-1") {
			sawStageDel = true
		}
	}
	if !sawStageRW || !sawStageRO || !sawStageDel {
		t.Fatalf("nested parent subvolume was not staged properly: snaps=%+v dels=%v", fs.snaps, fs.dels)
	}

	// Distinct subvolume 2 was only snapshotted once despite two sources inside it.
	sub2Snaps := 0
	for _, sc := range fs.snaps {
		if sc.src == filepath.Join(pool, "media") {
			sub2Snaps++
		}
	}
	if sub2Snaps != 1 {
		t.Fatalf("media subvolume snapshotted %d times, want 1", sub2Snaps)
	}

	// All run snapshots are gone after the run finishes.
	for _, mp := range []string{pool, cache} {
		ents, err := listRunSnapshotsOn(mp)
		if err != nil {
			t.Fatal(err)
		}
		if len(ents) != 0 {
			t.Fatalf("leftover snapshots on %s: %+v", mp, ents)
		}
	}

	// Run detail exposes all 4 steps and live folder count.
	detail, err := h.svc.RunDetail(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Steps) != 4 {
		t.Fatalf("steps = %+v, want 4 steps", detail.Steps)
	}
	if detail.Steps[0].Kind != BackupStepDumps || detail.Steps[0].Count != 1 || detail.Steps[0].Result != BackupStepSuccess {
		t.Fatalf("step 0 (dumps) = %+v", detail.Steps[0])
	}
	if detail.Steps[1].Kind != BackupStepSnapshots || detail.Steps[1].Count != 5 || detail.Steps[1].Result != BackupStepSuccess {
		t.Fatalf("step 1 (snapshots) = %+v", detail.Steps[1])
	}
	if detail.Steps[2].Kind != BackupStepCopy || detail.Steps[2].Count != 6 || detail.Steps[2].LiveCount != 1 || detail.Steps[2].Result != BackupStepSuccess {
		t.Fatalf("step 2 (copy) = %+v", detail.Steps[2])
	}
	if detail.Steps[3].Kind != BackupStepCleanup || detail.Steps[3].Count != 5 || detail.Steps[3].Result != BackupStepSuccess {
		t.Fatalf("step 3 (cleanup) = %+v", detail.Steps[3])
	}
}

type orderStacks struct {
	Stacks
	onPrepare func(stack, unit string)
}

func (o *orderStacks) RunPrepare(ctx context.Context, stack, unit string) error {
	if o.onPrepare != nil {
		o.onPrepare(stack, unit)
	}
	return o.Stacks.RunPrepare(ctx, stack, unit)
}

func TestSnapshotCleanupOnKilledAndFailedRuns(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(h *harness, pool string) (wantResult string)
		checkStep BackupStepResult
	}{
		{
			name: "runner killed by RuntimeMaxSec (non-final state, unit timeout)",
			setup: func(h *harness, _ string) string {
				h.fake.On("journalctl").Reply("MESSAGE=Job timed out\nUNIT_RESULT=timeout\n")
				h.setState(func(spec *runfile.Spec) *runfile.State {
					now := h.clock()
					return &runfile.State{
						Version: runfile.Version, RunID: spec.RunID, StartedAt: now, UpdatedAt: now,
						Items: []runfile.Item{{Kind: runfile.ItemFolder, Destination: "Repo", Label: "Data", Path: spec.Folders[0].Path, Result: runfile.ResultRunning}},
					}
				})
				return ResultFailure
			},
			checkStep: BackupStepFailure,
		},
		{
			name: "runner killed with no state file at all",
			setup: func(h *harness, _ string) string {
				h.setState(nil)
				return ResultUnknown
			},
			checkStep: BackupStepFailure,
		},
		{
			name: "runner unit fails to launch",
			setup: func(h *harness, _ string) string {
				h.fake.On("systemd-run", "--unit=homelab-backup-1").Fail("unit failed to start")
				return ResultFailure
			},
			checkStep: BackupStepFailure,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			pool := filepath.Join(h.dir, "pool")
			sub := filepath.Join(pool, "photos")
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			fs := newFakeSnapshots(MountedArray{Mountpoint: pool, Role: storage.RolePool, Label: "Pool"})
			fs.subs[pool] = []Subvolume{{ID: "2", Path: sub}}
			h.svc.SetSnapshots(fs)

			wantResult := tc.setup(h, pool)
			d := h.dest(resticInput("Repo", "/tmp/repo", resticPass))
			b, err := h.svc.Create(context.Background(), BackupInput{
				Name: "B", DestinationIds: []int64{d.Id},
				Sources: []SourceInput{{Kind: SourcePath, Path: sub}},
			})
			if err != nil {
				t.Fatal(err)
			}
			r := h.run(b.Id)
			if r.Result != wantResult {
				t.Fatalf("result = %s, want %s (err=%s)", r.Result, wantResult, r.Error)
			}

			// Snapshot was created and then deleted.
			ents, err := listRunSnapshotsOn(pool)
			if err != nil {
				t.Fatal(err)
			}
			if len(ents) != 0 {
				t.Fatalf("leftover snapshots after %s: %+v", tc.name, ents)
			}
			detail, err := h.svc.RunDetail(context.Background(), r.ID)
			if err != nil {
				t.Fatal(err)
			}
			cleanup := findStep(detail.Steps, BackupStepCleanup)
			if cleanup == nil || cleanup.Result != BackupStepSuccess || cleanup.Count != 1 {
				t.Fatalf("cleanup step = %+v, want success count 1 (steps=%+v)", cleanup, detail.Steps)
			}
			cp := findStep(detail.Steps, BackupStepCopy)
			if cp == nil || cp.Result != tc.checkStep {
				t.Fatalf("copy step = %+v, want %s", cp, tc.checkStep)
			}
		})
	}
}

func TestSnapshotCleanupOnCancel(t *testing.T) {
	h := newHarness(t)
	pool := filepath.Join(h.dir, "pool")
	sub := filepath.Join(pool, "photos")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	fs := newFakeSnapshots(MountedArray{Mountpoint: pool, Role: storage.RolePool, Label: "Pool"})
	fs.subs[pool] = []Subvolume{{ID: "2", Path: sub}}
	h.svc.SetSnapshots(fs)

	launched := make(chan struct{})
	h.setActive(true)
	h.setState(func(spec *runfile.Spec) *runfile.State {
		close(launched)
		now := h.clock()
		return &runfile.State{
			Version: runfile.Version, RunID: spec.RunID, StartedAt: now, UpdatedAt: now,
			Items: []runfile.Item{{Kind: runfile.ItemFolder, Destination: "Repo", Label: "Photos", Path: sub, Result: runfile.ResultRunning}},
		}
	})
	h.fake.On("systemctl", "stop").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		h.setActive(false)
		return cmdrunner.Result{}, nil
	})

	d := h.dest(resticInput("Repo", "/tmp/repo", resticPass))
	b, err := h.svc.Create(context.Background(), BackupInput{
		Name: "CancelMe", DestinationIds: []int64{d.Id},
		Sources: []SourceInput{{Kind: SourcePath, Path: sub}},
	})
	if err != nil {
		t.Fatal(err)
	}
	runID, err := h.svc.Trigger(context.Background(), b.Id, TriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	<-launched
	if err := h.svc.Cancel(context.Background(), b.Id); err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()

	r := h.runRow(runID)
	if r.Result != ResultCancelled {
		t.Fatalf("result = %s, want cancelled", r.Result)
	}
	ents, _ := listRunSnapshotsOn(pool)
	if len(ents) != 0 {
		t.Fatalf("leftover snapshots after cancel: %+v", ents)
	}
	detail, err := h.svc.RunDetail(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := findStep(detail.Steps, BackupStepCleanup)
	if cleanup == nil || cleanup.Result != BackupStepSuccess || cleanup.Count != 1 {
		t.Fatalf("cleanup step = %+v", cleanup)
	}
}

func TestSweepSnapshotsAndLeftoverProblem(t *testing.T) {
	h := newHarness(t)
	h.withNotifier()
	pool := filepath.Join(h.dir, "pool")
	snapsDir := filepath.Join(pool, storage.SnapshotsDir)
	staleSnap := filepath.Join(snapsDir, "2@run-10")
	activeSnap := filepath.Join(snapsDir, "3@run-99")
	stuckSnap := filepath.Join(snapsDir, "4@run-11")
	manualSnap := filepath.Join(snapsDir, "manual-keep")
	for _, p := range []string{staleSnap, activeSnap, stuckSnap, manualSnap} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	fs := newFakeSnapshots(MountedArray{Mountpoint: pool, Role: storage.RolePool, Label: "Pool"})
	fs.delErr[stuckSnap] = errors.New("device busy")
	h.svc.SetSnapshots(fs)

	// Mark run 99 as active so sweep must leave it untouched.
	h.svc.mu.Lock()
	h.svc.running[1] = 99
	h.svc.mu.Unlock()

	h.svc.sweepSnapshots(context.Background(), 0)

	if _, err := os.Stat(staleSnap); !os.IsNotExist(err) {
		t.Fatalf("stale snapshot %s was not deleted", staleSnap)
	}
	if _, err := os.Stat(activeSnap); err != nil {
		t.Fatalf("active run snapshot %s was deleted", activeSnap)
	}
	if _, err := os.Stat(manualSnap); err != nil {
		t.Fatalf("non-run snapshot %s was deleted", manualSnap)
	}
	if !h.open("snapshot-left:pool") {
		t.Fatal("expected snapshot-left:pool problem to be open")
	}
	ps, err := h.notify.OpenProblems(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	foundCode := false
	for _, p := range ps {
		if p.Key == "snapshot-left:pool" && p.Code == notifications.CodeSnapshotLeft {
			foundCode = true
		}
	}
	if !foundCode {
		t.Fatalf("snapshot-left:pool missing CodeSnapshotLeft: %+v", ps)
	}

	// Once the stuck snapshot can be deleted, the next sweep resolves the problem.
	delete(fs.delErr, stuckSnap)
	h.svc.sweepSnapshots(context.Background(), 0)
	if _, err := os.Stat(stuckSnap); !os.IsNotExist(err) {
		t.Fatalf("stuck snapshot %s was not deleted on retry", stuckSnap)
	}
	if h.open("snapshot-left:pool") {
		t.Fatal("expected snapshot-left:pool problem to be resolved")
	}
}

func TestSnapshotFailureMarksFolderFailedNeverLive(t *testing.T) {
	h := newHarness(t)
	pool := filepath.Join(h.dir, "pool")
	sub := filepath.Join(pool, "media")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	fs := newFakeSnapshots(MountedArray{Mountpoint: pool, Role: storage.RolePool, Label: "Pool"})
	fs.subs[pool] = []Subvolume{{ID: "2", Path: sub}}
	fs.snapErr[sub] = errors.New("read-only filesystem")
	h.svc.SetSnapshots(fs)
	h.setState(func(spec *runfile.Spec) *runfile.State {
		return finalState(spec, runfile.ResultFailure, runfile.ResultSuccess)
	})

	d := h.dest(resticInput("Repo", "/tmp/repo", resticPass))
	b, err := h.svc.Create(context.Background(), BackupInput{
		Name: "SnapFail", DestinationIds: []int64{d.Id},
		Sources: []SourceInput{{Kind: SourcePath, Path: sub}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.run(b.Id)
	if r.Result != ResultFailure {
		t.Fatalf("result = %s, want failure", r.Result)
	}
	spec := h.lastSpec()
	if spec.Folders[0].Fail == "" {
		t.Fatal("folder whose snapshot failed was not marked Fail (must never fall back to live read)")
	}
	h.mu.Lock()
	binds := bindArgs(h.launches[len(h.launches)-1])
	h.mu.Unlock()
	if len(binds) != 0 {
		t.Fatalf("failed snapshot should produce no binds, got %v", binds)
	}
	detail, err := h.svc.RunDetail(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	sn := findStep(detail.Steps, BackupStepSnapshots)
	if sn == nil || sn.Result != BackupStepFailure {
		t.Fatalf("snapshots step = %+v, want failure", sn)
	}
}

func TestExt4OnlyRunCountsLiveFoldersWithoutSnapshots(t *testing.T) {
	h := newHarness(t)
	fs := newFakeSnapshots(MountedArray{Mountpoint: filepath.Join(h.dir, "pool"), Role: storage.RolePool, Label: "Pool"})
	h.svc.SetSnapshots(fs)
	h.setState(succeed)

	b := h.backup("Ext4Only")
	r := h.run(b.Id)
	if r.Result != ResultSuccess {
		t.Fatalf("result = %s, err = %s", r.Result, r.Error)
	}
	if len(fs.snaps) != 0 {
		t.Fatalf("ext4-only run took snapshots: %+v", fs.snaps)
	}
	h.mu.Lock()
	binds := bindArgs(h.launches[len(h.launches)-1])
	h.mu.Unlock()
	if len(binds) != 0 {
		t.Fatalf("ext4-only run emitted binds: %v", binds)
	}
	detail, err := h.svc.RunDetail(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Steps) != 1 || detail.Steps[0].Kind != BackupStepCopy || detail.Steps[0].Count != 1 || detail.Steps[0].LiveCount != 1 {
		t.Fatalf("steps = %+v, want single copy step with count=1 live=1", detail.Steps)
	}
}

func TestCachePast90PercentLogsWarning(t *testing.T) {
	h := newHarness(t)
	var logs bytes.Buffer
	h.svc.log = slog.New(slog.NewTextHandler(&logs, nil))

	cache := filepath.Join(h.dir, "cache")
	sub := filepath.Join(cache, "appdata", "db")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	fs := newFakeSnapshots(MountedArray{Mountpoint: cache, Role: storage.RoleCache, Label: "Cache", UsedPercent: 92.4})
	fs.subs[cache] = []Subvolume{{ID: "7", Path: sub}}
	h.svc.SetSnapshots(fs)
	h.setState(succeed)

	d := h.dest(resticInput("Repo", "/tmp/repo", resticPass))
	b, err := h.svc.Create(context.Background(), BackupInput{
		Name: "CacheWarn", DestinationIds: []int64{d.Id},
		Sources: []SourceInput{{Kind: SourcePath, Path: sub}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := h.run(b.Id); r.Result != ResultSuccess {
		t.Fatalf("result = %s, err = %s", r.Result, r.Error)
	}
	if !strings.Contains(logs.String(), "past 90% full") {
		t.Fatalf("expected >90%% cache warning in run logs, got:\n%s", logs.String())
	}
}

func TestFormatBindReadOnly(t *testing.T) {
	if got := formatBindReadOnly("/pool/.snapshots/2@run-1/photos", "/pool/media/photos"); got != "/pool/.snapshots/2@run-1/photos:/pool/media/photos" {
		t.Fatalf("plain = %q", got)
	}
	if got := formatBindReadOnly("/pool/.snapshots/2@run-1/my photos", "/pool/media/my photos"); got != `/pool/.snapshots/2@run-1/my\ photos:/pool/media/my\ photos` {
		t.Fatalf("with space = %q", got)
	}
}

package backups

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/stackbackup"
)

func makeTestStackJSON(t *testing.T, snap StackSnapshot) json.RawMessage {
	t.Helper()
	b, err := EncodeStackSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	return json.RawMessage(b)
}

func waitRestoreDone(t *testing.T, svc *Service, id int64) BackupRestoreOperation {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		op, err := svc.GetRestore(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if op.Result != RestoreResultRunning {
			return op
		}
		time.Sleep(10 * time.Millisecond)
	}
	op, _ := svc.GetRestore(context.Background(), id)
	t.Fatalf("restore %d did not finish: %+v", id, op)
	return op
}

func TestMissingArrayMountDetection(t *testing.T) {
	t.Parallel()
	mounted := []string{"/pool", "/cache"}
	known := []string{"/pool", "/pool2", "/cache"}

	cases := []struct {
		path string
		want string
	}{
		{"/pool/pgcheck", ""},
		{"/cache/appdata/stacks/pgcheck/root/var/backup", ""},
		{"/pool2/media", "/pool2"},
		{"/pool3/other", "/pool3"},
		{"/cache2/data", "/cache2"},
		{"/var/mnt/oldpool/data", "/var/mnt/oldpool"},
		{"/var/lib/homelab/appdata/stacks/pgcheck", ""},
	}
	for _, tc := range cases {
		if got := missingArrayMount(tc.path, mounted, known); got != tc.want {
			t.Errorf("missingArrayMount(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func addRestoreResticDest(h *harness, name, repo string) Destination {
	h.t.Helper()
	return h.dest(DestinationInput{
		Name: name,
		Kind: KindRestic,
		Restic: &ResticInput{
			Intent:     IntentExisting,
			Repository: repo,
			Password:   "restic-secret",
		},
	})
}

func TestPlanRestoreChecklistVersionAndMissingArray(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	h.stacks.stateRoot = filepath.Join(h.dir, "appdata", "stacks")
	h.stacks.installed = map[string]bool{"already": true}

	d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))

	pgSnap := makeTestStackJSON(t, StackSnapshot{
		Format:      1,
		Stack:       "pgcheck",
		Source:      "git+file:///src/pgcheck",
		URL:         "git+file:///src/pgcheck?rev=aaa",
		Commit:      "0123456789abcdef0123456789abcdef01234567",
		Manifest:    json.RawMessage(`{"version":"1.4","name":"pgcheck"}`),
		CoreVersion: "0.7.10",
		Folders: []StackSnapshotFolder{
			{Key: "PGDATA", Label: "PostgreSQL", HostPath: "/pool2/pgcheck", Kind: FolderKindPathVariable, Variable: "PGDATA", SnapshotPath: "/stack/PGDATA"},
			{Key: "/var/backup/pgcheck", Label: "Dump", HostPath: "/old/root/var/backup/pgcheck", Kind: FolderKindState, ContainerPath: "/var/backup/pgcheck", SnapshotPath: "/stack/var/backup/pgcheck"},
		},
	})
	newerFormat := json.RawMessage(`{"format":2,"stack":"future-fmt","core_version":"0.9.0"}`)
	newerManifest := makeTestStackJSON(t, StackSnapshot{
		Format:      1,
		Stack:       "future-manifest",
		Source:      "git+file:///src/fm",
		URL:         "git+file:///src/fm",
		Commit:      "0123456789abcdef0123456789abcdef01234567",
		Manifest:    json.RawMessage(`{"version":"2.0","name":"future-manifest"}`),
		CoreVersion: "0.9.5",
	})
	alreadySnap := makeTestStackJSON(t, StackSnapshot{
		Format:      1,
		Stack:       "already",
		Source:      "git+file:///src/already",
		URL:         "git+file:///src/already",
		Commit:      "0123456789abcdef0123456789abcdef01234567",
		Manifest:    json.RawMessage(`{"version":"1.4","name":"already"}`),
		CoreVersion: "0.7.10",
	})

	h.setState(func(spec *runfile.Spec) *runfile.State {
		if spec.RestorePlan == nil {
			return nil
		}
		now := h.clock()
		return &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: runfile.ResultSuccess,
			RestorePlan: &runfile.RestorePlanResult{
				ServerID: "srv-old",
				Stacks: []runfile.RestorePlanStack{
					{
						Stack: "pgcheck", SnapshotID: "snap-pg", ShortID: "snap-pg", TakenAt: now,
						StackJSON:   pgSnap,
						FolderSizes: map[string]int64{"/stack/PGDATA": 4096, "/stack/var/backup/pgcheck": 512},
					},
					{Stack: "future-fmt", SnapshotID: "snap-f2", ShortID: "snap-f2", TakenAt: now, StackJSON: newerFormat},
					{Stack: "future-manifest", SnapshotID: "snap-m2", ShortID: "snap-m2", TakenAt: now, StackJSON: newerManifest},
					{Stack: "already", SnapshotID: "snap-al", ShortID: "snap-al", TakenAt: now, StackJSON: alreadySnap},
				},
			},
		}
	})

	plan, err := h.svc.PlanRestore(ctx, d.Id, RestorePlanInput{ServerId: "srv-old", AllStacks: true})
	if err != nil {
		t.Fatalf("PlanRestore: %v", err)
	}
	if len(plan.Stacks) != 4 {
		t.Fatalf("stacks = %d, want 4", len(plan.Stacks))
	}

	pg := plan.Stacks[0]
	if pg.ErrorCode != RestorePlanErrNone || len(pg.Folders) != 2 {
		t.Fatalf("pgcheck plan = %+v", pg)
	}
	if !pg.Folders[0].MissingArray || pg.Folders[0].MissingArrayPath != "/pool2" || pg.Folders[0].SizeBytes != 4096 {
		t.Errorf("PGDATA folder = %+v, want MissingArray=/pool2 SizeBytes=4096", pg.Folders[0])
	}
	wantStateTarget := filepath.Join(h.stacks.stateRoot, "pgcheck", "root", "var", "backup", "pgcheck")
	if pg.Folders[1].DefaultTarget != wantStateTarget || pg.Folders[1].MissingArray || pg.Folders[1].SizeBytes != 512 {
		t.Errorf("state folder = %+v, want target %s SizeBytes=512", pg.Folders[1], wantStateTarget)
	}

	f2 := plan.Stacks[1]
	if f2.ErrorCode != RestorePlanErrUpdateRequired || f2.Error != "Update this server to core 0.9.0 or later first" {
		t.Errorf("format 2 stack = %+v", f2)
	}
	m2 := plan.Stacks[2]
	if m2.ErrorCode != RestorePlanErrUpdateRequired || m2.Error != "Update this server to core 0.9.5 or later first" {
		t.Errorf("manifest 2.0 stack = %+v", m2)
	}
	al := plan.Stacks[3]
	if !al.Installed || al.ErrorCode != RestorePlanErrAlreadyInstalled {
		t.Errorf("already installed stack = %+v", al)
	}
}

func TestStartRestoreMultiStackOverridesSkipAndPostRestoreHook(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	h.stacks.stateRoot = filepath.Join(h.dir, "appdata", "stacks")
	h.stacks.hooks = map[string]stackbackup.Hooks{
		"pgcheck": {Restored: "pg-restored.service"},
	}
	d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))

	origPG := filepath.Join(h.dir, "orig-pg")
	newPG := filepath.Join(h.dir, "new-pg")
	origMedia := filepath.Join(h.dir, "orig-media")

	pgSnap := makeTestStackJSON(t, StackSnapshot{
		Format:      1,
		Stack:       "pgcheck",
		Source:      "git+file:///src/pgcheck",
		URL:         "git+file:///src/pgcheck?rev=aaa",
		Commit:      "0123456789abcdef0123456789abcdef01234567",
		Manifest:    json.RawMessage(`{"version":"1.4","name":"pgcheck"}`),
		CoreVersion: "0.7.10",
		NixpkgsRev:  "fedcba9876543210fedcba9876543210fedcba98",
		Variables: []stackbackup.Var{
			{Name: "PGDATA", Value: origPG},
			{Name: "PG_NOTE", Value: "secret-val", Secret: true},
		},
		Links: []stackbackup.Link{{From: "immich", To: "pgcheck"}},
		Folders: []StackSnapshotFolder{
			{Key: "PGDATA", Label: "PostgreSQL", HostPath: origPG, Kind: FolderKindPathVariable, Variable: "PGDATA", SnapshotPath: "/stack/PGDATA"},
			{Key: "/var/backup/pgcheck", Label: "Dump", HostPath: "/old/dump", Kind: FolderKindState, ContainerPath: "/var/backup/pgcheck", SnapshotPath: "/stack/var/backup/pgcheck"},
		},
	})
	imSnap := makeTestStackJSON(t, StackSnapshot{
		Format:      1,
		Stack:       "immich",
		Source:      "git+file:///src/immich",
		URL:         "git+file:///src/immich?rev=bbb",
		Commit:      "1111111111111111111111111111111111111111",
		Manifest:    json.RawMessage(`{"version":"1.4","name":"immich"}`),
		CoreVersion: "0.7.10",
		Variables:   []stackbackup.Var{{Name: "MEDIA", Value: origMedia}},
		Folders: []StackSnapshotFolder{
			{Key: "MEDIA", Label: "Library", HostPath: origMedia, Kind: FolderKindPathVariable, Variable: "MEDIA", SnapshotPath: "/stack/MEDIA"},
		},
	})

	h.setState(func(spec *runfile.Spec) *runfile.State {
		now := h.clock()
		if spec.RestorePlan != nil {
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: runfile.ResultSuccess,
				RestorePlan: &runfile.RestorePlanResult{
					ServerID: "srv-old",
					Stacks: []runfile.RestorePlanStack{
						{Stack: "pgcheck", SnapshotID: "snap-pg", ShortID: "snap-pg", TakenAt: now, StackJSON: pgSnap},
						{Stack: "immich", SnapshotID: "snap-im", ShortID: "snap-im", TakenAt: now, StackJSON: imSnap},
					},
				},
			}
		}
		if spec.RestoreStacks != nil {
			items := []runfile.Item{{Kind: runfile.ItemDestination, Destination: "repo", Result: runfile.ResultSuccess}}
			for _, f := range spec.RestoreStacks.Folders {
				items = append(items, runfile.Item{
					Kind: runfile.ItemFolder, Destination: "repo", Label: f.Label, Path: f.TargetPath,
					Result: runfile.ResultSuccess, Files: 3, Bytes: 1024,
				})
			}
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: runfile.ResultSuccess, Items: items,
			}
		}
		return nil
	})

	op, err := h.svc.StartRestore(ctx, d.Id, RestoreStartInput{
		ServerId: "srv-old",
		Stacks: []RestoreStackRequest{
			{
				Stack:      "pgcheck",
				SnapshotId: "snap-pg",
				Folders:    []RestoreFolderOverride{{Key: "PGDATA", Target: newPG}},
			},
			{
				Stack:      "immich",
				SnapshotId: "snap-im",
				Folders:    []RestoreFolderOverride{{Key: "MEDIA", Skip: true}},
			},
		},
	})
	if err != nil {
		t.Fatalf("StartRestore: %v", err)
	}
	done := waitRestoreDone(t, h.svc, op.Id)
	if done.Result != RestoreResultSuccess {
		t.Fatalf("restore ended %s: %s (stacks=%+v)", done.Result, done.Error, done.Stacks)
	}

	// Verify restore runner ran only for pgcheck (immich's only folder was skipped),
	// with restore capabilities and ReadWritePaths for newPG.
	h.mu.Lock()
	var restoreLaunchArgs [][]string
	var restoreSpecs []*runfile.Spec
	for i, sp := range h.specs {
		if sp.RestoreStacks != nil {
			restoreSpecs = append(restoreSpecs, sp)
			restoreLaunchArgs = append(restoreLaunchArgs, h.launches[i].Args)
		}
	}
	h.mu.Unlock()
	if len(restoreSpecs) != 1 || restoreSpecs[0].RestoreStacks.Stack != "pgcheck" || len(restoreSpecs[0].RestoreStacks.Folders) != 2 {
		t.Fatalf("restore specs = %+v, want 1 spec for pgcheck with 2 folders", restoreSpecs)
	}
	joined := strings.Join(restoreLaunchArgs[0], " ")
	if !strings.Contains(joined, "CAP_CHOWN") || !strings.Contains(joined, "ReadWritePaths=-"+newPG) {
		t.Errorf("restore systemd-run args missing CAP_CHOWN or ReadWritePaths for %s:\n%s", newPG, joined)
	}

	// Verify PGDATA variable was updated to newPG in InstallFromBackup.
	h.stacks.mu.Lock()
	defer h.stacks.mu.Unlock()
	if len(h.stacks.installedSnaps) != 2 {
		t.Fatalf("installedSnaps = %d, want 2", len(h.stacks.installedSnaps))
	}
	gotPGData := ""
	for _, v := range h.stacks.installedSnaps[0].Variables {
		if v.Name == "PGDATA" {
			gotPGData = v.Value
		}
	}
	if gotPGData != newPG {
		t.Errorf("installed PGDATA = %q, want overridden %q", gotPGData, newPG)
	}
	if !slices.Equal(h.stacks.startedStacks, []string{"pgcheck", "immich"}) {
		t.Errorf("startedStacks = %v, want [pgcheck immich]", h.stacks.startedStacks)
	}
	if !slices.Equal(h.stacks.restored, []string{"pgcheck/pg-restored.service"}) {
		t.Errorf("backup.restored hooks = %v, want [pgcheck/pg-restored.service]", h.stacks.restored)
	}
	if len(h.stacks.restoredLinks) != 1 || h.stacks.restoredLinks[0].From != "immich" || h.stacks.restoredLinks[0].To != "pgcheck" {
		t.Errorf("restoredLinks = %+v", h.stacks.restoredLinks)
	}
}

func TestStartRestoreFailureIsolatesSingleStack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	h.stacks.stateRoot = filepath.Join(h.dir, "appdata", "stacks")
	h.stacks.startErr = map[string]error{"bad": errors.New("container failed health check")}
	d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))

	mkSnap := func(name string) json.RawMessage {
		return makeTestStackJSON(t, StackSnapshot{
			Format: 1, Stack: name, Source: "git+file:///src/" + name, URL: "git+file:///src/" + name,
			Commit: "0123456789abcdef0123456789abcdef01234567", Manifest: json.RawMessage(`{"version":"1.4","name":"` + name + `"}`),
			CoreVersion: "0.7.10",
		})
	}
	h.setState(func(spec *runfile.Spec) *runfile.State {
		now := h.clock()
		if spec.RestorePlan != nil {
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: runfile.ResultSuccess,
				RestorePlan: &runfile.RestorePlanResult{
					ServerID: "srv-old",
					Stacks: []runfile.RestorePlanStack{
						{Stack: "bad", SnapshotID: "snap-bad", ShortID: "snap-bad", TakenAt: now, StackJSON: mkSnap("bad")},
						{Stack: "good", SnapshotID: "snap-good", ShortID: "snap-good", TakenAt: now, StackJSON: mkSnap("good")},
					},
				},
			}
		}
		return nil
	})

	op, err := h.svc.StartRestore(ctx, d.Id, RestoreStartInput{ServerId: "srv-old", AllStacks: true})
	if err != nil {
		t.Fatalf("StartRestore: %v", err)
	}
	done := waitRestoreDone(t, h.svc, op.Id)
	if done.Result != RestoreResultPartial {
		t.Fatalf("result = %s, want partial (%+v)", done.Result, done)
	}
	if done.Stacks[0].Result != RestoreItemFailure || !strings.Contains(done.Stacks[0].Error, "health check") {
		t.Errorf("bad stack = %+v", done.Stacks[0])
	}
	if done.Stacks[1].Result != RestoreItemSuccess {
		t.Errorf("good stack = %+v, want success despite first stack failure", done.Stacks[1])
	}
}

func TestStartRestoreRefusesNewerFormatAndMissingArray(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	h.stacks.stateRoot = filepath.Join(h.dir, "appdata", "stacks")
	d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))

	// Newer format snapshot is refused synchronously with D17 message.
	h.setState(func(spec *runfile.Spec) *runfile.State {
		now := h.clock()
		return &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: runfile.ResultSuccess,
			RestorePlan: &runfile.RestorePlanResult{
				ServerID: "srv-old",
				Stacks: []runfile.RestorePlanStack{
					{Stack: "pgcheck", SnapshotID: "snap-new", StackJSON: json.RawMessage(`{"format":2,"stack":"pgcheck","core_version":"0.9.0"}`)},
				},
			},
		}
	})
	_, err := h.svc.StartRestore(ctx, d.Id, RestoreStartInput{Stacks: []RestoreStackRequest{{Stack: "pgcheck", SnapshotId: "snap-new"}}})
	var inv *InvalidError
	if !errors.As(err, &inv) || inv.Code != "update_required" || inv.Msg != "Update this server to core 0.9.0 or later first" {
		t.Fatalf("newer format err = %v, want InvalidError(update_required)", err)
	}

	// Target on missing array is refused unless changed or skipped.
	missingSnap := makeTestStackJSON(t, StackSnapshot{
		Format: 1, Stack: "pgcheck", Source: "git+file:///src/pgcheck", URL: "git+file:///src/pgcheck",
		Commit: "0123456789abcdef0123456789abcdef01234567", Manifest: json.RawMessage(`{"version":"1.4","name":"pgcheck"}`),
		CoreVersion: "0.7.10",
		Folders: []StackSnapshotFolder{
			{Key: "PGDATA", Label: "PostgreSQL", HostPath: "/pool2/pgcheck", Kind: FolderKindPathVariable, Variable: "PGDATA", SnapshotPath: "/stack/PGDATA"},
		},
	})
	h.setState(func(spec *runfile.Spec) *runfile.State {
		now := h.clock()
		return &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: runfile.ResultSuccess,
			RestorePlan: &runfile.RestorePlanResult{
				ServerID: "srv-old",
				Stacks:   []runfile.RestorePlanStack{{Stack: "pgcheck", SnapshotID: "snap-pg", StackJSON: missingSnap}},
			},
		}
	})
	_, err = h.svc.StartRestore(ctx, d.Id, RestoreStartInput{Stacks: []RestoreStackRequest{{Stack: "pgcheck", SnapshotId: "snap-pg"}}})
	if !errors.As(err, &inv) || inv.Code != "missing_array" {
		t.Fatalf("missing array err = %v, want InvalidError(missing_array)", err)
	}
}

func TestCancelRestoreStopsRemainingStacks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	h.stacks.stateRoot = filepath.Join(h.dir, "appdata", "stacks")
	block := make(chan struct{})
	h.stacks.startBlock = map[string]chan struct{}{"first": block}
	d := addRestoreResticDest(h, "repo", filepath.Join(h.dir, "repo"))

	mkSnap := func(name string) json.RawMessage {
		return makeTestStackJSON(t, StackSnapshot{
			Format: 1, Stack: name, Source: "git+file:///src/" + name, URL: "git+file:///src/" + name,
			Commit: "0123456789abcdef0123456789abcdef01234567", Manifest: json.RawMessage(`{"version":"1.4","name":"` + name + `"}`),
			CoreVersion: "0.7.10",
		})
	}
	h.setState(func(spec *runfile.Spec) *runfile.State {
		now := h.clock()
		return &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: runfile.ResultSuccess,
			RestorePlan: &runfile.RestorePlanResult{
				ServerID: "srv-old",
				Stacks: []runfile.RestorePlanStack{
					{Stack: "first", SnapshotID: "snap-1", StackJSON: mkSnap("first")},
					{Stack: "second", SnapshotID: "snap-2", StackJSON: mkSnap("second")},
				},
			},
		}
	})

	op, err := h.svc.StartRestore(ctx, d.Id, RestoreStartInput{ServerId: "srv-old", AllStacks: true})
	if err != nil {
		t.Fatal(err)
	}
	// Wait until first stack enters starting phase.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := h.svc.GetRestore(ctx, op.Id)
		if cur.Stacks[0].Phase == RestorePhaseStarting {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := h.svc.CancelRestore(ctx, op.Id); err != nil {
		t.Fatalf("CancelRestore: %v", err)
	}
	done := waitRestoreDone(t, h.svc, op.Id)
	if done.Result != RestoreResultCancelled {
		t.Fatalf("result = %s, want cancelled", done.Result)
	}
	if done.Stacks[0].Result != RestoreItemCancelled || done.Stacks[1].Result != RestoreItemCancelled {
		t.Errorf("stacks = %+v, want both cancelled", done.Stacks)
	}
}

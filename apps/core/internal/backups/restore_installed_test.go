package backups

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/stackbackup"
)

type fakeInstalledRestorer struct {
	*fakeStacks

	rmu        sync.Mutex
	info       map[string]stackbackup.InstalledRestoreInfo
	prepErr    error
	commitErr  error
	prepSpecs  []stackbackup.InstalledRestoreSpec
	committed  []string
	aborted    []string
	stagingDir string
}

func (f *fakeInstalledRestorer) InstalledRestoreInfo(_ context.Context, name, _ string, _ time.Time) (stackbackup.InstalledRestoreInfo, error) {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return f.info[name], nil
}

func (f *fakeInstalledRestorer) PrepareInstalledRestore(_ context.Context, spec stackbackup.InstalledRestoreSpec) (*PreparedInstalledRestore, error) {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	f.prepSpecs = append(f.prepSpecs, spec)
	if f.prepErr != nil {
		return nil, f.prepErr
	}
	info := f.info[spec.Name]
	staging := f.stagingDir
	if staging == "" {
		staging = filepath.Join(filepath.Dir(info.StateDir), spec.Name+".restore")
	}
	return &PreparedInstalledRestore{
		Name:        spec.Name,
		StateDir:    info.StateDir,
		StagingDir:  staging,
		PreviousDir: filepath.Join(filepath.Dir(info.StateDir), spec.Name+".old"),
		OnSystem:    info.OnSystem,
		Autostart:   info.Autostart,
	}, nil
}

func (f *fakeInstalledRestorer) CommitInstalledRestore(_ context.Context, prep *PreparedInstalledRestore) error {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	if f.commitErr != nil {
		return f.commitErr
	}
	f.committed = append(f.committed, prep.Name)
	return nil
}

func (f *fakeInstalledRestorer) AbortInstalledRestore(_ context.Context, prep *PreparedInstalledRestore) {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	if prep != nil {
		f.aborted = append(f.aborted, prep.Name)
	}
}

func TestInstalledRestorePlanAndLifecycle(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "appdata", "photos")
	mediaDir := filepath.Join(tmp, "pool", "photos")
	stagingDir := filepath.Join(tmp, "appdata", "photos.restore")

	restorer := &fakeInstalledRestorer{
		fakeStacks: h.stacks,
		stagingDir: stagingDir,
		info: map[string]stackbackup.InstalledRestoreInfo{
			"photos": {
				Installed:       true,
				StateDir:        stateDir,
				Autostart:       true,
				Running:         true,
				InstalledCommit: "1111111111111111111111111111111111111111",
				PathValues:      map[string]string{"UPLOAD_LOCATION": mediaDir},
			},
		},
	}
	h.svc.stacks = restorer

	var resticDest DestinationCreated
	if code, m := call(t, h, "POST", "/api/backup-destinations", body(t, resticInput("Offsite", "/mnt/usb/repo", "pw")), &resticDest); code != 201 {
		t.Fatalf("create restic destination = %d %v", code, m)
	}

	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	snapMeta := StackSnapshot{
		Format:      StackSnapshotFormat,
		Stack:       "photos",
		Source:      "github:example/stack-photos",
		URL:         "github:example/stack-photos/1111111111111111111111111111111111111111",
		Commit:      "1111111111111111111111111111111111111111",
		Manifest:    json.RawMessage(`{"version":"1.4","name":"photos"}`),
		CoreVersion: "0.7.10",
		TakenAt:     now,
		Folders: []StackSnapshotFolder{
			{
				Key: "/var/lib/photos", Label: "Database", Kind: FolderKindState,
				ContainerPath: "/var/lib/photos", HostPath: "/old/appdata/photos/root/var/lib/photos",
				SnapshotPath: "/stack/var/lib/photos",
			},
			{
				Key: "UPLOAD_LOCATION", Label: "Library", Kind: FolderKindPathVariable,
				Variable: "UPLOAD_LOCATION", HostPath: "/oldpool/photos",
				SnapshotPath: "/stack/UPLOAD_LOCATION",
			},
		},
	}
	rawSnapMeta, err := EncodeStackSnapshot(snapMeta)
	if err != nil {
		t.Fatal(err)
	}

	var restoreSpecs []*runfile.RestoreSpec
	var specMu sync.Mutex
	h.setState(func(spec *runfile.Spec) *runfile.State {
		st := &runfile.State{Version: runfile.Version, StartedAt: now, UpdatedAt: now, Result: runfile.ResultSuccess, Items: []runfile.Item{}}
		if spec.Browse != nil && spec.Browse.Mode == runfile.BrowseModeSnapshot {
			st.Browse = &runfile.BrowseResult{
				Status: runfile.BrowseStatusOK,
				Snapshot: &runfile.BrowseSnapshotDetail{
					ID: "aaaa1111", ShortID: "aaaa1111", Kind: "stack", Time: now,
					Stack: "photos", Commit: snapMeta.Commit, CoreVersion: "0.7.10", Format: 1,
					Folders: []runfile.BrowseSnapshotFolder{
						{Key: "/var/lib/photos", Label: "Database", Kind: FolderKindState, ContainerPath: "/var/lib/photos", HostPath: "/old/appdata/photos/root/var/lib/photos", SnapshotPath: "/stack/var/lib/photos", Size: 2048, Files: 4},
						{Key: "UPLOAD_LOCATION", Label: "Library", Kind: FolderKindPathVariable, Variable: "UPLOAD_LOCATION", HostPath: "/oldpool/photos", SnapshotPath: "/stack/UPLOAD_LOCATION", Size: 8192, Files: 10},
					},
				},
			}
			return st
		}
		if spec.Restore != nil {
			specMu.Lock()
			cp := *spec.Restore
			cp.Folders = append([]runfile.RestoreFolder(nil), spec.Restore.Folders...)
			restoreSpecs = append(restoreSpecs, &cp)
			specMu.Unlock()
			if spec.Restore.MetaPath != "" {
				_ = os.WriteFile(spec.Restore.MetaPath, rawSnapMeta, 0o600)
			}
			st.Restore = &runfile.RestoreResult{Status: runfile.RestoreStatusOK}
		}
		return st
	})

	// 1. Installed restore plan resolves current state dir and current path variable value.
	var plan InstalledRestorePlan
	if code, m := call(t, h, "GET", fmt.Sprintf("/api/backup-destinations/%d/browse/snapshots/aaaa1111/installed-plan", resticDest.Destination.Id), "", &plan); code != 200 {
		t.Fatalf("installed-plan = %d %v", code, m)
	}
	if !plan.Installed || plan.StateDir != stateDir || len(plan.Folders) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.Folders[0].DefaultTarget != filepath.Join(stateDir, "root", "var", "lib", "photos") {
		t.Fatalf("state folder target = %q", plan.Folders[0].DefaultTarget)
	}
	if plan.Folders[1].DefaultTarget != mediaDir {
		t.Fatalf("path_variable target = %q, want %q", plan.Folders[1].DefaultTarget, mediaDir)
	}

	// 2. Start installed restore skipping UPLOAD_LOCATION.
	var job InstalledRestoreJob
	req := InstalledRestoreRequest{
		Snapshot: "aaaa1111",
		Folders:  []InstalledRestoreFolderChoice{{Key: "UPLOAD_LOCATION", Skip: true}},
	}
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore-installed", resticDest.Destination.Id), body(t, req), &job); code != 202 {
		t.Fatalf("start restore = %d %v", code, m)
	}

	// Poll until finished.
	deadline := time.Now().Add(5 * time.Second)
	for job.Status == InstalledRestoreRunning && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		if code, m := call(t, h, "GET", "/api/backup-restores/installed/"+job.Id, "", &job); code != 200 {
			t.Fatalf("get restore = %d %v", code, m)
		}
	}
	if job.Status != InstalledRestoreSuccess || !job.Started {
		t.Fatalf("job = %+v, want success & started", job)
	}
	if !slices.Equal(job.RestoredFolders, []string{"/var/lib/photos"}) || !slices.Equal(job.SkippedFolders, []string{"UPLOAD_LOCATION"}) {
		t.Fatalf("folders = restored:%v skipped:%v", job.RestoredFolders, job.SkippedFolders)
	}
	if len(restorer.committed) != 1 || restorer.committed[0] != "photos" {
		t.Fatalf("committed = %v, want [photos]", restorer.committed)
	}
	// Verify runner was launched with restore capabilities (CAP_CHOWN etc.) and ReadWritePaths for stagingDir.
	var sawRestoreUnit bool
	for _, c := range h.fake.CallsMatching("systemd-run") {
		if slices.Contains(c.Args, "--restore") && slices.Contains(c.Args, "ReadWritePaths=-"+stagingDir) {
			sawRestoreUnit = true
			if !slices.Contains(c.Args, "CapabilityBoundingSet="+restoreRunnerCaps) {
				t.Fatalf("restore unit missing restore capabilities: %v", c.Args)
			}
		}
	}
	if !sawRestoreUnit {
		t.Fatalf("expected systemd-run --restore with ReadWritePaths=-%s", stagingDir)
	}
}

func TestInstalledRestoreGuardsAndAbortOnFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "appdata", "photos")

	restorer := &fakeInstalledRestorer{
		fakeStacks: h.stacks,
		info: map[string]stackbackup.InstalledRestoreInfo{
			"photos": {
				Installed:       true,
				StateDir:        stateDir,
				HasPreviousCopy: true,
				NewerCommit:     true,
			},
		},
	}
	h.svc.stacks = restorer

	var resticDest DestinationCreated
	if code, m := call(t, h, "POST", "/api/backup-destinations", body(t, resticInput("Offsite", "/mnt/usb/repo", "pw")), &resticDest); code != 201 {
		t.Fatalf("create restic destination = %d %v", code, m)
	}

	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	snapMeta := StackSnapshot{
		Format: 1, Stack: "photos", Commit: "2222222222222222222222222222222222222222",
		Manifest: json.RawMessage(`{"version":"1.4","name":"photos"}`), TakenAt: now,
		Folders: []StackSnapshotFolder{{
			Key: "/var/lib/photos", Label: "Data", Kind: FolderKindState,
			ContainerPath: "/var/lib/photos", SnapshotPath: "/stack/var/lib/photos",
		}},
	}
	rawMeta, _ := EncodeStackSnapshot(snapMeta)

	failFolderRestore := false
	h.setState(func(spec *runfile.Spec) *runfile.State {
		st := &runfile.State{Version: runfile.Version, StartedAt: now, UpdatedAt: now, Result: runfile.ResultSuccess, Items: []runfile.Item{}}
		if spec.Restore != nil {
			if spec.Restore.MetaPath != "" {
				_ = os.WriteFile(spec.Restore.MetaPath, rawMeta, 0o600)
				st.Restore = &runfile.RestoreResult{Status: runfile.RestoreStatusOK}
				return st
			}
			if failFolderRestore {
				st.Result = runfile.ResultFailure
				st.Restore = &runfile.RestoreResult{Status: runfile.RestoreStatusError, Error: "corrupt pack"}
				return st
			}
			st.Restore = &runfile.RestoreResult{Status: runfile.RestoreStatusOK}
		}
		return st
	})

	// 1. Refused with 409 previous_copy_exists while <name>.old exists.
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore-installed", resticDest.Destination.Id),
		body(t, InstalledRestoreRequest{Snapshot: "aaaa1111"}), nil); code != 409 || m["code"] != "previous_copy_exists" {
		t.Fatalf("expected 409 previous_copy_exists, got %d %v", code, m)
	}

	// 2. Clear previous copy: refused with 409 newer_stack_version unless RestoreVersion is ticked.
	restorer.info["photos"] = stackbackup.InstalledRestoreInfo{
		Installed: true, StateDir: stateDir, HasPreviousCopy: false, NewerCommit: true,
	}
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore-installed", resticDest.Destination.Id),
		body(t, InstalledRestoreRequest{Snapshot: "aaaa1111"}), nil); code != 409 || m["code"] != "newer_stack_version" {
		t.Fatalf("expected 409 newer_stack_version, got %d %v", code, m)
	}

	// 3. Runner failure calls AbortInstalledRestore and leaves old state untouched.
	failFolderRestore = true
	var job InstalledRestoreJob
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore-installed", resticDest.Destination.Id),
		body(t, InstalledRestoreRequest{Snapshot: "aaaa1111", RestoreVersion: true}), &job); code != 202 {
		t.Fatalf("start restore = %d %v", code, m)
	}
	deadline := time.Now().Add(5 * time.Second)
	for job.Status == InstalledRestoreRunning && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		if code, m := call(t, h, "GET", "/api/backup-restores/installed/"+job.Id, "", &job); code != 200 {
			t.Fatalf("get restore = %d %v", code, m)
		}
	}
	if job.Status != InstalledRestoreFailure || !strings.Contains(job.Error, "corrupt pack") {
		t.Fatalf("job = %+v, want failure with corrupt pack", job)
	}
	if len(restorer.aborted) != 1 || len(restorer.committed) != 0 {
		t.Fatalf("aborted=%v committed=%v, want aborted=[photos] committed=[]", restorer.aborted, restorer.committed)
	}

	// 4. Newer snapshot format (D17) is refused with the core update message.
	rawMeta = []byte(`{"format":99,"core_version":"0.9.0","stack":"photos"}`)
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore-installed", resticDest.Destination.Id),
		body(t, InstalledRestoreRequest{Snapshot: "aaaa1111"}), nil); code != 400 || m["code"] != "unsupported_snapshot_format" || !strings.Contains(fmt.Sprint(m["detail"]), "0.9.0") {
		t.Fatalf("expected 400 unsupported_snapshot_format naming 0.9.0, got %d %v", code, m)
	}
}

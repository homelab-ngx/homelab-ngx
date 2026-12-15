package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/stackbackup"
)

func TestInstalledRestoreUnifiedPlanAndLifecycle(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "appdata", "photos")
	mediaDir := filepath.Join(tmp, "pool", "photos")
	stagingDir := filepath.Join(tmp, "appdata", "photos.restore")

	h.stacks.instStagingDir = stagingDir
	h.stacks.installedInfo = map[string]stackbackup.InstalledRestoreInfo{
		"photos": {
			Installed:       true,
			StateDir:        stateDir,
			Autostart:       true,
			Running:         true,
			InstalledCommit: "1111111111111111111111111111111111111111",
			PathValues:      map[string]string{"UPLOAD_LOCATION": mediaDir},
		},
	}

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
	rawSnapMeta := makeTestStackJSON(t, snapMeta)

	h.setState(func(spec *runfile.Spec) *runfile.State {
		if spec.RestorePlan != nil {
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: runfile.ResultSuccess,
				RestorePlan: &runfile.RestorePlanResult{
					ServerID: "srv-1",
					Stacks: []runfile.RestorePlanStack{{
						Stack: "photos", SnapshotID: "aaaa1111", ShortID: "aaaa1111", TakenAt: now,
						StackJSON:   rawSnapMeta,
						FolderSizes: map[string]int64{"/stack/var/lib/photos": 2048, "/stack/UPLOAD_LOCATION": 8192},
					}},
				},
			}
		}
		if spec.RestoreStacks != nil {
			items := []runfile.Item{{Kind: runfile.ItemDestination, Destination: "Offsite", Result: runfile.ResultSuccess}}
			for _, f := range spec.RestoreStacks.Folders {
				items = append(items, runfile.Item{
					Kind: runfile.ItemFolder, Destination: "Offsite", Label: f.Label, Path: f.TargetPath,
					Result: runfile.ResultSuccess, Files: 4, Bytes: 2048,
				})
			}
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: runfile.ResultSuccess, Items: items,
			}
		}
		return nil
	})

	// 1. Unified restore-plan resolves installed stack state dir and path variable value.
	var plan RestorePlan
	planReq := RestorePlanInput{Stacks: []RestoreStackSelection{{Stack: "photos", SnapshotId: "aaaa1111"}}}
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore-plan", resticDest.Destination.Id), body(t, planReq), &plan); code != 200 {
		t.Fatalf("restore-plan = %d %v", code, m)
	}
	if len(plan.Stacks) != 1 || !plan.Stacks[0].Installed || plan.Stacks[0].ErrorCode != RestorePlanErrNone {
		t.Fatalf("plan.Stacks = %+v", plan.Stacks)
	}
	ps := plan.Stacks[0]
	if ps.StateDir != stateDir || !ps.Autostart || !ps.Running || len(ps.Folders) != 2 {
		t.Fatalf("plan stack = %+v", ps)
	}
	if ps.Folders[0].DefaultTarget != filepath.Join(stateDir, "root", "var", "lib", "photos") {
		t.Fatalf("state folder target = %q", ps.Folders[0].DefaultTarget)
	}
	if ps.Folders[1].DefaultTarget != mediaDir {
		t.Fatalf("path_variable target = %q, want %q", ps.Folders[1].DefaultTarget, mediaDir)
	}

	// 2. Start unified restore skipping UPLOAD_LOCATION.
	var op BackupRestoreOperation
	startReq := RestoreStartInput{
		Stacks: []RestoreStackRequest{{
			Stack:      "photos",
			SnapshotId: "aaaa1111",
			Folders:    []RestoreFolderOverride{{Key: "UPLOAD_LOCATION", Skip: true}},
		}},
	}
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore", resticDest.Destination.Id), body(t, startReq), &op); code != 202 {
		t.Fatalf("start restore = %d %v", code, m)
	}

	done := waitRestoreDone(t, h.svc, op.Id)
	if done.Result != RestoreResultSuccess || len(done.Stacks) != 1 {
		t.Fatalf("done = %+v, want success", done)
	}
	item := done.Stacks[0]
	if !item.Installed || item.PreviousCopyPath != filepath.Join(filepath.Dir(stateDir), "photos.old") {
		t.Fatalf("item = %+v", item)
	}
	if len(item.Folders) != 2 || item.Folders[0].Result != BackupItemResult(runfile.ResultSuccess) || !item.Folders[1].Skipped {
		t.Fatalf("folders = %+v", item.Folders)
	}
	if !slices.Equal(h.stacks.instCommitted, []string{"photos"}) {
		t.Fatalf("committed = %v, want [photos]", h.stacks.instCommitted)
	}

	// Verify runner was launched via --mode restore-stacks with CAP_FSETID and stagingDir writable.
	var sawRestoreUnit bool
	for _, c := range h.fake.CallsMatching("systemd-run") {
		if argAfter(c.Args, "--mode") == runfile.ModeRestoreStacks && slices.Contains(c.Args, "ReadWritePaths=-"+stagingDir) {
			sawRestoreUnit = true
			if !slices.Contains(c.Args, "CapabilityBoundingSet="+restoreRunnerCaps) {
				t.Fatalf("restore unit missing CAP_FSETID/restore capabilities: %v", c.Args)
			}
		}
	}
	if !sawRestoreUnit {
		t.Fatalf("expected systemd-run --mode restore-stacks with ReadWritePaths=-%s", stagingDir)
	}

	// Verify /backup-restores lists the unified installed restore operation.
	if list := h.svc.ListRestores(ctx); len(list) != 1 || list[0].Id != op.Id {
		t.Fatalf("ListRestores = %+v", list)
	}
}

func TestInstalledRestoreGuardsHaltAndDeleteRefusal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "appdata", "photos")

	h.stacks.installedInfo = map[string]stackbackup.InstalledRestoreInfo{
		"photos": {
			Installed:       true,
			StateDir:        stateDir,
			HasPreviousCopy: true,
			NewerCommit:     true,
		},
	}

	var resticDest DestinationCreated
	if code, m := call(t, h, "POST", "/api/backup-destinations", body(t, resticInput("Offsite", "/mnt/usb/repo", "pw")), &resticDest); code != 201 {
		t.Fatalf("create restic destination = %d %v", code, m)
	}
	destID := resticDest.Destination.Id

	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	snapMeta := StackSnapshot{
		Format: 1, Stack: "photos", Commit: "2222222222222222222222222222222222222222",
		Source: "github:example/stack-photos", URL: "github:example/stack-photos/2222222222222222222222222222222222222222",
		Manifest: json.RawMessage(`{"version":"1.4","name":"photos"}`), TakenAt: now,
		Folders: []StackSnapshotFolder{{
			Key: "/var/lib/photos", Label: "Database", Kind: FolderKindState,
			ContainerPath: "/var/lib/photos", SnapshotPath: "/stack/var/lib/photos",
		}},
	}
	rawSnapMeta := makeTestStackJSON(t, snapMeta)

	extractFail := false
	h.setState(func(spec *runfile.Spec) *runfile.State {
		if spec.RestorePlan != nil {
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: runfile.ResultSuccess,
				RestorePlan: &runfile.RestorePlanResult{
					ServerID: "srv-1",
					Stacks:   []runfile.RestorePlanStack{{Stack: "photos", SnapshotID: "bbbb2222", ShortID: "bbbb2222", TakenAt: now, StackJSON: rawSnapMeta}},
				},
			}
		}
		if spec.RestoreStacks != nil {
			res := runfile.ResultSuccess
			errMsg := ""
			if extractFail {
				res = runfile.ResultFailure
				errMsg = "disk full"
			}
			return &runfile.State{
				Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
				Result: res, Error: errMsg, Items: []runfile.Item{},
			}
		}
		return nil
	})

	// 1. Plan reports previous_copy_exists when HasPreviousCopy is true.
	var plan RestorePlan
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore-plan", destID),
		body(t, RestorePlanInput{Stacks: []RestoreStackSelection{{Stack: "photos", SnapshotId: "bbbb2222"}}}), &plan); code != 200 {
		t.Fatalf("plan = %d %v", code, m)
	}
	if len(plan.Stacks) != 1 || plan.Stacks[0].ErrorCode != RestorePlanErrPreviousCopy || !plan.Stacks[0].NewerCommit {
		t.Fatalf("plan stack = %+v, want previous_copy_exists + newer_commit", plan.Stacks)
	}

	// 2. Start refused with 409 previous_copy_exists.
	startReq := RestoreStartInput{Stacks: []RestoreStackRequest{{Stack: "photos", SnapshotId: "bbbb2222"}}}
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore", destID), body(t, startReq), nil); code != 409 || m["code"] != "previous_copy_exists" {
		t.Fatalf("previous_copy_exists = %d %v", code, m)
	}

	// 3. Clear previous copy -> refused with 409 newer_stack_version when RestoreVersion is false.
	info := h.stacks.installedInfo["photos"]
	info.HasPreviousCopy = false
	h.stacks.installedInfo["photos"] = info
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore", destID), body(t, startReq), nil); code != 409 || m["code"] != "newer_stack_version" {
		t.Fatalf("newer_stack_version = %d %v", code, m)
	}

	// 4. Extraction failure aborts the restore session.
	extractFail = true
	startReq.Stacks[0].RestoreVersion = true
	var op BackupRestoreOperation
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore", destID), body(t, startReq), &op); code != 202 {
		t.Fatalf("start restore = %d %v", code, m)
	}
	done := waitRestoreDone(t, h.svc, op.Id)
	if done.Result != RestoreResultFailure {
		t.Fatalf("done = %+v, want failure", done)
	}
	if !slices.Equal(h.stacks.instAborted, []string{"photos"}) {
		t.Fatalf("aborted = %v, want [photos]", h.stacks.instAborted)
	}

	// 5. While an installed restore is in flight, Running() reports it,
	// DeleteDestination refuses, and Halt() cancels it cleanly.
	extractFail = false
	block := make(chan struct{})
	h.stacks.instCommitBlock = block
	var op2 BackupRestoreOperation
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore", destID), body(t, startReq), &op2); code != 202 {
		t.Fatalf("start restore 2 = %d %v", code, m)
	}
	// Wait until Running() sees the active restore.
	deadline := time.Now().Add(2 * time.Second)
	var running []string
	for time.Now().Before(deadline) {
		running, _ = h.svc.Running(ctx)
		if slices.Contains(running, "restore Offsite") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !slices.Contains(running, "restore Offsite") {
		t.Fatalf("Running() = %v, want restore Offsite", running)
	}
	if err := h.svc.DeleteDestination(ctx, destID); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("DeleteDestination during restore = %v, want ErrAlreadyRunning", err)
	}
	if err := h.svc.Halt(ctx, "restore Offsite"); err != nil {
		t.Fatalf("Halt: %v", err)
	}
	done2 := waitRestoreDone(t, h.svc, op2.Id)
	if done2.Result != RestoreResultCancelled {
		t.Fatalf("done2 after Halt = %+v, want cancelled", done2)
	}
}

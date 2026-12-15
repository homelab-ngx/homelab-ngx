package stacks

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

func waitOp(t *testing.T, svc *Service, name string) {
	t.Helper()
	svc.mu.Lock()
	o := svc.ops[name]
	svc.mu.Unlock()
	if o == nil {
		return
	}
	select {
	case <-o.done:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for op on %s", name)
	}
}

const restoreTestManifest = `{
  "version": "1.4",
  "name": "app",
  "nixpkgs": "nixos-unstable",
  "services": [{"unit": "app.service", "label": "App"}],
  "variables": [
    {"name": "TOKEN", "kind": "secret"},
    {"name": "APP_MODE", "kind": "env"}
  ],
  "backup": {
    "folders": [{"path": "/var/lib/app", "label": "App Data"}],
    "restored": "app-restored.service"
  }
}`

func installRunningStack(t *testing.T, svc *Service, src *fakeSource, host *fakeHost, name, rev, manifest string) Stack {
	t.Helper()
	svc.checkBackupUnits = func(string, Manifest) error { return nil }
	host.On("systemctl", "--machine="+name, "is-active").Reply("active\n")
	host.On("systemctl", "--machine="+name, "start").Reply("")
	ctx := context.Background()
	src.set(rev, manifest)
	if _, err := svc.Add(ctx, "github:example/stack-"+name, name); err != nil {
		t.Fatalf("Add(%s): %v", name, err)
	}
	if _, err := svc.Approve(ctx, name, rev); err != nil {
		t.Fatalf("Approve(%s): %v", name, err)
	}
	if _, err := svc.Start(ctx, name); err != nil {
		t.Fatalf("Start(%s): %v", name, err)
	}
	waitOp(t, svc, name)
	s, err := svc.Get(ctx, name)
	if err != nil {
		t.Fatalf("Get(%s): %v", name, err)
	}
	if !s.Running {
		t.Fatalf("stack %s not running after start: op=%+v", name, s.Operation)
	}
	return s
}

func TestInstalledRestoreDataOnlyKeepsOldAndFollowsAutostart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, host := newServiceOn(t)

	appRoot := filepath.Join(t.TempDir(), "cache", "appdata")
	ad := &fakeAppData{}
	ad.set(storage.AppDataInfo{Path: appRoot, Mounted: true, PoolLabel: "Cache", MountPath: filepath.Dir(appRoot)})
	svc.UseAppData(ad)

	rev := "1111111111111111111111111111111111111111"
	installRunningStack(t, svc, src, host, "app", rev, restoreTestManifest)

	// Set a current variable & write existing state data.
	if _, err := svc.SetVariable(ctx, "app", "APP_MODE", StackVariableSet{Value: "current-mode"}); err != nil {
		t.Fatal(err)
	}
	stateDir := svc.stateDir("app")
	if err := os.MkdirAll(filepath.Join(stateDir, "root", "var", "lib", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "root", "var", "lib", "app", "data.txt"), []byte("old-data-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	prep, err := svc.PrepareInstalledRestore(ctx, stackbackup.InstalledRestoreSpec{
		Name:            "app",
		RestoreSettings: false,
		RestoreVersion:  false,
		Commit:          rev,
		URL:             "github:o/r/" + rev,
		Manifest:        json.RawMessage(restoreTestManifest),
		Variables:       []stackbackup.Var{{Name: "APP_MODE", Value: "backup-mode"}},
		TakenAt:         svc.now().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("PrepareInstalledRestore: %v", err)
	}
	if prep.StagingDir() != filepath.Join(appRoot, "app.restore") {
		t.Fatalf("StagingDir = %q, want %q", prep.StagingDir(), filepath.Join(appRoot, "app.restore"))
	}

	// Simulate runner extracting restored files into staging root.
	if err := os.MkdirAll(filepath.Join(prep.StagingDir(), "root", "var", "lib", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prep.StagingDir(), "root", "var", "lib", "app", "data.txt"), []byte("restored-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	// While the restore session is open, s.ops blocks concurrent stack ops and
	// reports the restore operation on Get and Busy.
	if _, err := svc.Start(ctx, "app"); err == nil {
		t.Fatal("Start succeeded while restore session held s.ops")
	} else {
		wantCode(t, err, 409, "busy")
	}
	if _, err := svc.Stop(ctx, "app"); err == nil {
		t.Fatal("Stop succeeded while restore session held s.ops")
	} else {
		wantCode(t, err, 409, "busy")
	}
	if _, _, err := svc.beginCheck("app"); err == nil {
		t.Fatal("beginCheck succeeded while restore session held s.ops")
	} else {
		wantCode(t, err, 409, "busy")
	}
	if cur, err := svc.Get(ctx, "app"); err != nil || cur.Operation == nil || cur.Operation.Kind != StackOperationKindRestore || cur.Operation.FinishedAt != nil {
		t.Fatalf("Get while restoring: op = %+v (err %v), want active restore", cur.Operation, err)
	}

	if err := prep.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Verify restored data is in active state dir and old data is in app.old.
	gotActive, err := os.ReadFile(filepath.Join(stateDir, "root", "var", "lib", "app", "data.txt"))
	if err != nil || string(gotActive) != "restored-data" {
		t.Fatalf("active data = %q (err %v), want restored-data", string(gotActive), err)
	}
	oldPath := filepath.Join(appRoot, "app.old")
	gotOld, err := os.ReadFile(filepath.Join(oldPath, "root", "var", "lib", "app", "data.txt"))
	if err != nil || string(gotOld) != "old-data-payload" {
		t.Fatalf("old data = %q (err %v), want old-data-payload", string(gotOld), err)
	}

	// Verify stack started (autostart=true) and backup.restored ran.
	s, err := svc.Get(ctx, "app")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Running {
		t.Fatalf("expected stack running after restore with autostart=true")
	}
	if s.PreviousCopy == nil || s.PreviousCopy.Path != oldPath || s.PreviousCopy.SizeBytes <= 0 {
		t.Fatalf("PreviousCopy = %+v, want path %q with size > 0", s.PreviousCopy, oldPath)
	}
	// Verify data-only restore preserved current variable (not backup-mode).
	var foundMode string
	for _, v := range s.Variables {
		if v.Name == "APP_MODE" && v.Set {
			foundMode = v.Value
		}
	}
	if foundMode != "current-mode" {
		t.Fatalf("APP_MODE = %q, want current-mode (data-only restore must keep settings)", foundMode)
	}
	// Verify backup.restored unit was started inside the container.
	if len(host.CallsMatching("systemctl", "--machine=app", "start", "--", "app-restored.service")) == 0 {
		t.Fatalf("expected backup.restored unit to run")
	}

	// D14: a second restore is refused while <name>.old exists.
	_, err = svc.PrepareInstalledRestore(ctx, stackbackup.InstalledRestoreSpec{
		Name:   "app",
		Commit: rev,
	})
	wantCode(t, err, 409, "previous_copy_exists")
}

func TestInstalledRestoreAutostartOffStaysStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, host := newServiceOn(t)

	rev := "1111111111111111111111111111111111111111"
	installRunningStack(t, svc, src, host, "app", rev, restoreTestManifest)
	if _, err := svc.SetAutostart(ctx, "app", false); err != nil {
		t.Fatal(err)
	}
	beforeCalls := len(host.CallsMatching("systemctl", "--machine=app", "start", "--", "app-restored.service"))

	prep, err := svc.PrepareInstalledRestore(ctx, stackbackup.InstalledRestoreSpec{
		Name:   "app",
		Commit: rev,
	})
	if err != nil {
		t.Fatalf("PrepareInstalledRestore: %v", err)
	}
	if prep.Autostart() {
		t.Fatalf("expected autostart=false")
	}
	if err := os.WriteFile(filepath.Join(prep.StagingDir(), "root", "var", "lib", "restored"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := prep.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	s, err := svc.Get(ctx, "app")
	if err != nil {
		t.Fatal(err)
	}
	if s.Running || s.WantRunning {
		t.Fatalf("expected stack to stay stopped when autostart is off, running=%v want=%v", s.Running, s.WantRunning)
	}
	if s.PreviousCopy == nil || !s.PreviousCopy.OnSystem {
		t.Fatalf("expected previous copy on /var, got %+v", s.PreviousCopy)
	}
	if len(host.CallsMatching("systemctl", "--machine=app", "start", "--", "app-restored.service")) != beforeCalls {
		t.Fatalf("backup.restored must not run when stack stays stopped")
	}
}

func TestInstalledRestoreFollowsManualMove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, host := newServiceOn(t)

	rev := "1111111111111111111111111111111111111111"
	installRunningStack(t, svc, src, host, "app", rev, restoreTestManifest)

	// Stack starts on /var. Configure app-data later, then manually move app there.
	appRoot := filepath.Join(t.TempDir(), "cache", "appdata")
	if err := os.MkdirAll(appRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	ad := &fakeAppData{}
	ad.set(storage.AppDataInfo{Path: appRoot, Mounted: true, PoolLabel: "Cache", MountPath: filepath.Dir(appRoot)})
	svc.UseAppData(ad)

	// Before move, resolveState finds /var -> restore follows /var.
	oldVarDir := filepath.Join(svc.host.StateDir, "app")
	movedAppDir := filepath.Join(appRoot, "app")
	if err := os.Rename(oldVarDir, movedAppDir); err != nil {
		t.Fatal(err)
	}

	prep, err := svc.PrepareInstalledRestore(ctx, stackbackup.InstalledRestoreSpec{
		Name:   "app",
		Commit: rev,
	})
	if err != nil {
		t.Fatalf("PrepareInstalledRestore after manual move: %v", err)
	}
	if prep.StagingDir() != filepath.Join(appRoot, "app.restore") || prep.PreviousDir() != filepath.Join(appRoot, "app.old") {
		t.Fatalf("did not follow manually moved state dir: staging=%q prev=%q", prep.StagingDir(), prep.PreviousDir())
	}
	if err := prep.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appRoot, "app.old")); err != nil {
		t.Fatalf("expected app.old beside moved state dir: %v", err)
	}
}

func TestInstalledRestoreSettingsAndVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, host := newServiceOn(t)

	rev1 := "1111111111111111111111111111111111111111"
	rev2 := "2222222222222222222222222222222222222222"
	nixRev := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	installRunningStack(t, svc, src, host, "peer", rev1, `{
		"version":"1.0","name":"peer","nixpkgs":"nixos-unstable",
		"services":[{"unit":"peer.service"}]
	}`)
	installRunningStack(t, svc, src, host, "app", rev1, restoreTestManifest)

	// Restore with settings AND version ticked.
	prep, err := svc.PrepareInstalledRestore(ctx, stackbackup.InstalledRestoreSpec{
		Name:            "app",
		RestoreSettings: true,
		RestoreVersion:  true,
		Commit:          rev2,
		URL:             "github:o/r/" + rev2,
		Manifest:        json.RawMessage(restoreTestManifest),
		MinVersion:      "1.4",
		Nixpkgs:         "nixos-26.11",
		NixpkgsRev:      nixRev,
		Variables: []stackbackup.Var{
			{Name: "APP_MODE", Value: "from-backup"},
			{Name: "TOKEN", Value: "s3cr3t", Secret: true},
		},
		Links: []stackbackup.Link{
			{From: "app", To: "peer", TwoWay: true},
			{From: "app", To: "missing-stack"}, // pruned because not installed
		},
		AddedFolders: []stackbackup.AddedFolder{
			{Host: "/pool/shared", Mount: "/mnt/shared", ReadOnly: true},
		},
		Egress: []stackbackup.Egress{
			{To: "lan", Port: 8080, Proto: "tcp"},
		},
		TakenAt: svc.now(),
	})
	if err != nil {
		t.Fatalf("PrepareInstalledRestore: %v", err)
	}
	if err := prep.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	s, err := svc.Get(ctx, "app")
	if err != nil {
		t.Fatal(err)
	}
	if s.Approved == nil || s.Approved.Rev != rev2 {
		t.Fatalf("Approved.Rev = %+v, want %s", s.Approved, rev2)
	}
	if s.Nixpkgs != "nixos-26.11" || s.NixpkgsRev != nixRev {
		t.Fatalf("nixpkgs = (%q, %q), want (nixos-26.11, %s)", s.Nixpkgs, s.NixpkgsRev, nixRev)
	}
	if len(s.Folders) != 1 || s.Folders[0].Path != "/pool/shared" {
		t.Fatalf("Folders = %+v, want /pool/shared", s.Folders)
	}
	if len(s.AddedEgress) != 1 || s.AddedEgress[0].To != "lan" || s.AddedEgress[0].Port != 8080 {
		t.Fatalf("AddedEgress = %+v, want lan 8080", s.AddedEgress)
	}
	if len(s.Links) != 1 || s.Links[0].Target != "peer" || s.Links[0].Direction != StackLinkTwoWay {
		t.Fatalf("Links = %+v, want two-way link to peer only", s.Links)
	}
	var gotMode string
	var tokenSet bool
	for _, v := range s.Variables {
		if v.Name == "APP_MODE" && v.Set {
			gotMode = v.Value
		}
		if v.Name == "TOKEN" && v.Set {
			tokenSet = true
		}
	}
	if gotMode != "from-backup" || !tokenSet {
		t.Fatalf("variables = %+v, want APP_MODE=from-backup and TOKEN set", s.Variables)
	}
}

func TestInstalledRestoreNewerCommitGuardGitAndFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Create a real local git repo with commits: A -> B, plus diverged branch C (older date) and D (newer date).
	repoDir := t.TempDir()
	runGit := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		cmd.Env = append(cmd.Env, env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit(nil, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "homelab-stack.json"), []byte(restoreTestManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(nil, "add", ".")
	runGit([]string{"GIT_COMMITTER_DATE=2026-01-10T00:00:00Z", "GIT_AUTHOR_DATE=2026-01-10T00:00:00Z"}, "commit", "-q", "-m", "A")
	revA := runGit(nil, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(repoDir, "f.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(nil, "add", ".")
	runGit([]string{"GIT_COMMITTER_DATE=2026-01-20T00:00:00Z", "GIT_AUTHOR_DATE=2026-01-20T00:00:00Z"}, "commit", "-q", "-m", "B")
	revB := runGit(nil, "rev-parse", "HEAD")

	// Diverged commit D newer by date than B, branched from A.
	runGit(nil, "checkout", "-q", "-b", "side", revA)
	if err := os.WriteFile(filepath.Join(repoDir, "side.txt"), []byte("d"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(nil, "add", ".")
	runGit([]string{"GIT_COMMITTER_DATE=2026-02-01T00:00:00Z", "GIT_AUTHOR_DATE=2026-02-01T00:00:00Z"}, "commit", "-q", "-m", "D")
	revD := runGit(nil, "rev-parse", "HEAD")
	runGit(nil, "checkout", "-q", "main")

	svc, src, host := newServiceOn(t)
	svc.checkBackupUnits = func(string, Manifest) error { return nil }
	host.On("systemctl", "--machine=app", "is-active").Reply("active\n")
	host.On("systemctl", "--machine=app", "start").Reply("")
	svc.history = gitHistory{r: cmdrunner.OS{}, dir: t.TempDir(), ownerOf: func(string) string { return "" }}

	src.set(revA, restoreTestManifest)
	if _, err := svc.Add(ctx, "git+file://"+repoDir, "app"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := svc.Approve(ctx, "app", revA); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if _, err := svc.Start(ctx, "app"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitOp(t, svc, "app")
	_ = host

	// 1. Backup from newer commit B onto installed A: refused without RestoreVersion.
	err := svc.CheckRestoreCommit(ctx, "app", revB, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), false)
	wantCode(t, err, 409, "newer_stack_version")

	// Allowed when RestoreVersion=true.
	if err := svc.CheckRestoreCommit(ctx, "app", revB, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), true); err != nil {
		t.Fatalf("expected RestoreVersion=true to allow newer commit: %v", err)
	}

	// 2. Move installed stack to B; backup from older commit A is allowed.
	if err := svc.st.Queries().SetStackRestoredVersion(ctx, store.SetStackRestoredVersionParams{
		Name: "app", FetchedRev: revB, FetchedUrl: "git+file://" + repoDir, FetchedManifest: restoreTestManifest, FetchedMinVersion: "1.4",
		ApprovedRev: revB, ApprovedUrl: "git+file://" + repoDir, ApprovedManifest: restoreTestManifest, ApprovedMinVersion: "1.4",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.st.Queries().SetStackGeneration(ctx, store.SetStackGenerationParams{Name: "app", Generation: 0}); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckRestoreCommit(ctx, "app", revA, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), false); err != nil {
		t.Fatalf("older ancestor commit A should be allowed on installed B even if backup TakenAt is later: %v", err)
	}

	// 3. Diverged commit D (later git commit date than B): refused without RestoreVersion.
	err = svc.CheckRestoreCommit(ctx, "app", revD, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), false)
	wantCode(t, err, 409, "newer_stack_version")

	// 4. Unreadable repo fallback: uses dates (backupTakenAt vs installedAt).
	svc.history = nil
	installedRow, _ := svc.row(ctx, "app")
	installedTime := time.UnixMilli(installedRow.ApprovedAt)
	err = svc.CheckRestoreCommit(ctx, "app", "9999999999999999999999999999999999999999", installedTime.Add(time.Hour), false)
	wantCode(t, err, 409, "newer_stack_version")
	if err := svc.CheckRestoreCommit(ctx, "app", "9999999999999999999999999999999999999999", installedTime.Add(-time.Hour), false); err != nil {
		t.Fatalf("earlier backup date fallback should be allowed: %v", err)
	}
}

func TestInstalledRestoreFailureLeavesOldStateInPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, host := newServiceOn(t)

	rev := "1111111111111111111111111111111111111111"
	installRunningStack(t, svc, src, host, "app", rev, restoreTestManifest)

	stateDir := svc.stateDir("app")
	if err := os.MkdirAll(filepath.Join(stateDir, "root", "var", "lib", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "root", "var", "lib", "app", "data.txt"), []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Case A: Abort before commit leaves old state untouched and deletes staging.
	prep, err := svc.PrepareInstalledRestore(ctx, stackbackup.InstalledRestoreSpec{Name: "app", Commit: rev})
	if err != nil {
		t.Fatal(err)
	}
	prep.Abort(ctx)
	if exists(prep.StagingDir()) || exists(prep.PreviousDir()) {
		t.Fatalf("abort left staging or previous dir behind")
	}
	if b, err := os.ReadFile(filepath.Join(stateDir, "root", "var", "lib", "app", "data.txt")); err != nil || string(b) != "precious" {
		t.Fatalf("old state damaged after abort: %q %v", string(b), err)
	}

	// Case B: Failure during Commit (backup.restored hook fails) rolls back old state into place.
	prep2, err := svc.PrepareInstalledRestore(ctx, stackbackup.InstalledRestoreSpec{
		Name:   "app",
		Commit: rev,
	})
	if err != nil {
		t.Fatal(err)
	}
	host.On("systemctl", "--machine=app", "start", "--", "app-restored.service").Fail("post-restore hook failed")
	if err := os.MkdirAll(filepath.Join(prep2.StagingDir(), "root", "var", "lib", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prep2.StagingDir(), "root", "var", "lib", "app", "data.txt"), []byte("bad-restore"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := prep2.Commit(ctx); err == nil {
		t.Fatalf("expected Commit to fail when backup.restored fails")
	}
	if exists(prep2.PreviousDir()) || exists(prep2.StagingDir()) {
		t.Fatalf("rollback left previous or staging dir behind")
	}
	if b, err := os.ReadFile(filepath.Join(stateDir, "root", "var", "lib", "app", "data.txt")); err != nil || string(b) != "precious" {
		t.Fatalf("old state was not rolled back cleanly: %q %v", string(b), err)
	}
}

func TestPreviousCopySwapAndRemove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, host := newServiceOn(t)

	appRoot := filepath.Join(t.TempDir(), "cache", "appdata")
	ad := &fakeAppData{}
	ad.set(storage.AppDataInfo{Path: appRoot, Mounted: true, PoolLabel: "Cache", MountPath: filepath.Dir(appRoot)})
	svc.UseAppData(ad)

	rev := "1111111111111111111111111111111111111111"
	installRunningStack(t, svc, src, host, "app", rev, restoreTestManifest)

	stateDir := svc.stateDir("app")
	if err := os.MkdirAll(filepath.Join(stateDir, "root", "var", "lib", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "root", "var", "lib", "app", "v.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	prep, err := svc.PrepareInstalledRestore(ctx, stackbackup.InstalledRestoreSpec{Name: "app", Commit: rev})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(prep.StagingDir(), "root", "var", "lib", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prep.StagingDir(), "root", "var", "lib", "app", "v.txt"), []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := prep.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Swap back: active becomes v1, .old becomes v2, and stack restarts.
	s, err := svc.SwapPreviousCopy(ctx, "app")
	if err != nil {
		t.Fatalf("SwapPreviousCopy: %v", err)
	}
	waitOp(t, svc, "app")
	if b, err := os.ReadFile(filepath.Join(stateDir, "root", "var", "lib", "app", "v.txt")); err != nil || string(b) != "v1" {
		t.Fatalf("after swap active = %q (err %v), want v1", string(b), err)
	}
	if b, err := os.ReadFile(filepath.Join(appRoot, "app.old", "root", "var", "lib", "app", "v.txt")); err != nil || string(b) != "v2" {
		t.Fatalf("after swap .old = %q (err %v), want v2", string(b), err)
	}
	if s.PreviousCopy == nil {
		t.Fatalf("expected PreviousCopy to remain set after swap")
	}

	// Remove previous copy: deletes .old via DeleteAppDataSubvolume.
	s, err = svc.RemovePreviousCopy(ctx, "app")
	if err != nil {
		t.Fatalf("RemovePreviousCopy: %v", err)
	}
	if s.PreviousCopy != nil {
		t.Fatalf("PreviousCopy still present after remove: %+v", s.PreviousCopy)
	}
	if exists(filepath.Join(appRoot, "app.old")) {
		t.Fatalf("app.old still exists on disk")
	}
	if len(ad.deleted) == 0 {
		t.Fatalf("expected DeleteAppDataSubvolume to be called for app-data previous copy")
	}

	// Removing again returns 404 no_previous_copy.
	_, err = svc.RemovePreviousCopy(ctx, "app")
	wantCode(t, err, 404, "no_previous_copy")
}

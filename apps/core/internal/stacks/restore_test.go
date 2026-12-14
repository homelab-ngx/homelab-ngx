package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/storage"
)

type fakeRestoreAppData struct {
	info storage.AppDataInfo
}

func (f fakeRestoreAppData) AppDataInfo(context.Context) storage.AppDataInfo { return f.info }
func (f fakeRestoreAppData) AppDataPath() string                             { return f.info.Path }
func (f fakeRestoreAppData) CreateAppDataSubvolume(_ context.Context, path string) error {
	return os.MkdirAll(path, 0o700)
}
func (f fakeRestoreAppData) DeleteAppDataSubvolume(_ context.Context, path string) error {
	return os.RemoveAll(path)
}

func TestCheckRestoreManifestVersionRefusal(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)

	valid := json.RawMessage(`{"version":"1.4","name":"pgcheck","nixpkgs":"nixos-unstable","services":[{"unit":"postgresql.service"}]}`)
	if err := svc.CheckRestoreManifest(valid, "1.4", "0.7.10"); err != nil {
		t.Fatalf("valid 1.4 manifest rejected: %v", err)
	}

	major2 := json.RawMessage(`{"version":"2.0","name":"pgcheck","nixpkgs":"nixos-unstable","services":[{"unit":"postgresql.service"}]}`)
	err := svc.CheckRestoreManifest(major2, "2.0", "0.9.0")
	var upd *UpdateRequiredError
	if !errors.As(err, &upd) || upd.CoreVersion != "0.9.0" || err.Error() != "Update this server to core 0.9.0 or later first" {
		t.Fatalf("manifest 2.0 err = %v, want UpdateRequiredError for 0.9.0", err)
	}

	// Newer minor that fails this host's validation (unknown grant/rule).
	newerMinor := json.RawMessage(`{"version":"1.99","name":"pgcheck","nixpkgs":"nixos-unstable","services":[{"unit":"postgresql.service"}],"grants":{"ports":[{"port":53,"proto":"udp"}]}}`)
	err = svc.CheckRestoreManifest(newerMinor, "1.99", "0.8.2")
	if !errors.As(err, &upd) || upd.CoreVersion != "0.8.2" || err.Error() != "Update this server to core 0.8.2 or later first" {
		t.Fatalf("manifest 1.99 err = %v, want UpdateRequiredError for 0.8.2", err)
	}
}

func TestInstallFromBackupSealsVariablesAndPinsCommit(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	ctx := context.Background()

	// Remove the pre-seeded immich stack so the database is fresh.
	q := svc.st.Queries()
	_ = q.DeleteStackGenerations(ctx, "immich")
	_, _ = q.DeleteStack(ctx, "immich")
	_ = os.RemoveAll(filepath.Join(svc.host.StateDir, "immich"))

	const (
		commit     = "0123456789abcdef0123456789abcdef01234567"
		nixpkgsRev = "fedcba9876543210fedcba9876543210fedcba98"
	)
	dataDir := filepath.Join(t.TempDir(), "pgcheck")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := json.RawMessage(`{
		"version":"1.4",
		"name":"pgcheck",
		"nixpkgs":"nixos-unstable",
		"services":[{"unit":"postgresql.service"}],
		"variables":[
			{"name":"PGDATA","kind":"path","required":true,"mount":"/var/lib/pgdata"},
			{"name":"PG_NOTE","kind":"secret","required":true}
		],
		"backup":{
			"restored":"pg-restored.service",
			"folders":[{"label":"PostgreSQL","variable":"PGDATA"}]
		},
		"health":{"units":["postgresql.service"]}
	}`)

	err := svc.InstallFromBackup(ctx, stackbackup.RestoreInput{
		Name:        "pgcheck",
		Source:      "git+file:///var/lib/stack-src/pgcheck",
		URL:         "git+file:///var/lib/stack-src/pgcheck?rev=" + commit,
		Commit:      commit,
		Manifest:    manifest,
		MinVersion:  "1.4",
		CoreVersion: "0.7.10",
		Autostart:   true,
		WantRunning: true,
		Label:       "Postgres",
		Nixpkgs:     "nixos-unstable",
		NixpkgsRev:  nixpkgsRev,
		Variables: []stackbackup.Var{
			{Name: "PGDATA", Value: dataDir},
			{Name: "PG_NOTE", Value: "plain-secret-value", Secret: true},
		},
		Egress: []stackbackup.Egress{
			{To: "lan", Port: 5432, Proto: "tcp"},
		},
	})
	if err != nil {
		t.Fatalf("InstallFromBackup: %v", err)
	}

	installed, err := svc.IsInstalled(ctx, "pgcheck")
	if err != nil || !installed {
		t.Fatalf("IsInstalled = %v, %v", installed, err)
	}
	row, err := q.GetStack(ctx, "pgcheck")
	if err != nil {
		t.Fatal(err)
	}
	if row.ApprovedRev != commit || row.NixpkgsRev != nixpkgsRev || row.Label != "Postgres" || row.Autostart != 1 {
		t.Fatalf("stored row mismatch: rev=%s nixpkgs=%s label=%q auto=%d", row.ApprovedRev, row.NixpkgsRev, row.Label, row.Autostart)
	}

	// Verify variables.age is sealed to this host's key and decrypts cleanly.
	snapData, err := svc.BackupSnapshotData(ctx, "pgcheck")
	if err != nil {
		t.Fatalf("BackupSnapshotData after restore: %v", err)
	}
	foundSecret, foundPath := false, false
	for _, v := range snapData.Variables {
		if v.Name == "PG_NOTE" && v.Value == "plain-secret-value" && v.Secret {
			foundSecret = true
		}
		if v.Name == "PGDATA" && v.Value == dataDir {
			foundPath = true
		}
	}
	if !foundSecret || !foundPath {
		t.Errorf("restored variables = %+v, want PG_NOTE and PGDATA", snapData.Variables)
	}
	if len(snapData.Egress) != 1 || snapData.Egress[0].Port != 5432 {
		t.Errorf("restored egress = %+v", snapData.Egress)
	}

	// Installing again onto an installed stack is refused.
	if err := svc.InstallFromBackup(ctx, stackbackup.RestoreInput{
		Name: "pgcheck", Source: row.Source, URL: row.ApprovedUrl, Commit: commit, Manifest: manifest, MinVersion: "1.4",
	}); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Errorf("duplicate install err = %v, want already installed", err)
	}
}

func TestDefaultRestoreStateDir(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	ctx := context.Background()

	// Without app-data configured, falls back to host.StateDir/<stack>.
	dir, missing, err := svc.DefaultRestoreStateDir(ctx, "fresh")
	if err != nil || missing != "" || dir != filepath.Join(svc.host.StateDir, "fresh") {
		t.Fatalf("default without appData = (%q, %q, %v)", dir, missing, err)
	}

	// With mounted app-data array, targets <appData>/<stack>.
	cachePath := filepath.Join(t.TempDir(), "appdata", "stacks")
	svc.UseAppData(fakeRestoreAppData{info: storage.AppDataInfo{Path: cachePath, MountPath: "/cache", Mounted: true}})
	dir, missing, err = svc.DefaultRestoreStateDir(ctx, "fresh")
	if err != nil || missing != "" || dir != filepath.Join(cachePath, "fresh") {
		t.Fatalf("default with mounted appData = (%q, %q, %v)", dir, missing, err)
	}

	// With unmounted app-data array, flags missingArray.
	svc.UseAppData(fakeRestoreAppData{info: storage.AppDataInfo{Path: "/cache/appdata/stacks", MountPath: "/cache", Mounted: false}})
	dir, missing, err = svc.DefaultRestoreStateDir(ctx, "fresh")
	if err != nil || dir != "" || missing != "/cache" {
		t.Fatalf("default with unmounted appData = (%q, %q, %v), want missing /cache", dir, missing, err)
	}
}

func TestPrepareRestoreStateDirScaffoldsRoot(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	ctx := context.Background()

	dir, created, err := svc.PrepareRestoreStateDir(ctx, "pgcheck")
	if err != nil || !created {
		t.Fatalf("PrepareRestoreStateDir = (%q, %v, %v), want created", dir, created, err)
	}
	for _, rel := range []string{"root/usr", "root/etc/os-release", "root/var/lib"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("missing scaffolded %s: %v", rel, err)
		}
	}
}

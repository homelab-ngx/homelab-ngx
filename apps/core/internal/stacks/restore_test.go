package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/stackbackup"
)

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
	if !errors.As(err, &upd) || upd.CoreVersion != "0.9.0" || err.Error() != "Update this server to Live Extension 0.9.0 or later first" {
		t.Fatalf("manifest 2.0 err = %v, want UpdateRequiredError for 0.9.0", err)
	}

	// Newer minor that fails this host's validation (unknown grant/rule).
	newerMinor := json.RawMessage(`{"version":"1.99","name":"pgcheck","nixpkgs":"nixos-unstable","services":[{"unit":"postgresql.service"}],"grants":{"ports":[{"port":53,"proto":"udp"}]}}`)
	err = svc.CheckRestoreManifest(newerMinor, "1.99", "0.8.2")
	if !errors.As(err, &upd) || upd.CoreVersion != "0.8.2" || err.Error() != "Update this server to Live Extension 0.8.2 or later first" {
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

func TestStackLockHTTPPreservesMaskedUnits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, src, _ := newServiceOn(t)
	rev := "1111111111111111111111111111111111111111"
	const twoSvcManifest = `{
		"version":"1.0","name":"media","nixpkgs":"nixos-unstable",
		"services":[{"unit":"plex.service"},{"unit":"jellyfin.service"}]
	}`
	src.set(rev, twoSvcManifest)
	if _, err := svc.Add(ctx, "github:example/stack-media", "media"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := svc.Approve(ctx, "media", rev); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	disabled := []string{"jellyfin.service"}
	if _, err := svc.SetEnabled(ctx, "media", StackEnabledSet{Disabled: &disabled}); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}

	mux1 := http.NewServeMux()
	NewHTTP(svc).Register(httpx.APIs{Operator: httpx.NewAPI(mux1, "test", "1")})

	rec := httptest.NewRecorder()
	mux1.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stacks-lock", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/stacks-lock = %d: %s", rec.Code, rec.Body.String())
	}
	var lock StackLock
	if err := json.Unmarshal(rec.Body.Bytes(), &lock); err != nil {
		t.Fatalf("decode lock: %v", err)
	}
	if len(lock.Stacks) != 1 || !slices.Equal(lock.Stacks[0].MaskedUnits, []string{"jellyfin.service"}) {
		t.Fatalf("GET /api/stacks-lock masked_units = %+v, want [jellyfin.service]", lock.Stacks)
	}

	// Restoring that lock over HTTP on a fresh daemon must preserve masked_units.
	svc2, _, _ := newServiceOn(t)
	mux2 := http.NewServeMux()
	NewHTTP(svc2).Register(httpx.APIs{Operator: httpx.NewAPI(mux2, "test", "1")})
	body, err := json.Marshal(StackRestore{
		Version: lock.Version,
		Stacks:  lock.Stacks,
		Start:   []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec2 := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/stacks-lock/restore", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	mux2.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST /api/stacks-lock/restore = %d: %s", rec2.Code, rec2.Body.String())
	}
	l2, err := svc2.CurrentLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(l2.Stacks) != 1 || !slices.Equal(l2.Stacks[0].MaskedUnits, []string{"jellyfin.service"}) {
		t.Fatalf("restored lock masked_units = %+v, want [jellyfin.service]", l2.Stacks)
	}
}

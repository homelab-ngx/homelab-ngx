package stacks

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"homelab-ngx.com/core/internal/store"
)

func TestBackupExportAndRestoreRoundTrip(t *testing.T) {
	t.Parallel()
	src, fs, _ := newServiceOn(t)
	ctx := context.Background()

	// Set up drafts directory on source host and add a forked draft.
	src.host.DraftsDir = filepath.Join(t.TempDir(), "drafts")
	draftRepo := filepath.Join(src.host.DraftsDir, "custom")
	if err := os.MkdirAll(filepath.Join(draftRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(draftRepo, "flake.nix"), []byte("{ outputs = _: {}; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(draftRepo, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := src.st.Queries().InsertDraft(ctx, store.InsertDraftParams{Name: "custom", CreatedAt: 1700000000000}); err != nil {
		t.Fatal(err)
	}
	if err := src.st.Queries().SetDraftFork(ctx, store.SetDraftForkParams{Name: "custom", ForkedFrom: "github:o/base", ForkedRev: "11111111"}); err != nil {
		t.Fatal(err)
	}

	// Add two stacks: immich (with secret variable + egress) and media (linked to immich),
	// plus a stack whose source is the local draft.
	immichWithVars := `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable","variables":[{"name":"API_KEY","kind":"secret","required":true}],"grants":{"routes":[{"host":"photos.example.com","port":2283}]}}`
	mediaMan := `{"version":"1.0","name":"media","nixpkgs":"nixos-26.11","grants":{"routes":[{"host":"media.example.com","port":8096}]}}`
	customMan := `{"version":"1.0","name":"custom","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"custom.example.com","port":8080}]}}`

	fs.set("aaaaaaa1", immichWithVars)
	if _, err := src.Add(ctx, "github:o/immich", "immich"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.SetVariable(ctx, "immich", "API_KEY", StackVariableSet{Value: "s3cr3t-value"}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.SetEgress(ctx, "immich", StackEgressSet{Egress: []StackEgressIn{{To: "lan", Port: 5432, Proto: "tcp"}}}); err != nil {
		t.Fatal(err)
	}

	fs.set("bbbbbbb1", mediaMan)
	if _, err := src.Add(ctx, "github:o/media", "media"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Approve(ctx, "media", "bbbbbbb1"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.AddLink(ctx, "immich", StackLinkAdd{Target: "media", TwoWay: true}); err != nil {
		t.Fatal(err)
	}

	fs.set("ccccccc1", customMan)
	if _, err := src.Add(ctx, "git+file://"+draftRepo, "custom"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Approve(ctx, "custom", "ccccccc1"); err != nil {
		t.Fatal(err)
	}

	passphrase := "correct-horse-battery-staple"
	bundle, err := src.ExportBackup(ctx, passphrase)
	if err != nil {
		t.Fatalf("ExportBackup: %v", err)
	}

	// Restore onto a brand-new host with a different age key and a different DraftsDir.
	dst, _, _ := newServiceOn(t)
	dst.host.DraftsDir = filepath.Join(t.TempDir(), "new-drafts")

	res, err := dst.RestoreBackup(ctx, bundle, passphrase)
	if err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	slices.Sort(res.Restored)
	if !slices.Equal(res.Restored, []string{"custom", "immich", "media"}) {
		t.Fatalf("Restored = %v, want [custom immich media]", res.Restored)
	}
	if !slices.Equal(res.RestoredDrafts, []string{"custom"}) {
		t.Fatalf("RestoredDrafts = %v, want [custom]", res.RestoredDrafts)
	}
	if !slices.Equal(res.RestoredVariables, []string{"immich"}) {
		t.Fatalf("RestoredVariables = %v, want [immich]", res.RestoredVariables)
	}
	if res.RestoredLinks != 1 {
		t.Fatalf("RestoredLinks = %d, want 1", res.RestoredLinks)
	}

	// Verify immich's variables were re-sealed to dst's own age key and are readable.
	loaded, err := dst.loadStored("immich")
	if err != nil {
		t.Fatalf("loadStored(immich) on dst: %v", err)
	}
	if len(loaded.Variables) != 1 || loaded.Variables[0].Name != "API_KEY" || loaded.Variables[0].Value != "s3cr3t-value" {
		t.Fatalf("restored vars = %+v", loaded.Variables)
	}
	if len(loaded.Egress) != 1 || loaded.Egress[0].To != "lan" || loaded.Egress[0].Port != 5432 {
		t.Fatalf("restored egress = %+v", loaded.Egress)
	}

	// Verify links were restored.
	links, err := dst.loadLinkRecords(ctx)
	if err != nil {
		t.Fatalf("loadLinkRecords: %v", err)
	}
	if len(links) != 1 || !links[0].TwoWay || links[0].From != "immich" || links[0].To != "media" {
		t.Fatalf("restored links = %+v", links)
	}

	// Verify draft repo files, DB metadata, and remapped source path.
	gotFlake, err := os.ReadFile(filepath.Join(dst.host.DraftsDir, "custom", "flake.nix"))
	if err != nil || string(gotFlake) != "{ outputs = _: {}; }\n" {
		t.Fatalf("restored draft flake = %q, %v", gotFlake, err)
	}
	dRow, err := dst.st.Queries().GetDraft(ctx, "custom")
	if err != nil || dRow.ForkedFrom != "github:o/base" || dRow.ForkedRev != "11111111" {
		t.Fatalf("restored draft row = %+v, %v", dRow, err)
	}
	customStack, err := dst.Get(ctx, "custom")
	if err != nil {
		t.Fatalf("Get(custom): %v", err)
	}
	if want := "git+file://" + filepath.Join(dst.host.DraftsDir, "custom"); customStack.Source != want {
		t.Fatalf("remapped custom source = %q, want %q", customStack.Source, want)
	}

	// Restoring the same bundle again skips already-installed stacks and leaves
	// existing drafts and variables alone.
	again, err := dst.RestoreBackup(ctx, bundle, passphrase)
	if err != nil {
		t.Fatalf("second RestoreBackup: %v", err)
	}
	if len(again.Restored) != 0 || len(again.RestoredDrafts) != 0 || len(again.RestoredVariables) != 0 || again.RestoredLinks != 0 {
		t.Fatalf("second restore should be idempotent, got %+v", again)
	}
	if len(again.Skips) != 3 {
		t.Fatalf("second restore skips = %+v, want 3", again.Skips)
	}
}

func TestBackupValidationErrors(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	ctx := context.Background()

	if _, err := svc.ExportBackup(ctx, "short"); !problemIs(err, "weak_passphrase") {
		t.Fatalf("short passphrase err = %v, want weak_passphrase", err)
	}
	bundle, err := svc.ExportBackup(ctx, "valid-passphrase-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RestoreBackup(ctx, bundle, "wrong-passphrase"); !problemIs(err, "invalid_passphrase") {
		t.Fatalf("wrong passphrase err = %v, want invalid_passphrase", err)
	}
	if _, err := svc.RestoreBackup(ctx, []byte("not-an-age-file"), "valid-passphrase-123"); !problemIs(err, "invalid_backup") {
		t.Fatalf("corrupt bundle err = %v, want invalid_backup", err)
	}
}

func TestRunningAppVersionsAttachesManifestUnit(t *testing.T) {
	t.Parallel()
	av := appVersions{
		Rev:        "rev1",
		NixpkgsRev: "nix1",
		Versions: map[string]string{
			"config.services.sonarr.package": "4.0.14",
		},
		Images: map[string]imageVersion{
			"jellyfin": {Image: "ghcr.io/jellyfin/jellyfin:10.10.3", Version: "10.10.3", Read: true},
		},
		ImagesRead: true,
	}
	m := Manifest{
		Services: []ServiceMeta{
			{Unit: "sonarr.service", Package: "config.services.sonarr.package"},
			{Unit: "podman-jellyfin.service"},
		},
	}
	got := runningAppVersions(store.StackGeneration{Rev: "rev1", NixpkgsRev: "nix1", AppVersions: av.encode()}, m)
	if len(got) != 2 {
		t.Fatalf("got = %+v, want 2", got)
	}
	if got[0].Name != "sonarr" || got[0].Version != "4.0.14" || got[0].Unit != "sonarr.service" {
		t.Fatalf("got[0] = %+v", got[0])
	}
	if got[1].Name != "jellyfin" || got[1].Version != "10.10.3" || got[1].Unit != "podman-jellyfin.service" {
		t.Fatalf("got[1] = %+v", got[1])
	}
}

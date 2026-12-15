package backups

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

func TestStackSnapshotEncodeDecodeAndForwardRefusal(t *testing.T) {
	t.Parallel()
	taken := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	in := StackSnapshot{
		Format:         StackSnapshotFormat,
		Stack:          "immich",
		Source:         "github:homelab-ngx/stack-immich",
		URL:            "https://github.com/homelab-ngx/stack-immich",
		Commit:         "0123456789abcdef0123456789abcdef01234567",
		Manifest:       json.RawMessage(`{"version":"1.4","name":"immich"}`),
		MinVersion:     "1.4",
		Subnet:         "10.88.1.0/24",
		Autostart:      true,
		WantRunning:    true,
		Label:          "Photos",
		QuietUpdates:   "patch",
		MaskedUnits:    []string{"immich-ml.service"},
		DeclinedGrants: []string{"gpu"},
		Nixpkgs:        "nixos-unstable",
		NixpkgsRev:     "fedcba9876543210fedcba9876543210fedcba98",
		SSHKey:         "host",
		Variables: []stackbackup.Var{
			{Name: "DB_PASS", Value: "plain-db-secret", Secret: true, UpdatedAt: 1000},
			{Name: "IMMICH_DATA_DIR", Value: "/pool/immich", ReadOnly: false, UpdatedAt: 1001},
		},
		Links: []stackbackup.Link{
			{From: "immich", To: "redis", TwoWay: false, UpdatedAt: 1002},
		},
		AddedFolders: []stackbackup.AddedFolder{
			{Host: "/pool/imports", Mount: "/imports", ReadOnly: true, UpdatedAt: 1003},
		},
		Egress: []stackbackup.Egress{
			{To: "lan", Port: 5432, Proto: "tcp", UpdatedAt: 1004},
		},
		Folders: []StackSnapshotFolder{
			{
				Key: "IMMICH_DATA_DIR", Label: "Photo library", HostPath: "/pool/immich",
				Kind: FolderKindPathVariable, Variable: "IMMICH_DATA_DIR", SnapshotPath: "/stack/IMMICH_DATA_DIR",
			},
			{
				Key: "/var/backup/postgresql", Label: "Database dump", HostPath: "/cache/appdata/stacks/immich/root/var/backup/postgresql",
				Kind: FolderKindState, ContainerPath: "/var/backup/postgresql", SnapshotPath: "/stack/var/backup/postgresql",
			},
		},
		SkippedFolders: []string{"/var/cache/immich"},
		CoreVersion:    "0.7.11",
		ServerID:       "11111111-2222-4333-8444-555555555555",
		ServerName:     "homelab",
		TakenAt:        taken,
	}

	raw, err := EncodeStackSnapshot(in)
	if err != nil {
		t.Fatalf("EncodeStackSnapshot: %v", err)
	}
	if !strings.Contains(string(raw), "plain-db-secret") {
		t.Fatalf("encoded stack.json missing plain-text secret")
	}

	got, err := DecodeStackSnapshot(raw)
	if err != nil {
		t.Fatalf("DecodeStackSnapshot: %v", err)
	}
	// Compare manifest semantically since MarshalIndent reformats raw JSON.
	var wantM, gotM any
	_ = json.Unmarshal(in.Manifest, &wantM)
	_ = json.Unmarshal(got.Manifest, &gotM)
	if !reflect.DeepEqual(gotM, wantM) {
		t.Errorf("manifest = %v, want %v", gotM, wantM)
	}
	in.Manifest, got.Manifest = nil, nil
	if !reflect.DeepEqual(got, in) {
		t.Errorf("decoded stack.json mismatch:\n got: %+v\nwant: %+v", got, in)
	}

	// Unknown fields within format 1 are ignored forward-compatibly.
	withExtra := []byte(`{"format":1,"stack":"immich","future_field":"ok","core_version":"0.7.12"}`)
	if _, err := DecodeStackSnapshot(withExtra); err != nil {
		t.Errorf("format 1 with unknown field failed: %v", err)
	}

	// Format 2 is refused with NewerFormatError naming the newer core version.
	newer := []byte(`{"format":2,"stack":"immich","core_version":"0.9.0"}`)
	_, err = DecodeStackSnapshot(newer)
	var nf *NewerFormatError
	if !errors.As(err, &nf) || nf.CoreVersion != "0.9.0" || nf.Format != 2 || !strings.Contains(err.Error(), "Update this server to Live Extension 0.9.0 or later first") {
		t.Errorf("newer format err = %v, want NewerFormatError for 0.9.0", err)
	}

	// Format 0 is invalid.
	if _, err := DecodeStackSnapshot([]byte(`{"format":0}`)); err == nil {
		t.Error("format 0 should be rejected")
	}
}

func TestServerSnapshotBuildEncodeDecodeAndForwardRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.svc.cfg.ServerID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	h.svc.cfg.ServerName = func(context.Context) string { return "mybox" }
	h.svc.cfg.CoreVersion = func() string { return "0.7.11" }
	h.svc.cfg.Arrays = func(context.Context) []ServerSnapshotArray {
		return []ServerSnapshotArray{
			{UUID: "pool-uuid-1", Mountpoint: "/pool", Role: storage.RolePool, Label: "Main Pool", AutoMount: true},
			{UUID: "cache-uuid-1", Mountpoint: "/cache", Role: storage.RoleCache, Label: "Fast Cache", AutoMount: true},
		}
	}
	h.stacks.sshKeys = stackbackup.SSHKeys{
		Keys: []stackbackup.SSHKey{
			{Name: "host", PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nhost-priv\n", PublicKey: "ssh-ed25519 AAAA host"},
		},
		KnownHosts: "github.com ssh-ed25519 AAAA\n",
	}

	// 1. Backups: settings, s3 + restic destinations, job, ignored stack.
	if _, err := h.svc.SetSettings(ctx, BackupSettings{Priority: PriorityNormal, WarnUncovered: false, TimeLimitHours: 48}); err != nil {
		t.Fatal(err)
	}
	dS3 := h.dest(s3Input("Offsite S3"))
	dRestic := h.dest(resticInput("Primary Restic", "/mnt/usb/repo", resticPass))
	if _, err := h.svc.Create(ctx, BackupInput{
		Name: "Nightly", Schedule: "0 3 * * *", DestinationIds: []int64{dS3.Id, dRestic.Id},
		Sources: []SourceInput{
			{Kind: SourceStack, Stack: "immich", SkipFolders: []string{"/var/cache"}},
			{Kind: SourcePath, Path: h.data},
			{Kind: SourceServer},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.IgnoreStack(ctx, "scratch"); err != nil {
		t.Fatal(err)
	}

	// 2. Notification channels (age-sealed tokens).
	ch := notifications.NewChannels(h.st, h.svc.cfg.KeyFile)
	if _, err := ch.Create(ctx, notifications.ChannelInput{
		Name: "Alerts", Kind: notifications.KindNtfy, Server: "https://ntfy.example.com", Topic: "homelab", Token: "ntfy-plain-token",
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Host settings (both JSON secret and raw string secret like power_meter).
	domainSealed, err := agefile.Seal(h.svc.cfg.KeyFile, []byte(`{"credentials":{"CF_API_TOKEN":"cf-secret-123"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.q.UpsertHostSetting(ctx, store.UpsertHostSettingParams{
		Section: "domain", Value: `{"domain":"home.example"}`, Secret: domainSealed, UpdatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	pmSealed, err := agefile.Seal(h.svc.cfg.KeyFile, []byte("ha-raw-token-xyz"))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.q.UpsertHostSetting(ctx, store.UpsertHostSettingParams{
		Section: "power_meter", Value: `{"url":"http://ha.local:8123","entity":"sensor.watts"}`, Secret: pmSealed, UpdatedAt: 1001,
	}); err != nil {
		t.Fatal(err)
	}

	taken := time.Date(2026, 12, 10, 22, 30, 0, 0, time.UTC)
	snap, err := h.svc.buildServerSnapshot(ctx, taken)
	if err != nil {
		t.Fatalf("buildServerSnapshot: %v", err)
	}
	raw, err := EncodeServerSnapshot(snap)
	if err != nil {
		t.Fatalf("EncodeServerSnapshot: %v", err)
	}
	rawStr := string(raw)

	// No age ciphertext anywhere in server.json; all secrets in plain text.
	if strings.Contains(rawStr, "BEGIN AGE ENCRYPTED FILE") || strings.Contains(rawStr, "age-encryption.org") {
		t.Fatalf("server.json contains age ciphertext:\n%s", rawStr)
	}
	for _, secret := range []string{s3Secret, resticPass, resticEnv, "ntfy-plain-token", "cf-secret-123", "ha-raw-token-xyz", "host-priv"} {
		if !strings.Contains(rawStr, secret) {
			t.Errorf("server.json missing plain-text secret %q", secret)
		}
	}

	got, err := DecodeServerSnapshot(raw)
	if err != nil {
		t.Fatalf("DecodeServerSnapshot: %v", err)
	}
	if got.Format != ServerSnapshotFormat || got.CoreVersion != "0.7.11" ||
		got.ServerID != "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee" || got.ServerName != "mybox" || !got.TakenAt.Equal(taken) {
		t.Errorf("header = %+v", got)
	}
	if got.Backups.Settings.Priority != PriorityNormal || got.Backups.Settings.TimeLimitHours != 48 {
		t.Errorf("backup settings = %+v", got.Backups.Settings)
	}
	if len(got.Backups.Destinations) != 2 || len(got.Backups.Jobs) != 1 || !reflect.DeepEqual(got.Backups.IgnoredStacks, []string{"scratch"}) {
		t.Errorf("backups section = %+v", got.Backups)
	}
	if !reflect.DeepEqual(got.Backups.Jobs[0].Destinations, []string{"Offsite S3", "Primary Restic"}) {
		t.Errorf("job destinations = %v", got.Backups.Jobs[0].Destinations)
	}
	if len(got.Notifications) != 1 || got.Notifications[0].Token != "ntfy-plain-token" {
		t.Errorf("notifications = %+v", got.Notifications)
	}
	// "backups" host_settings row is in Backups.Settings, not duplicated in HostSettings.
	for _, hs := range got.HostSettings {
		if hs.Section == settingsSection {
			t.Errorf("backups settings row duplicated in host_settings")
		}
	}
	if len(got.HostSettings) != 2 {
		t.Fatalf("host_settings len = %d, want 2: %+v", len(got.HostSettings), got.HostSettings)
	}
	if len(got.Arrays) != 2 || got.Arrays[0].Mountpoint != "/cache" || got.Arrays[1].Mountpoint != "/pool" {
		t.Errorf("arrays = %+v", got.Arrays)
	}
	if len(got.SSHKeys.Keys) != 1 || got.SSHKeys.Keys[0].Name != "host" || !strings.Contains(got.SSHKeys.KnownHosts, "github.com") {
		t.Errorf("ssh_keys = %+v", got.SSHKeys)
	}

	// Format 2 is refused with NewerFormatError.
	_, err = DecodeServerSnapshot([]byte(`{"format":2,"core_version":"0.9.0"}`))
	var nf *NewerFormatError
	if !errors.As(err, &nf) || nf.Kind != "server" || nf.CoreVersion != "0.9.0" || !strings.Contains(err.Error(), "Update this server to Live Extension 0.9.0 or later first") {
		t.Errorf("newer server format err = %v", err)
	}
}

func TestResticRunStagesMetadataStableBindsAndAfterHook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.svc.cfg.ServerID = "server-uuid-123"
	h.svc.cfg.ServerName = func(context.Context) string { return "labbox" }
	h.svc.cfg.CoreVersion = func() string { return "0.7.11" }

	root := t.TempDir()
	pool := filepath.Join(root, "pool")
	pgDir := filepath.Join(pool, "pgdata")
	liveState := filepath.Join(root, "var-state")
	for _, p := range []string{pgDir, liveState} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	fs := newFakeSnapshots(MountedArray{Mountpoint: pool, Role: storage.RolePool, Label: "Pool"})
	fs.subs[pool] = []Subvolume{
		{ID: "1", Path: pool},
		{ID: "2", Path: pgDir},
	}
	h.svc.SetSnapshots(fs)

	h.stacks.folders = []StackFolders{
		{
			Stack:   "pgcheck",
			Running: true,
			Prepare: "pg-dump.service",
			After:   "pg-after.service",
			Folders: []StackFolder{
				{Key: "PGDATA", Label: "PostgreSQL", Kind: FolderKindPathVariable, Variable: "PGDATA", HostPath: pgDir},
				{Key: "/var/backup/pg", Label: "Dumps", Kind: FolderKindState, ContainerPath: "/var/backup/pg", HostPath: liveState},
				{Key: "/var/cache/pg", Label: "Cache", Kind: FolderKindState, ContainerPath: "/var/cache/pg", HostPath: liveState},
			},
		},
		{
			Stack:   "stopped-app",
			Running: false,
			After:   "stopped-after.service",
		},
	}
	h.stacks.snapData = map[string]stackbackup.SnapshotData{
		"pgcheck": {
			Name: "pgcheck", Source: "github:example/pgcheck", URL: "https://github.com/example/pgcheck",
			Commit: "1111111111111111111111111111111111111111", Manifest: json.RawMessage(`{"version":"1.4","name":"pgcheck"}`),
			MinVersion: "1.4", Subnet: "10.88.2.0/24", Autostart: true,
			Variables: []stackbackup.Var{{Name: "PG_SECRET", Value: "top-secret", Secret: true}},
		},
	}

	dest := h.dest(resticInput("Repo", filepath.Join(root, "repo"), resticPass))
	bk, err := h.svc.Create(ctx, BackupInput{
		Name: "Full", DestinationIds: []int64{dest.Id},
		Sources: []SourceInput{
			{Kind: SourceStack, Stack: "pgcheck", SkipFolders: []string{"/var/cache/pg"}},
			{Kind: SourceStack, Stack: "stopped-app"},
			{Kind: SourceServer},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Capture staged stack.json and server.json before finish() cleans runDir.
	var gotStackJSON, gotServerJSON []byte
	h.setState(func(spec *runfile.Spec) *runfile.State {
		if len(spec.Stacks) > 0 && spec.Stacks[0].StageDir != "" {
			gotStackJSON, _ = os.ReadFile(filepath.Join(spec.Stacks[0].StageDir, "homelab", "stack.json"))
		}
		if spec.Server != nil && spec.Server.StageDir != "" {
			gotServerJSON, _ = os.ReadFile(filepath.Join(spec.Server.StageDir, "homelab", "server.json"))
		}
		return succeed(spec)
	})

	r := h.run(bk.Id)
	if r.Result != ResultSuccess {
		t.Fatalf("run result = %s (%s)", r.Result, r.Error)
	}

	// Spec carries server_id, stacks with StageDir + StageRel, and Server with StageDir.
	spec := h.lastSpec()
	if spec.ServerID != "server-uuid-123" {
		t.Errorf("spec.ServerID = %q", spec.ServerID)
	}
	if len(spec.Stacks) != 2 || spec.Stacks[0].Name != "pgcheck" || len(spec.Stacks[0].Folders) != 2 {
		t.Fatalf("spec.Stacks = %+v", spec.Stacks)
	}
	if spec.Stacks[0].Folders[0].StageRel != "stack/PGDATA" || spec.Stacks[0].Folders[1].StageRel != "stack/var/backup/pg" {
		t.Errorf("stage rels = %+v", spec.Stacks[0].Folders)
	}
	if spec.Server == nil || spec.Server.StageDir == "" {
		t.Fatalf("spec.Server = %+v", spec.Server)
	}

	// BindReadOnlyPaths has BOTH the live-path bcachefs bind AND the stable /stack/<key> binds.
	binds := bindArgs(h.lastLaunch())
	wantLive := filepath.Join(pool, storage.SnapshotsDir, "2@run-1") + ":" + pgDir
	wantStableSnap := filepath.Join(pool, storage.SnapshotsDir, "2@run-1") + ":" + filepath.Join(spec.Stacks[0].StageDir, "stack", "PGDATA")
	wantStableLive := liveState + ":" + filepath.Join(spec.Stacks[0].StageDir, "stack", "var", "backup", "pg")
	for _, wb := range []string{wantLive, wantStableSnap, wantStableLive} {
		if !slices.Contains(binds, wb) {
			t.Errorf("BindReadOnlyPaths missing %q\n got: %v", wb, binds)
		}
	}

	// Staged stack.json decodes with every D5 field.
	if len(gotStackJSON) == 0 {
		t.Fatal("stack.json was not written before launch")
	}
	stSnap, err := DecodeStackSnapshot(gotStackJSON)
	if err != nil {
		t.Fatalf("DecodeStackSnapshot: %v", err)
	}
	if stSnap.Stack != "pgcheck" || stSnap.Commit != "1111111111111111111111111111111111111111" ||
		stSnap.ServerID != "server-uuid-123" || stSnap.ServerName != "labbox" || stSnap.CoreVersion != "0.7.11" ||
		len(stSnap.Folders) != 2 || stSnap.Folders[0].Kind != FolderKindPathVariable || stSnap.Folders[1].Kind != FolderKindState ||
		!reflect.DeepEqual(stSnap.SkippedFolders, []string{"/var/cache/pg"}) {
		t.Errorf("stack.json = %+v", stSnap)
	}

	// Staged server.json decodes with backups section.
	if len(gotServerJSON) == 0 {
		t.Fatal("server.json was not written before launch")
	}
	srvSnap, err := DecodeServerSnapshot(gotServerJSON)
	if err != nil {
		t.Fatalf("DecodeServerSnapshot: %v", err)
	}
	if srvSnap.ServerID != "server-uuid-123" || len(srvSnap.Backups.Jobs) != 1 || srvSnap.Backups.Jobs[0].Name != "Full" {
		t.Errorf("server.json = %+v", srvSnap)
	}

	// backup.after ran for running pgcheck, and NOT for stopped-app.
	if !reflect.DeepEqual(h.stacks.after, []string{"pgcheck/pg-after.service"}) {
		t.Errorf("after hooks = %v, want [pgcheck/pg-after.service]", h.stacks.after)
	}

	// On a FAILED run, backup.after STILL runs (D9: success or not).
	h.stacks.after = nil
	h.setState(func(spec *runfile.Spec) *runfile.State {
		return finalState(spec, runfile.ResultFailure, runfile.ResultFailure)
	})
	r2 := h.run(bk.Id)
	if r2.Result != ResultFailure {
		t.Fatalf("second run result = %s, want failure", r2.Result)
	}
	if !reflect.DeepEqual(h.stacks.after, []string{"pgcheck/pg-after.service"}) {
		t.Errorf("after hooks on failed run = %v, want [pgcheck/pg-after.service]", h.stacks.after)
	}
}

func TestS3OnlyRunDoesNotStageMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.setState(succeed)
	h.stacks.folders = []StackFolders{{
		Stack:   "app",
		Running: true,
		Folders: []StackFolder{{Key: "DATA", Label: "Data", HostPath: h.data}},
	}}
	dest := h.dest(s3Input("Mirror"))
	bk, err := h.svc.Create(ctx, BackupInput{
		Name: "MirrorOnly", DestinationIds: []int64{dest.Id},
		Sources: []SourceInput{
			{Kind: SourceStack, Stack: "app"},
			{Kind: SourceServer},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.run(bk.Id)
	if r.Result != ResultSuccess {
		t.Fatalf("run result = %s (%s)", r.Result, r.Error)
	}
	spec := h.lastSpec()
	if spec.Stacks[0].StageDir != "" || (spec.Server != nil && spec.Server.StageDir != "") {
		t.Errorf("s3-only run should not stage metadata: stacks=%+v server=%+v", spec.Stacks, spec.Server)
	}
	for _, bm := range bindArgs(h.lastLaunch()) {
		if strings.Contains(bm, "/stage/") {
			t.Errorf("s3-only run had unexpected stage bind %q", bm)
		}
	}
}

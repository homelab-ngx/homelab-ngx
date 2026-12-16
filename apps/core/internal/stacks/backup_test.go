package stacks

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

// backupManifest is immich with a path variable and a backup section.
func backupManifest(library, backup string) string {
	return `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "grants": {"routes": [{"host": "immich.example.com", "port": 2283}]},
  "variables": [{"name": "UPLOAD_DIR", "kind": "path", "description": "", "required": false, "mount": "/library"` + library + `}],
  "health": {"units": ["immich-server.service"]},
  "backup": ` + backup + `
}`
}

const backupSection = `{
  "prepare": "postgresqlBackup.service",
  "folders": [
    {"label": "Database dumps", "path": "/var/backup/postgresql"},
    {"label": "Library", "variable": "UPLOAD_DIR", "exclude": [{"pattern": "/thumbs/**", "reason": "regenerated"}]}
  ]
}`

func TestParseManifestReadsTheBackupSection(t *testing.T) {
	t.Parallel()
	m := mustParse(t, backupManifest("", backupSection))
	want := &Backup{Prepare: "postgresqlBackup.service", Folders: []BackupDir{
		{Label: "Database dumps", Path: "/var/backup/postgresql"},
		{Label: "Library", Variable: "UPLOAD_DIR", Exclude: []BackupIgnore{{Pattern: "/thumbs/**", Reason: "regenerated"}}},
	}}
	if !reflect.DeepEqual(m.Backup, want) {
		t.Fatalf("backup = %+v, want %+v", m.Backup, want)
	}
	if keys := []string{m.Backup.Folders[0].Key(), m.Backup.Folders[1].Key()}; !reflect.DeepEqual(keys, []string{"/var/backup/postgresql", "UPLOAD_DIR"}) {
		t.Errorf("keys = %v", keys)
	}
	// It survives the stored form, and the API's mirror of it.
	again, err := ParseManifest([]byte(encode(m)), "example.com")
	if err != nil || !reflect.DeepEqual(again, m) {
		t.Errorf("decode(encode) = %+v, %v", again, err)
	}
	if am := revision("r", "u", m, 0).Manifest; am.Backup == nil || am.Backup.Prepare != "postgresqlBackup.service" ||
		len(am.Backup.Folders) != 2 || am.Backup.Folders[1].Exclude[0].Reason != "regenerated" {
		t.Errorf("API manifest backup = %+v", am.Backup)
	}
	// An empty section is no section, and asks for nothing.
	if e := mustParse(t, backupManifest("", `{}`)); e.Backup != nil {
		t.Errorf("empty backup = %+v, want nil", e.Backup)
	}
	without := mustParse(t, backupManifest("", `{}`))
	if g := NewGrants(without, m); len(g) != 0 {
		t.Errorf("a backup section asked for grants: %+v", g)
	}
	if strings.Contains(encode(mustParse(t, immichManifest)), "backup") {
		t.Error("a manifest without backup encodes one")
	}
}

func TestParseManifestRefusesABadBackupSection(t *testing.T) {
	t.Parallel()
	folder := func(f string) string { return `{"folders": [` + f + `]}` }
	for name, tc := range map[string]struct{ manifest, want string }{
		"prepare":       {backupManifest("", `{"prepare": "dump.timer"}`), "backup.prepare"},
		"after":         {backupManifest("", `{"after": "cleanup.timer"}`), "backup.after"},
		"restored":      {backupManifest("", `{"restored": "reindex.socket"}`), "backup.restored"},
		"no label":      {backupManifest("", folder(`{"path": "/var/lib/x"}`)), "label"},
		"blank label":   {backupManifest("", folder(`{"label": "  ", "path": "/var/lib/x"}`)), "label"},
		"both":          {backupManifest("", folder(`{"label": "a", "path": "/var/lib/x", "variable": "UPLOAD_DIR"}`)), "not both"},
		"neither":       {backupManifest("", folder(`{"label": "a"}`)), "needs a path"},
		"relative path": {backupManifest("", folder(`{"label": "a", "path": "var/lib/x"}`)), "must be absolute"},
		"unclean path":  {backupManifest("", folder(`{"label": "a", "path": "/var/../etc"}`)), "plain path"},
		"whole stack":   {backupManifest("", folder(`{"label": "a", "path": "/"}`)), "whole stack"},
		"unknown var":   {backupManifest("", folder(`{"label": "a", "variable": "NOPE"}`)), "not a path variable"},
		"env var": {strings.Replace(backupManifest("", folder(`{"label": "a", "variable": "LEVEL"}`)), `"variables": [`,
			`"variables": [{"name": "LEVEL", "kind": "env", "description": "", "required": false},`, 1), "not a path variable"},
		"path twice": {backupManifest("", folder(`{"label": "a", "path": "/var/lib/x"}, {"label": "b", "path": "/var/lib/x"}`)), "listed twice"},
		"var twice":  {backupManifest("", folder(`{"label": "a", "variable": "UPLOAD_DIR"}, {"label": "b", "variable": "UPLOAD_DIR"}`)), "listed twice"},
		"no reason":  {backupManifest("", folder(`{"label": "a", "path": "/x", "exclude": [{"pattern": "/cache/**"}]}`)), "reason"},
		"no pattern": {backupManifest("", folder(`{"label": "a", "path": "/x", "exclude": [{"reason": "r"}]}`)), "pattern"},
		"unanchored": {backupManifest("", folder(`{"label": "a", "path": "/x", "exclude": [{"pattern": "cache/**", "reason": "r"}]}`)), "must start with"},
		"class":      {backupManifest("", folder(`{"label": "a", "path": "/x", "exclude": [{"pattern": "/[abc]", "reason": "r"}]}`)), "only plain characters"},
		"braces":     {backupManifest("", folder(`{"label": "a", "path": "/x", "exclude": [{"pattern": "/{a,b}", "reason": "r"}]}`)), "only plain characters"},
		"backslash":  {backupManifest("", folder(`{"label": "a", "path": "/x", "exclude": [{"pattern": "/a\\*", "reason": "r"}]}`)), "only plain characters"},
		"newline":    {backupManifest("", folder(`{"label": "a", "path": "/x", "exclude": [{"pattern": "/a\nb", "reason": "r"}]}`)), "only plain characters"},
	} {
		if _, err := ParseManifest([]byte(tc.manifest), ""); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tc.want)
		}
	}
}

func TestValidBackupPattern(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"/cache/**", "**/thumbs/**", "/a/*.tmp", "/logs/?.log", "**/*.part", "/My Files/x"} {
		if err := ValidBackupPattern(p); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
	for _, p := range []string{"", "/", "**/", "cache", "*.tmp", "/a/***", "/a[b]", "/a{b}", `/a\b`, "/a\tb"} {
		if err := ValidBackupPattern(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

// installed adds and approves immich with manifest.
func installed(t *testing.T, svc *Service, fs *fakeSource, manifest string) {
	t.Helper()
	fs.set("aaaaaaa1", manifest)
	if _, err := svc.Add(context.Background(), src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(context.Background(), "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
}

func folderByKey(t *testing.T, fs []BackupFolder, key string) BackupFolder {
	t.Helper()
	for _, f := range fs {
		if f.Key == key {
			return f
		}
	}
	t.Fatalf("no folder %q in %+v", key, fs)
	return BackupFolder{}
}

func TestBackupFoldersResolveToHostPaths(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newServiceOn(t)
	ctx := context.Background()
	// A host path a stack may be given cannot be under the test's temp dir;
	// one that does not exist resolves to itself.
	library := "/srv/homelab-test-absent/library"
	svc.statDir = func(string) error { return nil }
	installed(t, svc, fs, backupManifest("", `{
	  "prepare": "postgresqlBackup.service",
	  "after": "postgresqlBackup-cleanup.service",
	  "restored": "postgresql-restore.service",
	  "folders": [
	    {"label": "Database dumps", "path": "/var/backup/postgresql"},
	    {"label": "Library", "variable": "UPLOAD_DIR", "exclude": [{"pattern": "/thumbs/**", "reason": "regenerated"}]},
	    {"label": "Uploads", "path": "/library/upload"},
	    {"label": "Not there yet", "path": "/var/lib/later/data"}
	  ]}`))

	// No value for the path yet: its two folders say so, the others resolve.
	got, err := svc.BackupFolders(ctx)
	if err != nil || len(got) != 4 {
		t.Fatalf("folders = %+v, %v", got, err)
	}
	root := filepath.Join(evalPath(t, svc.stateDir("immich")), "root")
	if f := folderByKey(t, got, "/var/backup/postgresql"); f.HostPath != filepath.Join(root, "var/backup/postgresql") || f.Error != "" ||
		f.Stack != "immich" || f.Running || f.Prepare != "postgresqlBackup.service" ||
		f.After != "postgresqlBackup-cleanup.service" || f.Restored != "postgresql-restore.service" || f.Label != "Database dumps" {
		t.Errorf("root folder = %+v", f)
	}
	if f := folderByKey(t, got, "UPLOAD_DIR"); f.HostPath != "" || !strings.Contains(f.Error, "UPLOAD_DIR has no value") {
		t.Errorf("variable folder without a value = %+v", f)
	}
	if f := folderByKey(t, got, "/library/upload"); f.HostPath != "" || !strings.Contains(f.Error, "UPLOAD_DIR") {
		t.Errorf("folder under an unset bind = %+v (it must not fall back to the stack's root)", f)
	}

	if _, err := svc.SetVariable(ctx, "immich", "UPLOAD_DIR", StackVariableSet{Value: library}); err != nil {
		t.Fatal(err)
	}
	got, err = svc.BackupFolders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f := folderByKey(t, got, "UPLOAD_DIR"); f.HostPath != library || f.Error != "" ||
		!reflect.DeepEqual(f.Excludes, []BackupExclude{{Pattern: "/thumbs/**", Reason: "regenerated"}}) {
		t.Errorf("variable folder = %+v", f)
	}
	if f := folderByKey(t, got, "/library/upload"); f.HostPath != filepath.Join(library, "upload") || f.Error != "" {
		t.Errorf("folder under a bind = %+v", f)
	}
	if f := folderByKey(t, got, "/var/lib/later/data"); f.HostPath != filepath.Join(root, "var/lib/later/data") || f.Error != "" {
		t.Errorf("folder that does not exist yet = %+v", f)
	}
}

func TestBackupFoldersRefuseALinkOutOfTheStack(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newServiceOn(t)
	ctx := context.Background()
	installed(t, svc, fs, backupManifest("", `{"folders": [
	  {"label": "Escapes", "path": "/var/lib/app"},
	  {"label": "Escapes below", "path": "/var/lib/link/deeper/data"},
	  {"label": "Stays", "path": "/var/lib/inside"}
	]}`))
	root := filepath.Join(svc.stateDir("immich"), "root")
	outside := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(root, "var/lib/real"), 0o755))
	// The stack owns its root: it can leave a link to anywhere on the host.
	must(t, os.Symlink(outside, filepath.Join(root, "var/lib/app")))
	must(t, os.Symlink(outside, filepath.Join(root, "var/lib/link")))
	must(t, os.Symlink("real", filepath.Join(root, "var/lib/inside")))

	got, err := svc.BackupFolders(ctx)
	if err != nil || len(got) != 3 {
		t.Fatalf("folders = %+v, %v", got, err)
	}
	for _, key := range []string{"/var/lib/app", "/var/lib/link/deeper/data"} {
		if f := folderByKey(t, got, key); f.HostPath != "" || !strings.Contains(f.Error, "outside") {
			t.Errorf("%s = %+v, want it refused", key, f)
		}
	}
	if f := folderByKey(t, got, "/var/lib/inside"); f.HostPath != filepath.Join(evalPath(t, root), "var/lib/real") || f.Error != "" {
		t.Errorf("a link that stays inside = %+v", f)
	}
}

func TestBackupFoldersMapAStorageBindAndSkipStacksWithoutASection(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newServiceOn(t)
	ctx := context.Background()
	installed(t, svc, fs, immichManifest)
	if got, err := svc.BackupFolders(ctx); err != nil || len(got) != 0 {
		t.Fatalf("folders of a stack without a backup section = %+v, %v", got, err)
	}
	// BackupStacks still includes stacks with no backup section so they can be
	// selected as whole-stack backup sources.
	if stacks, err := svc.BackupStacks(ctx); err != nil || len(stacks) != 1 || stacks[0].Stack != "immich" || len(stacks[0].Folders) != 0 {
		t.Fatalf("BackupStacks = %+v, %v", stacks, err)
	}
	// A path variable's default host folder maps like a stored path bind.
	// The bind's host folder is the test's own: the host's real /pool/immich
	// may exist and be unreadable.
	pool := evalPath(t, t.TempDir())
	upload := filepath.Join(pool, "upload")
	must(t, os.MkdirAll(upload, 0o755))
	m := mustParse(t, immichManifest)
	for i := range m.Variables {
		if m.Variables[i].Kind == VarPath {
			m.Variables[i].Default = &pool
		}
	}
	for i, g := range m.grants {
		if sg, ok := g.(StorageGrant); ok {
			sg.Default = &pool
			m.grants[i] = sg
		}
	}
	p, kind, varName, err := svc.backupHostPath("immich", viewEnabled(m, nil, nil), nil, nil, BackupDir{Label: "l", Path: "/pool/immich/upload"})
	if err != nil || p != upload || kind != BackupFolderKindPathVariable || varName != "PHOTOS" {
		t.Errorf("under a storage bind = %q, %q, %q, %v", p, kind, varName, err)
	}
}

func TestRunPrepareStartsTheUnitInsideTheStack(t *testing.T) {
	t.Parallel()
	svc, _, h := newServiceOn(t)
	ctx := context.Background()
	h.On("systemctl", "--machine=immich", "start").Reply("")
	if err := svc.RunPrepare(ctx, "immich", "postgresqlBackup.service"); err != nil {
		t.Fatal(err)
	}
	calls := h.CallsMatching("systemctl", "--machine=immich", "start")
	if len(calls) != 1 || argv(calls[0]) != "systemctl --machine=immich start -- postgresqlBackup.service" {
		t.Fatalf("calls = %+v", calls)
	}

	h.On("systemctl", "--machine=media", "start").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		return fail(1, "Job for dump.service failed.")
	})
	err := svc.RunPrepare(ctx, "media", "dump.service")
	if err == nil || !strings.Contains(err.Error(), "dump.service") || !strings.Contains(err.Error(), "media") {
		t.Errorf("err = %v, want it to name the unit and the stack", err)
	}
	// Nothing that is not a unit name reaches systemctl.
	if err := svc.RunPrepare(ctx, "immich", "--now"); err == nil {
		t.Error("a unit name that is an option was accepted")
	}
}

func TestParseAndFormatBackupHooks(t *testing.T) {
	t.Parallel()
	raw := backupManifest("", `{
	  "prepare": "dump.service",
	  "after": "after.service",
	  "restored": "restored.service",
	  "folders": [{"label": "State", "path": "/var/lib/app"}]
	}`)
	m := mustParse(t, raw)
	if m.Backup == nil || m.Backup.Prepare != "dump.service" || m.Backup.After != "after.service" || m.Backup.Restored != "restored.service" {
		t.Fatalf("backup = %+v", m.Backup)
	}
	again, err := ParseManifest([]byte(encode(m)), "example.com")
	if err != nil || !reflect.DeepEqual(again, m) {
		t.Fatalf("decode(encode) = %+v, %v", again, err)
	}
	am := revision("r", "u", m, 0).Manifest
	if am.Backup == nil || am.Backup.Prepare != "dump.service" || am.Backup.After != "after.service" || am.Backup.Restored != "restored.service" {
		t.Fatalf("API manifest backup = %+v", am.Backup)
	}

	// FormatManifest bumps version to 1.4 when after or restored is set, and
	// keeps hook-only backup sections without folders.
	for _, tc := range []struct {
		name   string
		backup string
		want   string
	}{
		{"both", `{"prepare":"dump.service","after":"after.service","restored":"restored.service"}`, `"after": "after.service"`},
		{"after only", `{"after":"after.service"}`, `"after": "after.service"`},
		{"restored only", `{"restored":"restored.service"}`, `"restored": "restored.service"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := FormatManifest([]byte(backupManifest("", tc.backup)))
			if err != nil {
				t.Fatalf("FormatManifest: %v", err)
			}
			s := string(out)
			if !strings.Contains(s, `"version": "1.4"`) || !strings.Contains(s, tc.want) {
				t.Errorf("formatted = \n%s", s)
			}
			// Idempotent.
			again, err := FormatManifest(out)
			if err != nil || string(again) != s {
				t.Errorf("second FormatManifest differed: err=%v\n%s", err, again)
			}
		})
	}
}

func TestCheckBackupUnits(t *testing.T) {
	t.Parallel()
	sys := t.TempDir()
	etcDir := filepath.Join(sys, "etc", "systemd", "system")
	libDir := filepath.Join(sys, "systemd", "lib", "systemd", "system")
	storeDir := filepath.Join(sys, "store-units")
	must(t, os.MkdirAll(etcDir, 0o755))
	must(t, os.MkdirAll(libDir, 0o755))
	must(t, os.MkdirAll(storeDir, 0o755))

	// Regular unit in etc/systemd/system.
	must(t, os.WriteFile(filepath.Join(etcDir, "after.service"), []byte("[Unit]\n"), 0o644))
	// Symlinked unit (the NixOS etc/systemd/system layout).
	target := filepath.Join(storeDir, "restored.service")
	must(t, os.WriteFile(target, []byte("[Unit]\n"), 0o644))
	must(t, os.Symlink(target, filepath.Join(etcDir, "restored.service")))
	// Unit in systemd/lib/systemd/system.
	must(t, os.WriteFile(filepath.Join(libDir, "lib-hook.service"), []byte("[Unit]\n"), 0o644))
	// Template unit and a masked instance of it.
	must(t, os.WriteFile(filepath.Join(etcDir, "hook@.service"), []byte("[Unit]\n"), 0o644))
	must(t, os.Symlink("/dev/null", filepath.Join(etcDir, "hook@masked.service")))
	// Masked regular unit.
	must(t, os.Symlink("/dev/null", filepath.Join(etcDir, "masked.service")))

	mk := func(after, restored string) Manifest {
		return Manifest{Backup: &Backup{Prepare: "missing-prepare.service", After: after, Restored: restored}}
	}

	// No hooks: passes even on an empty path (prepare is not checked here).
	if err := CheckBackupUnits("/nonexistent", mk("", "")); err != nil {
		t.Errorf("no hooks: %v", err)
	}
	// Present units (regular, symlinked, lib, template instance) pass.
	for _, tc := range []struct{ after, restored string }{
		{"after.service", "restored.service"},
		{"lib-hook.service", "hook@db.service"},
		{"after.service", ""},
		{"", "restored.service"},
	} {
		if err := CheckBackupUnits(sys, mk(tc.after, tc.restored)); err != nil {
			t.Errorf("CheckBackupUnits(%q, %q) = %v, want nil", tc.after, tc.restored, err)
		}
	}

	// Missing, masked, masked template instance, and bare template are refused.
	for _, tc := range []struct {
		name, after, restored, want string
	}{
		{"missing after", "nope.service", "restored.service", "backup.after"},
		{"missing restored", "after.service", "nope.service", "backup.restored"},
		{"masked after", "masked.service", "", "backup.after"},
		{"masked template instance", "hook@masked.service", "", "backup.after"},
		{"bare template", "hook@.service", "", "template unit without an instance name"},
		{"missing template", "other@db.service", "", "backup.after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckBackupUnits(sys, mk(tc.after, tc.restored))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestBuildRejectsMissingBackupHookUnits(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newServiceOn(t)

	// Build produces a store path without the declared after unit: install fails.
	m := backupManifest("", `{"after": "after-backup.service", "restored": "post-restore.service"}`)
	installed(t, svc, fs, m)
	s := finished(t, svc, svc.Start)
	if s.Operation == nil || !strings.Contains(s.Operation.Error, "backup.after") || !strings.Contains(s.Operation.Error, "after-backup.service") {
		t.Fatalf("install with missing hook unit: op = %+v", s.Operation)
	}
	if s.Generation != 0 {
		t.Errorf("generation = %d, want 0 after failed hook check", s.Generation)
	}

	// Once both hook units exist in the built system, install succeeds.
	goodSys := t.TempDir()
	etcDir := filepath.Join(goodSys, "etc", "systemd", "system")
	must(t, os.MkdirAll(etcDir, 0o755))
	must(t, os.WriteFile(filepath.Join(etcDir, "after-backup.service"), []byte("[Unit]\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(etcDir, "post-restore.service"), []byte("[Unit]\n"), 0o644))
	svc.checkBackupUnits = func(_ string, manifest Manifest) error {
		return CheckBackupUnits(goodSys, manifest)
	}

	s = finished(t, svc, svc.Start)
	if s.Operation == nil || s.Operation.Error != "" || s.Generation != 1 {
		t.Fatalf("install with present hook units: gen=%d op=%+v", s.Generation, s.Operation)
	}
}

func TestBackupHooksAndRunAfterAndRestored(t *testing.T) {
	t.Parallel()
	svc, fs, h := newServiceOn(t)
	ctx := context.Background()

	// Hook-only backup section (no folders): BackupHooks still returns them.
	installed(t, svc, fs, backupManifest("", `{"prepare": "dump.service", "after": "after.service", "restored": "restored.service"}`))
	hooks, err := svc.BackupHooks(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	want := stackbackup.Hooks{Prepare: "dump.service", After: "after.service", Restored: "restored.service"}
	if hooks != want {
		t.Fatalf("BackupHooks = %+v, want %+v", hooks, want)
	}

	// Unknown stack returns not found.
	if _, err := svc.BackupHooks(ctx, "nope"); err == nil {
		t.Error("BackupHooks on unknown stack succeeded")
	}

	// RunAfter and RunRestored call systemctl --machine=<stack> start -- <unit>.
	h.On("systemctl", "--machine=immich", "start").Reply("")
	if err := svc.RunAfter(ctx, "immich", "after.service"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RunRestored(ctx, "immich", "restored.service"); err != nil {
		t.Fatal(err)
	}
	calls := h.CallsMatching("systemctl", "--machine=immich", "start")
	if len(calls) != 2 ||
		argv(calls[0]) != "systemctl --machine=immich start -- after.service" ||
		argv(calls[1]) != "systemctl --machine=immich start -- restored.service" {
		t.Fatalf("calls = %+v", calls)
	}

	h.On("systemctl", "--machine=media", "start").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		return fail(1, "Job failed.")
	})
	if err := svc.RunAfter(ctx, "media", "after.service"); err == nil || !strings.Contains(err.Error(), "post-backup") || !strings.Contains(err.Error(), "after.service") || !strings.Contains(err.Error(), "media") {
		t.Errorf("RunAfter err = %v", err)
	}
	if err := svc.RunRestored(ctx, "media", "restored.service"); err == nil || !strings.Contains(err.Error(), "post-restore") || !strings.Contains(err.Error(), "restored.service") || !strings.Contains(err.Error(), "media") {
		t.Errorf("RunRestored err = %v", err)
	}
	if err := svc.RunAfter(ctx, "immich", "--now"); err == nil {
		t.Error("RunAfter accepted an option as unit name")
	}
	if err := svc.RunRestored(ctx, "immich", "bad.timer"); err == nil {
		t.Error("RunRestored accepted a non-.service unit")
	}
}

// addedCalls records what OnBackupFoldersAdded hears.
type addedCalls struct {
	mu    sync.Mutex
	calls [][]string
}

func (a *addedCalls) listen(svc *Service) {
	svc.OnBackupFoldersAdded(func(_ context.Context, stack string, keys []string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.calls = append(a.calls, append([]string{stack}, keys...))
	})
}

func (a *addedCalls) got() [][]string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([][]string(nil), a.calls...)
}

func TestBackupFoldersAddedIsHeardOnceAfterAHealthyInstallAndUpdate(t *testing.T) {
	t.Parallel()
	svc, fs, h := newServiceOn(t)
	var heard addedCalls
	heard.listen(svc)
	one := `{"folders": [{"label": "Dumps", "path": "/var/backup/postgresql"}]}`
	installed(t, svc, fs, backupManifest("", one))
	if len(heard.got()) != 0 {
		t.Fatalf("heard before anything ran: %v", heard.got())
	}

	// The install: every folder is new.
	if s := finished(t, svc, svc.Start); s.Operation.Error != "" {
		t.Fatalf("install: %+v", s.Operation)
	}
	want := [][]string{{"immich", "/var/backup/postgresql"}}
	if !reflect.DeepEqual(heard.got(), want) {
		t.Fatalf("after the install heard %v, want %v", heard.got(), want)
	}

	// Stopping and starting what is already built is not an install.
	finished(t, svc, svc.Stop)
	finished(t, svc, svc.Start)
	if !reflect.DeepEqual(heard.got(), want) {
		t.Fatalf("a plain start was heard: %v", heard.got())
	}

	// An update that adds a folder: only the new one.
	two := `{"folders": [{"label": "Dumps", "path": "/var/backup/postgresql"}, {"label": "Config", "path": "/var/lib/app"}]}`
	release(t, svc, fs, "bbbbbbb2", backupManifest("", two))
	if s := finished(t, svc, svc.Update); s.Operation.Error != "" || s.Generation != 2 {
		t.Fatalf("update: %+v", s)
	}
	want = append(want, []string{"immich", "/var/lib/app"})
	if !reflect.DeepEqual(heard.got(), want) {
		t.Fatalf("after the update heard %v, want %v", heard.got(), want)
	}

	// An update that adds none is not heard.
	release(t, svc, fs, "ccccccc3", strings.Replace(backupManifest("", two), `"port": 2283`, `"port": 3001`, 1))
	if s := finished(t, svc, svc.Update); s.Operation.Error != "" || s.Generation != 3 {
		t.Fatalf("second update: %+v", s)
	}
	if !reflect.DeepEqual(heard.got(), want) {
		t.Fatalf("an update without new folders was heard: %v", heard.got())
	}

	// An update that is rolled back as unhealthy is not heard either.
	three := strings.Replace(two, `]}`, `, {"label": "More", "path": "/var/lib/more"}]}`, 1)
	h.mu.Lock()
	h.unhealthy["/nix/store/ddddddd4-system"] = true
	h.mu.Unlock()
	svc.healthTimeout = 0
	release(t, svc, fs, "ddddddd4", backupManifest("", three))
	if s := finished(t, svc, svc.Update); s.Operation.Error == "" {
		t.Fatalf("the unhealthy update did not fail: %+v", s)
	}
	if !reflect.DeepEqual(heard.got(), want) {
		t.Fatalf("a rolled-back update was heard: %v", heard.got())
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// evalPath is p with its symlinks resolved, so it compares equal to what the
// resolver returns.
func evalPath(t *testing.T, p string) string {
	t.Helper()
	real, err := storage.ResolveExisting(p)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestBackupSnapshotDataAndFolderKinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, _ := newServiceOn(t)

	mediaDir := "/srv/homelab-test-absent/media"
	extraDir := "/srv/homelab-test-absent/extra"
	svc.statDir = func(string) error { return nil }

	manifest := `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "grants": {"routes": [{"host": "immich.example.com", "port": 2283}]},
  "variables": [
    {"name": "MEDIA_DIR", "kind": "path", "description": "", "mount": "/media", "required": true},
    {"name": "API_KEY", "kind": "secret", "description": "", "required": true}
  ],
  "health": {"units": ["immich-server.service"]},
  "backup": {"folders": [{"label": "Media", "variable": "MEDIA_DIR"}, {"label": "Dumps", "path": "/var/backup/pg"}]}
}`
	installed(t, svc, fs, manifest)
	if _, err := svc.SetVariable(ctx, "immich", "MEDIA_DIR", StackVariableSet{Value: mediaDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetVariable(ctx, "immich", "API_KEY", StackVariableSet{Value: "super-secret-value"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetFolders(ctx, "immich", StackFoldersSet{
		Folders: []StackFolderIn{{Path: extraDir, Mount: "/extra", ReadOnly: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetEgress(ctx, "immich", StackEgressSet{
		Egress: []StackEgressIn{{To: "lan", Port: 8443, Proto: "tcp"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Verify BackupStacks reports path_variable vs state folder kinds.
	stacksList, err := svc.BackupStacks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(stacksList) != 1 || len(stacksList[0].Folders) != 2 {
		t.Fatalf("stacks = %+v", stacksList)
	}
	f0, f1 := stacksList[0].Folders[0], stacksList[0].Folders[1]
	if f0.Key != "MEDIA_DIR" || f0.Kind != BackupFolderKindPathVariable || f0.Variable != "MEDIA_DIR" {
		t.Errorf("folder 0 = %+v, want path_variable MEDIA_DIR", f0)
	}
	if f1.Key != "/var/backup/pg" || f1.Kind != BackupFolderKindState || f1.ContainerPath != "/var/backup/pg" {
		t.Errorf("folder 1 = %+v, want state /var/backup/pg", f1)
	}

	// Verify BackupSnapshotData returns lock fields, plain-text variables, added folders and egress.
	data, err := svc.BackupSnapshotData(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if data.Name != "immich" || data.Commit == "" || data.Source == "" || len(data.Manifest) == 0 {
		t.Fatalf("missing core stack fields: %+v", data)
	}
	foundSecret := false
	for _, v := range data.Variables {
		if v.Name == "API_KEY" && v.Value == "super-secret-value" && v.Secret {
			foundSecret = true
		}
	}
	if !foundSecret {
		t.Errorf("plain-text secret variable missing: %+v", data.Variables)
	}
	if len(data.AddedFolders) != 1 || data.AddedFolders[0].Mount != "/extra" || !data.AddedFolders[0].ReadOnly {
		t.Errorf("added folders = %+v", data.AddedFolders)
	}
	if len(data.Egress) != 1 || data.Egress[0].To != "lan" || data.Egress[0].Port != 8443 || data.Egress[0].Proto != "tcp" {
		t.Errorf("egress = %+v", data.Egress)
	}
}

func TestExportSSHKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := newServiceOn(t)

	// Before any keys exist, ExportSSHKeys returns empty without error.
	empty, err := svc.ExportSSHKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Keys) != 0 || empty.KnownHosts != "" {
		t.Fatalf("empty export = %+v", empty)
	}

	svc.sshKeys = newSSHKeyStore(t.TempDir())
	// Create host key, a repo key, and known_hosts.
	hostKey, err := svc.sshKeys.ensureHostKey()
	if err != nil {
		t.Fatal(err)
	}
	repoKey, err := svc.sshKeys.ensureRepoKey("owner", "private-stack")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.sshKeys.ensureKnownHosts(); err != nil {
		t.Fatal(err)
	}

	got, err := svc.ExportSSHKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Keys) != 2 {
		t.Fatalf("exported %d keys, want 2: %+v", len(got.Keys), got.Keys)
	}
	if !strings.Contains(got.KnownHosts, "github.com") {
		t.Errorf("known_hosts missing pinned keys: %q", got.KnownHosts)
	}
	seen := map[string]stackbackup.SSHKey{}
	for _, k := range got.Keys {
		seen[k.Name] = k
	}
	if k := seen[hostKey.Name]; !strings.Contains(k.PrivateKey, "BEGIN OPENSSH PRIVATE KEY") || k.PublicKey != hostKey.PublicKey {
		t.Errorf("host key mismatch: %+v", k)
	}
	if k := seen[repoKey.Name]; !strings.Contains(k.PrivateKey, "BEGIN OPENSSH PRIVATE KEY") || k.PublicKey != repoKey.PublicKey {
		t.Errorf("repo key mismatch: %+v", k)
	}
}

// Keys exported on one host come back on another with the same names, so a
// private-repo stack's key is the one its forge trusts; the new host's other
// keys stay and known_hosts gains the old host's lines.
func TestImportSSHKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	old, _, _ := newServiceOn(t)
	old.sshKeys = newSSHKeyStore(t.TempDir())
	repoKey, err := old.sshKeys.ensureRepoKey("owner", "private-stack")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.sshKeys.ensureKnownHosts(); err != nil {
		t.Fatal(err)
	}
	exported, err := old.ExportSSHKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exported.KnownHosts += "git.example.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample\n"

	fresh, _, _ := newServiceOn(t)
	fresh.sshKeys = newSSHKeyStore(t.TempDir())
	own, err := fresh.sshKeys.ensureHostKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.ImportSSHKeys(ctx, exported); err != nil {
		t.Fatal(err)
	}
	got, err := fresh.sshKeys.readKey(repoKey.Name)
	if err != nil || got.PublicKey != repoKey.PublicKey || got.Fingerprint != repoKey.Fingerprint {
		t.Fatalf("restored repo key = %+v %v, want %+v", got, err, repoKey)
	}
	if k, err := fresh.sshKeys.readKey(HostSSHKeyName); err != nil || k.PublicKey != own.PublicKey {
		t.Fatalf("the new host's own key changed: %+v %v", k, err)
	}
	kh, _ := os.ReadFile(filepath.Join(fresh.sshKeys.dir, knownHostsFileName))
	if !strings.Contains(string(kh), "git.example.com") || !strings.Contains(string(kh), "github.com") {
		t.Fatalf("known_hosts = %q", kh)
	}

	if err := fresh.ImportSSHKeys(ctx, stackbackup.SSHKeys{Keys: []stackbackup.SSHKey{{Name: "../x", PrivateKey: "x"}}}); err == nil {
		t.Fatal("a key name outside the directory was taken")
	}
	if err := fresh.ImportSSHKeys(ctx, stackbackup.SSHKeys{Keys: []stackbackup.SSHKey{{Name: "bad", PrivateKey: "not a key"}}}); err == nil {
		t.Fatal("a key that does not parse was taken")
	}
}

func TestSubvolumeDeleteStoppedStack(t *testing.T) {
	svc, source, _ := newServiceOn(t)
	svc.statDir = func(string) error { return nil }
	installed(t, svc, source, v7Vars(photosPath))
	ctx := t.Context()
	if _, err := svc.SetFolders(ctx, "immich", StackFoldersSet{Folders: []StackFolderIn{{Path: "/pool/library/one", Mount: "/shares/photos", ReadOnly: true}}}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/pool/immich", "/pool/immich/library", "/pool/library", "/pool/library/one", "/pool/library/one/sub"} {
		if err := svc.CheckSubvolumeDelete(ctx, target); err == nil || !strings.Contains(err.Error(), "stack immich") {
			t.Errorf("delete %s: %v", target, err)
		}
	}
	if err := svc.CheckSubvolumeDelete(ctx, "/pool/library2"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(varsFileAt(svc.stateDir("immich")), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckSubvolumeDelete(ctx, "/pool/library2"); err == nil || !strings.Contains(err.Error(), "bindings") {
		t.Fatalf("unreadable binds: %v", err)
	}
}

func TestSubvolumeDeleteUnreadableManifest(t *testing.T) {
	svc, source, _ := newServiceOn(t)
	installed(t, svc, source, v7Vars(photosPath))
	ctx := t.Context()
	q := svc.st.Queries()
	if err := q.SetStackFetched(ctx, store.SetStackFetchedParams{Name: "immich", Rev: "broken", Manifest: "{"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckSubvolumeDelete(ctx, "/pool/any"); err == nil || !strings.Contains(err.Error(), "manifest for stack immich") {
		t.Fatalf("unreadable fetched manifest: %v", err)
	}
	if _, err := q.ApproveStackFetched(ctx, store.ApproveStackFetchedParams{Name: "immich", Rev: "broken"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckSubvolumeDelete(ctx, "/pool/any"); err == nil || !strings.Contains(err.Error(), "manifest for stack immich") {
		t.Fatalf("unreadable manifest: %v", err)
	}
}

func TestSubvolumeDeleteSambaShares(t *testing.T) {
	svc, source, _ := newServiceOn(t)
	svc.statDir = func(string) error { return nil }
	source.set("aaaaaaa1", v1SambaManifest)
	ctx := t.Context()
	if _, err := svc.Add(ctx, src, "files"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "files", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetFolders(ctx, "files", StackFoldersSet{Folders: []StackFolderIn{{Path: "/pool/media", Mount: "/shares/media"}, {Path: "/pool/other", Mount: "/other"}}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckSubvolumeDelete(ctx, "/pool/media"); err != nil {
		t.Fatalf("Samba share: %v", err)
	}
	if err := svc.CheckSubvolumeDelete(ctx, "/pool/other"); err == nil {
		t.Fatal("ignored a non-share bind")
	}
}

func TestSubvolumeDeletePendingStackRestart(t *testing.T) {
	svc, source, h := newServiceOn(t)
	installed(t, svc, source, v7Vars(photosPath))
	ctx := t.Context()
	if err := svc.st.Queries().SetStackBootedArgs(ctx, store.SetStackBootedArgsParams{Name: "immich", Args: `["systemd-nspawn","--bind-ro=/pool/old:/library:idmap"]`}); err != nil {
		t.Fatal(err)
	}
	h.running = true
	if err := svc.CheckSubvolumeDelete(ctx, "/pool/old"); err == nil || !strings.Contains(err.Error(), "restart") {
		t.Fatalf("running with old bind: %v", err)
	}
	h.running = false
	if err := svc.CheckSubvolumeDelete(ctx, "/pool/old"); err != nil {
		t.Fatalf("stopped with outdated bind: %v", err)
	}
}

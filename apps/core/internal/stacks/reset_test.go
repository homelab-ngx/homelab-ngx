package stacks

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const resetManifest = `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "health": {"units": ["immich-server.service"]},
  "backup": {"folders": [
    {"label": "App settings", "path": "/var/lib/app"},
    {"label": "Dumps", "path": "/var/backup/app"}
  ]}
}`

type resetSnapshotter struct {
	mu        sync.Mutex
	dest      string
	id        string
	err       error
	calls     int
	lastStack string
}

func (s *resetSnapshotter) StackSnapshotDestination(context.Context, string) (string, error) {
	return s.dest, nil
}

func (s *resetSnapshotter) TakeStackSnapshot(_ context.Context, stack string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.lastStack = stack
	return s.id, s.err
}

func TestResetAppDataStopsClearsRestartsAndRefusesBusy(t *testing.T) {
	t.Parallel()
	svc, fs, h := newServiceOn(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", resetManifest)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	finished(t, svc, svc.Start)

	var eventsMu sync.Mutex
	var events []string
	svc.LogEventsTo(func(_ int, msg string, _ map[string]string) error {
		eventsMu.Lock()
		events = append(events, msg)
		eventsMu.Unlock()
		return nil
	})
	snap := &resetSnapshotter{dest: "offsite", id: "abcdef123456"}
	svc.UseStackSnapshotter(snap)

	root := filepath.Join(evalPath(t, svc.stateDir("immich")), "root")
	appDir := filepath.Join(root, "var/lib/app")
	dumpDir := filepath.Join(root, "var/backup/app")
	must(t, os.MkdirAll(filepath.Join(appDir, "cache"), 0o755))
	must(t, os.WriteFile(filepath.Join(appDir, "data.db"), []byte("old-data"), 0o600))
	must(t, os.WriteFile(filepath.Join(appDir, "cache", "thumb"), []byte("cache"), 0o600))
	must(t, os.MkdirAll(dumpDir, 0o700))
	must(t, os.WriteFile(filepath.Join(dumpDir, "dump.sql"), []byte("dump"), 0o600))
	must(t, os.Chmod(appDir, 0o750))
	must(t, os.Chmod(dumpDir, 0o700))
	keep := filepath.Join(svc.stateDir("immich"), "keep.txt")
	must(t, os.WriteFile(keep, []byte("untouched"), 0o600))

	res, err := svc.ResetAppData(ctx, "immich", true)
	must(t, err)
	if res.SnapshotId != snap.id || !slices.Equal(res.ClearedPaths, []string{appDir, dumpDir}) {
		t.Fatalf("result = %+v, want snapshot %q and paths %v", res, snap.id, []string{appDir, dumpDir})
	}
	for path, wantMode := range map[string]os.FileMode{appDir: 0o750, dumpDir: 0o700} {
		entries, err := os.ReadDir(path)
		if err != nil || len(entries) != 0 {
			t.Errorf("%s entries = %v, err = %v; want empty", path, entries, err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Errorf("%s stat: %v", path, err)
			continue
		}
		if fi.Mode().Perm() != wantMode {
			t.Errorf("%s mode = %v; want %v", path, fi.Mode().Perm(), wantMode)
		}
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "untouched" {
		t.Errorf("file outside data folders changed: %q, %v", b, err)
	}
	s, err := svc.Get(ctx, "immich")
	must(t, err)
	if !s.Running || !s.WantRunning || s.Operation == nil || s.Operation.Kind != StackOperationKindResetAppData || s.Operation.Error != "" {
		t.Errorf("stack after reset = running %v want %v operation %+v", s.Running, s.WantRunning, s.Operation)
	}
	if s.ResetAppData == nil || len(s.ResetAppData.Folders) != 2 || s.ResetAppData.BackupDestination != "offsite" {
		t.Errorf("reset_app_data = %+v", s.ResetAppData)
	}
	if snap.calls != 1 || snap.lastStack != "immich" {
		t.Errorf("snapshotter calls = %d, stack %q", snap.calls, snap.lastStack)
	}
	if n := len(h.CallsMatching("systemctl", "stop")); n != 1 {
		t.Errorf("stop calls = %d, want 1", n)
	}
	if n := len(h.CallsMatching("systemd-run", "--unit=homelab-stack-immich")); n != 2 {
		t.Errorf("container boots = %d, want 2 (initial start and reset)", n)
	}
	eventsMu.Lock()
	logged := strings.Join(events, "\n")
	eventsMu.Unlock()
	if !strings.Contains(logged, "reset app data: cleared 2 paths, snapshot "+snap.id) {
		t.Errorf("journal events lack reset entry:\n%s", logged)
	}

	// A stack with an operation in flight refuses a reset.
	o, err := svc.begin(ctx, "immich", opUpdate)
	must(t, err)
	_, err = svc.ResetAppData(ctx, "immich", false)
	wantCode(t, err, 409, "busy")
	svc.finish("immich", o, nil)
}

package stacks

import (
	"context"
	"strings"
	"testing"
)

func TestHostPathOnArrays(t *testing.T) {
	t.Parallel()
	arrays := []string{"/pool", "/cache", "/var/mnt/tank"} // tank: an array made before roles
	for _, p := range []string{"/pool/media", "/cache2/db", "/pool9/a/b", "/var/mnt/tank/media", "/pool/appdatax"} {
		if err := hostPath(p, "", arrays, false); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	for p, want := range map[string]string{
		"/pool":                    "whole Pool or Cache",
		"/cache3":                  "whole Pool or Cache",
		"/var/mnt/tank":            "whole Pool or Cache",
		"/pool/appdata":            "keep their state",
		"/cache/appdata/immich":    "keep their state",
		"/pool2/.snapshots/x":      "snapshots",
		"/var/mnt/tank/.snapshots": "snapshots",
		"/var/mnt/usb/photos":      "on a partition",
	} {
		if err := hostPath(p, "", arrays, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", p, err, want)
		}
	}
	// The loose check, for a path a stack already has, keeps a partition.
	if err := validHostPath("/var/mnt/usb/photos", ""); err != nil {
		t.Errorf("loose: %v", err)
	}
	if !onPartition("/var/mnt/usb/photos", arrays) || onPartition("/var/mnt/tank/x", arrays) || onPartition("/pool/x", arrays) {
		t.Error("onPartition")
	}
}

// putPaths stores a variable and an added folder for immich as an older
// daemon may have left them, past today's checks.
func putPaths(t *testing.T, svc *Service, variable, folder string) {
	t.Helper()
	svc.varsMu.Lock()
	defer svc.varsMu.Unlock()
	f, err := svc.loadVarsFile("immich")
	if err != nil {
		t.Fatal(err)
	}
	f.Variables = []storedVar{{Name: "PHOTOS", Value: variable}, {Name: "TOKEN", Value: "/var/mnt/tank/x", Secret: true}}
	f.Folders = []storedFolder{{Host: folder, Mount: "/music"}}
	if err := svc.saveVarsFile("immich", f); err != nil {
		t.Fatal(err)
	}
}

func TestRewritePaths(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newRuntime(t)
	ctx := context.Background()
	release(t, svc, fs, "bbbbbbb2", v7Vars(photosPath))
	putPaths(t, svc, "/var/mnt/tank/photos", "/var/mnt/tank")
	if err := svc.RewritePaths(ctx, "/var/mnt/tank", "/pool"); err != nil {
		t.Fatal(err)
	}
	f, err := svc.loadVarsFile("immich")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range f.Variables {
		want := map[string]string{"PHOTOS": "/pool/photos", "TOKEN": "/var/mnt/tank/x"}[v.Name]
		if v.Value != want {
			t.Errorf("%s = %q, want %q", v.Name, v.Value, want)
		}
	}
	if f.Folders[0].Host != "/pool" {
		t.Errorf("folder = %q", f.Folders[0].Host)
	}
	// A path that only shares a prefix stays.
	putPaths(t, svc, "/var/mnt/tankx/photos", "/var/mnt/tankx")
	if err := svc.RewritePaths(ctx, "/var/mnt/tank", "/pool"); err != nil {
		t.Fatal(err)
	}
	if f, _ = svc.loadVarsFile("immich"); f.Variables[0].Value != "/var/mnt/tankx/photos" {
		t.Errorf("PHOTOS = %q", f.Variables[0].Value)
	}
}

func TestCheckPartitionPaths(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()
	svc.statDir = func(string) error { return nil }
	release(t, svc, fs, "bbbbbbb2", v7Vars(photosPath))
	key := partitionProblemKey("immich")
	problem := func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.problems[key]
	}

	putPaths(t, svc, "/var/mnt/usb/photos", "/pool/music")
	svc.CheckPartitionPaths(ctx)
	if p := problem(); !strings.Contains(p, "/var/mnt/usb/photos") || !strings.Contains(p, "[/stacks/immich]") {
		t.Fatalf("problem = %q", p)
	}
	// Moving the variable to an array closes it.
	if _, err := svc.SetVariable(ctx, "immich", "PHOTOS", StackVariableSet{Value: "/pool/photos"}); err != nil {
		t.Fatal(err)
	}
	if p := problem(); p != "" {
		t.Fatalf("still open: %q", p)
	}
	// A partition path is refused for a new value.
	if _, err := svc.SetVariable(ctx, "immich", "PHOTOS", StackVariableSet{Value: "/var/mnt/usb/photos"}); err == nil {
		t.Fatal("a partition path was taken")
	}
}

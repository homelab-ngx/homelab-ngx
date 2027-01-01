package stacks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileGate(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.host.ProfilesDir = t.TempDir()
	if err := s.profileGate("photos", 4); err != nil {
		t.Fatalf("no profile: %v", err)
	}
	if err := os.MkdirAll(s.profileDir("photos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("system-7-link", filepath.Join(s.profileDir("photos"), "system")); err != nil {
		t.Fatal(err)
	}
	if err := s.profileGate("photos", 7); err != nil {
		t.Fatalf("the same generation: %v", err)
	}
	if err := s.profileGate("photos", 4); err == nil || !strings.Contains(err.Error(), "generation 7") {
		t.Fatalf("another generation: %v", err)
	}
}

// TestAMismatchedStackKeepsRunning: what stops a stack to start it again is
// refused while it still runs, and an update is the way out.
func TestAMismatchedStackKeepsRunning(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newServiceOn(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", resetManifest)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	finished(t, svc, svc.Start)
	data := filepath.Join(evalPath(t, svc.stateDir("immich")), "root/var/lib/app/data.db")
	must(t, os.MkdirAll(filepath.Dir(data), 0o755))
	must(t, os.WriteFile(data, []byte("data"), 0o600))
	_, err := svc.Update(ctx, "immich")
	wantCode(t, err, 409, "up_to_date")

	must(t, os.MkdirAll(svc.profileDir("immich"), 0o755))
	must(t, os.Symlink("system-7-link", svc.profile("immich")))

	_, err = svc.Restart(ctx, "immich")
	wantCode(t, err, 409, "generation_mismatch")
	_, err = svc.ResetAppData(ctx, "immich", false)
	wantCode(t, err, 409, "generation_mismatch")
	if s, err := svc.Get(ctx, "immich"); err != nil || !s.Running {
		t.Errorf("running = %v, %v", s.Running, err)
	}
	if b, err := os.ReadFile(data); err != nil || string(b) != "data" {
		t.Errorf("app data = %q, %v", b, err)
	}
	r, err := svc.row(ctx, "immich")
	must(t, err)
	if err := svc.updateCheck(ctx, "immich", false)(r); err != nil {
		t.Errorf("update refused: %v", err)
	}
}

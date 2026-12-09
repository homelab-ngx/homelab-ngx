package stacks

import (
	"os"
	"strings"
	"testing"
)

func TestJournaldDropIn(t *testing.T) {
	dir := t.TempDir()
	s := &Service{}
	changed, err := s.writeJournald(dir)
	if err != nil || !changed {
		t.Fatalf("first write: %v %v", changed, err)
	}
	if b, _ := os.ReadFile(journaldFileAt(dir)); string(b) != defaultJournald {
		t.Errorf("without a profile: %q", b)
	}
	s.UseJournald(func() string { return "[Journal]\nSyncIntervalSec=15m\n" })
	if changed, _ := s.writeJournald(dir); !changed {
		t.Error("a new interval is not a change")
	}
	if changed, _ := s.writeJournald(dir); changed {
		t.Error("the same interval is a change")
	}
	if b, _ := os.ReadFile(journaldFileAt(dir)); !strings.Contains(string(b), "SyncIntervalSec=15m") {
		t.Errorf("drop-in: %q", b)
	}
	// stack-base.nix links it where the stack's journald reads drop-ins.
	if !strings.Contains(BaseModule, `"systemd/journald.conf.d/50-homelab.conf".source = "/run/homelab/net/journald.conf"`) {
		t.Error("stack-base.nix does not link the journald drop-in")
	}
}

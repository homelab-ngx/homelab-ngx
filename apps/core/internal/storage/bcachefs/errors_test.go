package bcachefs

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
)

func TestParseSuperErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		out  string
		want uint64
	}{
		"none": {"Options:\n  errors:   continue [fix_safe] panic ro \n\nerrors_v2 (size 8):\n", 0},
		"entries": {`Options:
  errors:                                  continue [fix_safe] panic ro

errors_v2 (size 40):
  btree_node_bad_magic                     3 Tue Nov 25 10:01:02 2026
  (unknown error 412)                      2 Tue Nov 25 10:01:02 2026

clean (size 16):
  flags:                                   0
`, 5},
		"old section name": {"errors (size 24):\n  ptr_to_missing_backpointer   7 Mon Nov 24 01:00:00 2026\n", 7},
		"no section":       {"Options:\n  errors:   continue\n", 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := parseSuperErrors(tc.out); got != tc.want {
				t.Errorf("parseSuperErrors = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestFSErrorsAsksForTheErrorsSection(t *testing.T) {
	fake := cmdrunnertest.NewFake()
	fake.On("bcachefs", "show-super", "-f", "errors,errors_v2", "/dev/sda").Reply("errors_v2 (size 24):\n  journal_entry_bad   4 Tue Nov 25 10:01:02 2026\n")
	n, err := New(fake).FSErrors(context.Background(), "/dev/sda")
	if err != nil || n != 4 {
		t.Fatalf("FSErrors = %d, %v; want 4", n, err)
	}
}

func TestIOErrors(t *testing.T) {
	c := New(cmdrunnertest.NewFake())
	c.sysfs = t.TempDir()
	dev := filepath.Join(c.sysfs, "u1", "dev-0")
	if err := os.MkdirAll(dev, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dev, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("io_errors", "IO errors since filesystem creation\n  read:    2\n  write:   1\n  checksum:4\nIO errors since 8 y ago\n  read:    9\n  write:   9\n  checksum:9\n")
	write("label", "hdd.hdd1\n")
	if err := os.Symlink("../../../../devices/pci0000:00/block/sda", filepath.Join(dev, "block")); err != nil {
		t.Fatal(err)
	}
	got, err := c.IOErrors("u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (MemberErrors{Dev: "dev-0", Name: "sda", Label: "hdd.hdd1", Total: 7}) {
		t.Fatalf("IOErrors = %+v", got)
	}
	if got, err := c.IOErrors("not-mounted"); err != nil || len(got) != 0 {
		t.Fatalf("IOErrors of an unmounted filesystem = %+v, %v", got, err)
	}
}

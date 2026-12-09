package installer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
)

func TestSplitRoom(t *testing.T) {
	big := InstallDisk{Name: "nvme0n1", Size: 2000 * gib, Table: "none"}
	big = assess(big)
	if size, ok := splitRoom(big, true, true, 0); !ok || size < 1800*gib || size > 2000*gib-128*gib {
		t.Errorf("2000 GiB erased: %d GiB, %v", size/gib, ok)
	}
	// 1 + 8.125 + 128 + 64 GiB and the slack: 202 GiB is the least that splits.
	for _, c := range []struct {
		size uint64
		ok   bool
	}{{180 * gib, false}, {201 * gib, false}, {202 * gib, true}} {
		d := assess(InstallDisk{Name: "sda", Size: c.size, Table: "none"})
		if _, ok := splitRoom(d, true, true, 0); ok != c.ok {
			t.Errorf("%d GiB erased: split %v, want %v", c.size/gib, ok, c.ok)
		}
	}
	// Into free space: the region picked, not the disk.
	w := assess(windows(512 * mib)) // about 100 GiB free at the end
	if _, ok := splitRoom(w, false, false, w.Free[len(w.Free)-1].Start); ok {
		t.Error("100 GiB of free space was offered the split")
	}
	w.Size += 200 * gib
	w = assess(w)
	last := w.Free[len(w.Free)-1]
	if size, ok := splitRoom(w, false, false, last.Start); !ok || size != last.Size-systemBytes-VarSplitBytes-splitSlack {
		t.Errorf("300 GiB free beside Windows: %d, %v", size, ok)
	}
}

func TestSplitDefinitions(t *testing.T) {
	src := t.TempDir()
	writeFiles(t, src, map[string]string{
		"00-esp.conf": "[Partition]\nType=esp\n",
		"30-var.conf": "[Partition]\nType=var\nLabel=var\nFormat=ext4\nSizeMinBytes=49G\nCopyFiles=/var/lib/extensions:/lib/extensions\n",
	})
	old, oldMount := definitions, mountDir
	definitions, mountDir = src, filepath.Join(t.TempDir(), "esp")
	defer func() { definitions, mountDir = old, oldMount }()
	d, done, err := definitionsFor(false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if d == src {
		t.Fatal("the split changed the image's own definitions")
	}
	v, _ := os.ReadFile(filepath.Join(d, "30-var.conf"))
	if strings.Contains(string(v), "49G") || !strings.Contains(string(v), "SizeMinBytes=128G\nSizeMaxBytes=128G\n") || !strings.Contains(string(v), "CopyFiles=") {
		t.Errorf("var:\n%s", v)
	}
	c, _ := os.ReadFile(filepath.Join(d, "40-cache.conf"))
	if !strings.Contains(string(c), "Label=homelab-cache") || strings.Contains(string(c), "Format=") || !strings.Contains(string(c), "Type="+strings.ToLower(TypeCache)) {
		t.Errorf("cache:\n%s", c)
	}
	if _, err := os.Stat(filepath.Join(d, "00-esp.conf")); err != nil {
		t.Error("the split left out the ESP")
	}
	if b, _ := os.ReadFile(filepath.Join(src, "30-var.conf")); !strings.Contains(string(b), "49G") {
		t.Error("the image's var definition was changed")
	}
}

func TestPlanAndInstallWithTheSplit(t *testing.T) {
	src := t.TempDir()
	writeFiles(t, src, map[string]string{"00-esp.conf": "[Partition]\nType=esp\n", "30-var.conf": "[Partition]\nType=var\nSizeMinBytes=49G\n"})
	old, oldMount := definitions, mountDir
	definitions, mountDir = src, filepath.Join(t.TempDir(), "esp")
	defer func() { definitions, mountDir = old, oldMount }()
	big := assess(InstallDisk{Name: "nvme0n1", Path: "/dev/nvme0n1", Size: 1000 * gib, Table: "none"})
	small := assess(InstallDisk{Name: "sda", Path: "/dev/sda", Size: 128 * gib, Table: "none"})
	f := cmdrunnertest.NewFake()
	var sawCache bool
	f.On("systemd-repart").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		for _, a := range c.Args {
			if dir, ok := strings.CutPrefix(a, "--definitions="); ok {
				_, err := os.Stat(filepath.Join(dir, "40-cache.conf"))
				sawCache = err == nil
			}
		}
		return cmdrunner.Result{Stdout: "[]"}, nil
	})
	s := New(f, fakeDisks{list: []InstallDisk{big, small}}, quiet())
	ctx := context.Background()
	p, err := s.Plan(ctx, "nvme0n1", true, "", 0, true)
	if err != nil || !p.OK || !p.Split || !p.SplitOK || p.CacheSize < 800*gib || !sawCache {
		t.Errorf("split plan: %+v %v, cache definition %v", p, err, sawCache)
	}
	p, err = s.Plan(ctx, "nvme0n1", true, "", 0, false)
	if err != nil || p.Split || !p.SplitOK || sawCache {
		t.Errorf("plan kept whole: %+v %v, cache definition %v", p, err, sawCache)
	}
	// No room: planned without it, and an install that asks for it is refused.
	p, err = s.Plan(ctx, "sda", true, "", 0, true)
	if err != nil || p.Split || p.SplitOK || p.CacheSize != 0 || sawCache {
		t.Errorf("small disk: %+v %v, cache definition %v", p, err, sawCache)
	}
	tok, _ := s.Claim()
	if err := s.Install(ctx, tok, "sda", true, Setup{Hostname: "box", Storage: Storage{Split: true}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("split on a 128 GiB disk: %v", err)
	}
}

func TestSetupRecordsTheSplit(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"lib/extensions/homelab-core.raw": "x"})
	if err := seedVar(dir, Setup{Hostname: "box", Storage: Storage{Split: true}}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "lib/homelab/install.json"))
	if !strings.Contains(string(b), `"storage":{"split":true}`) {
		t.Errorf("install.json: %s", b)
	}
}

package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/storage/bcachefs"
)

// installWorld is a first start after an install that split the disk: sdf
// stands in for the blank partition the install left.
func installWorld(t *testing.T, part bcachefs.SystemPartition, found bool) *world {
	t.Helper()
	w := newWorld(t, false, false)
	const newUUID = "99999999-2222-3333-4444-555555555555"
	w.svc.findSystemPart = func(_ context.Context, typ, label string) (bcachefs.SystemPartition, bool, error) {
		if typ != "TYPE" || label != "homelab-cache" {
			return bcachefs.SystemPartition{}, false, errors.New("asked for " + typ + " " + label)
		}
		return part, found, nil
	}
	w.fake.On("bcachefs", "format").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		d := w.disk("sdf")
		d.fstype, d.label, d.uuid = "bcachefs", "Cache", newUUID
		return cmdrunner.Result{}, nil
	})
	w.fake.On("bcachefs", "show-super").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if d := w.disk(strings.TrimPrefix(c.Args[1], "/dev/")); d == nil || d.fstype != "bcachefs" {
			return cmdrunner.Result{ExitCode: 1}, errors.New("not a bcachefs superblock")
		}
		return cmdrunner.Result{Stdout: "External UUID:  " + newUUID + "\nLabel:  Cache\n  data_replicas:  1\nDevice 0:  /dev/sdf  M\n  Label:  ssd.ssd1\n  State:  rw\n"}, nil
	})
	mi := filepath.Join(t.TempDir(), "mountinfo")
	writeMountInfo(t, mi, "")
	w.svc.mountinfo = mi
	w.fake.On("mount").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.disk("sdf").mount = "/cache"
		return cmdrunner.Result{}, os.WriteFile(mi, []byte("55 29 0:44 / /cache rw,relatime - bcachefs /dev/sdf rw\n"), 0o600)
	})
	return w
}

func TestInstallCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("makes the Cache and sets the folder", func(t *testing.T) {
		w := installWorld(t, bcachefs.SystemPartition{Path: "/dev/sdf"}, true)
		w.svc.NoteInstallSplit(ctx, true)
		if st, _ := w.svc.Status(ctx); st.AppData.Setup != "running" {
			t.Errorf("before: setup %q", st.AppData.Setup)
		}
		w.svc.MakeInstallCache(ctx, "TYPE", "homelab-cache")
		st, err := w.svc.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.AppData.Path != "/cache/appdata" || st.AppData.PoolRole != RoleCache || st.AppData.PoolLabel != "Cache" || st.AppData.Setup != "" {
			t.Errorf("app data = %+v", st.AppData)
		}
		if got := w.commands("bcachefs", "format"); len(got) != 1 || !strings.Contains(got[0], "/dev/sdf") {
			t.Errorf("format = %v", got)
		}
		if len(w.zeroed) != 0 {
			t.Errorf("wiped %v", w.zeroed)
		}
		// Once only: a later start, or a second word from install.json, does nothing.
		w.svc.NoteInstallSplit(ctx, true)
		w.svc.MakeInstallCache(ctx, "TYPE", "homelab-cache")
		if got := w.commands("bcachefs", "format"); len(got) != 1 {
			t.Errorf("formatted again: %v", got)
		}
	})

	t.Run("nothing without the split", func(t *testing.T) {
		w := installWorld(t, bcachefs.SystemPartition{Path: "/dev/sdf"}, true)
		w.svc.NoteInstallSplit(ctx, false)
		w.svc.MakeInstallCache(ctx, "TYPE", "homelab-cache")
		if got := w.commands("bcachefs", "format"); len(got) != 0 {
			t.Errorf("formatted: %v", got)
		}
		if st, _ := w.svc.Status(ctx); st.AppData.Setup != "" || st.AppData.Path != "" {
			t.Errorf("app data = %+v", st.AppData)
		}
	})

	for _, c := range []struct {
		name  string
		part  bcachefs.SystemPartition
		found bool
		want  string
	}{
		{"no partition", bcachefs.SystemPartition{}, false, "no partition homelab-cache"},
		{"holds a file system", bcachefs.SystemPartition{Path: "/dev/sdg", FSType: "ext4"}, true, "already holds ext4"},
		{"mounted", bcachefs.SystemPartition{Path: "/dev/sdf", Mounted: true}, true, "is mounted"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := installWorld(t, c.part, c.found)
			w.svc.NoteInstallSplit(ctx, true)
			w.svc.MakeInstallCache(ctx, "TYPE", "homelab-cache")
			if got := w.commands("bcachefs", "format"); len(got) != 0 || len(w.zeroed) != 0 {
				t.Errorf("formatted %v, wiped %v", got, w.zeroed)
			}
			st, _ := w.svc.Status(ctx)
			if st.AppData.Path != "" || st.AppData.Setup != "failed" || !strings.Contains(st.AppData.SetupError, c.want) {
				t.Errorf("app data = %+v", st.AppData)
			}
			if info := w.svc.AppDataInfo(ctx); !strings.Contains(info.SetupError, c.want) {
				t.Errorf("info = %+v", info)
			}
			// The failure is kept across a restart, and not retried.
			w.svc.installCache = installCacheRecord{}
			w.svc.MakeInstallCache(ctx, "TYPE", "homelab-cache")
			if st, _ := w.svc.Status(ctx); st.AppData.Setup != "failed" {
				t.Errorf("after a restart: %+v", st.AppData)
			}
		})
	}
}

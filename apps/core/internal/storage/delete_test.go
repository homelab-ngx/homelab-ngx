package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"homelab-ngx.com/core/internal/config"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store/storetest"
)

const deleteTree = `[{"path":"data","subvolid":2},{"path":"saved","subvolid":3,"snapshot_parent":"/data"}]`

func deleteHarness(t *testing.T, tree string) (*harness, string, *jobs.Service) {
	t.Helper()
	h := newHarness(t)
	mp := t.TempDir()
	path := mp + "/data"
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cfg.UpsertPool(t.Context(), config.Pool{UUID: poolUUID, Mountpoint: mp, Role: RolePool}); err != nil {
		t.Fatal(err)
	}
	h.fake.On("lsblk").Reply(strings.ReplaceAll(lsblk(true), "/var/mnt/pool", mp))
	h.fake.On("bcachefs", "subvolume", "list", mp).Reply("Path ID Created Flags Size\ndata 2 2026-05-27 21:46 -\n")
	if tree != "" {
		h.fake.On("bcachefs", "subvolume", "list", "--json", "-R", "--snapshots", mp).Reply(tree)
	}
	h.fake.On("bcachefs", "subvolume", "delete", path).Reply("")
	if err := os.WriteFile(h.svc.mountinfo, []byte("10 1 8:1 / "+mp+" rw - bcachefs /dev/sda rw\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, _ := storetest.Open(t)
	h.svc.UseStore(st)
	ok := func(context.Context, string) error { return nil }
	h.svc.UseSubvolumeChecks(ok, ok)
	j := jobs.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.SetBootID("boot")
	h.svc.UseJobs(j)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = j.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return h, path, j
}

func TestSubvolumeDeleteJob(t *testing.T) {
	for _, data := range []bool{false, true} {
		t.Run(fmt.Sprint(data), func(t *testing.T) {
			h, path, j := deleteHarness(t, deleteTree)
			do := serveAPI(t, h)
			del := "/api/storage/subvolume?path=" + path
			if data {
				if err := os.Mkdir(path+"/dir", 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+"/dir/f", []byte("content"), 0600); err != nil {
					t.Fatal(err)
				}
				if w, m := do("DELETE", del, ""); w.Code != 409 || m["code"] != "subvolume_not_empty" {
					t.Fatalf("unconfirmed: %d %v", w.Code, m)
				}
				del += "&delete_all_data=true"
			}
			w, m := do("GET", "/api/storage/subvolume/delete-preview?path="+path, "")
			if w.Code != 200 || m["non_empty"] != data || m["snapshots"] != true || data && (m["files"] != float64(1) || m["bytes"] != float64(7)) {
				t.Fatalf("preview: %d %v", w.Code, m)
			}
			if data {
				del += "&identity=" + m["identity"].(string)
			}
			if w, m := do("DELETE", del, ""); w.Code != 204 {
				t.Fatalf("delete: %d %v", w.Code, m)
			}
			calls := h.fake.CallsMatching("bcachefs", "subvolume", "delete")
			if len(calls) != 1 || calls[0].Args[2] != path {
				t.Fatalf("delete commands: %+v", calls)
			}
			ls, err := j.List(t.Context(), jobs.ListOptions{Limit: 10})
			if err != nil || len(ls.Jobs) != 1 || ls.Jobs[0].State != jobs.StateCompleted || ls.Jobs[0].Action != JobActionSubvolumeDelete || ls.Jobs[0].CanRetry {
				t.Fatalf("jobs: %+v, %v", ls, err)
			}
		})
	}
}

func TestSubvolumeDeleteRefusals(t *testing.T) {
	for _, tc := range []struct{ name, tree, reason string }{
		{"nested", `[{"path":"data","subvolid":2,"children":[{"path":"sub/child","subvolid":4}]}]`, "sub/child"},
		{"failed listing", "", "list subvolumes"},
		{"malformed listing", "{", "read subvolumes"},
		{"snapshot", `[{"path":"data","subvolid":2,"snapshot_parent":"/other"}]`, "no such subvolume"},
		{"mismatched id", `[{"path":"data","subvolid":3}]`, "no such subvolume"},
		{"unknown", deleteTree, "no such subvolume"},
		{"root", deleteTree, "no such subvolume"},
		{"system", deleteTree, "snapshot directory"},
		{"appdata", deleteTree, "app data"},
		{"configured", deleteTree, "app data"},
		{"mount", deleteTree, "unmount"},
		{"mount read", deleteTree, "mountinfo"},
		{"link", deleteTree, "regular files"},
		{"stack", deleteTree, "stack editor"},
		{"backup", deleteTree, "backup daily"},
		{"replaced", deleteTree, "changed"},
		{"not recorded", deleteTree, "no such subvolume"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, path, _ := deleteHarness(t, tc.tree)
			mp := filepath.Dir(path)
			var err error
			switch tc.name {
			case "unknown":
				path += "/ordinary"
				err = os.Mkdir(path, 0755)
			case "root":
				path = mp
			case "system":
				path = mp + "/.snapshots/x"
			case "appdata":
				path = mp + "/appdata/stacks/test"
			case "configured":
				err = h.svc.meta.SetMeta(t.Context(), appDataKey, `{"pool_uuid":"`+poolUUID+`","folder":"data"}`)
			case "mount":
				err = os.WriteFile(h.svc.mountinfo, []byte("10 1 8:1 / "+mp+" rw - bcachefs /dev/sda rw\n11 10 8:1 / "+path+"/other\\040files rw - ext4 /dev/sdb rw\n"), 0600)
			case "mount read":
				err = os.Remove(h.svc.mountinfo)
			case "link":
				err = os.Symlink(mp, path+"/link")
			case "stack":
				h.svc.stackCheck = func(context.Context, string) error { return errors.New("stack editor") }
			case "backup":
				h.svc.backupCheck = func(context.Context, string) error { return errors.New("backup daily") }
			case "replaced":
				path += "&identity=old"
			case "not recorded":
				_, err = h.cfg.DeletePool(t.Context(), poolUUID)
			}
			if err != nil {
				t.Fatal(err)
			}
			do := serveAPI(t, h)
			w, m := do("DELETE", "/api/storage/subvolume?delete_all_data=true&path="+path, "")
			if w.Code != 409 && w.Code != 404 || !strings.Contains(fmt.Sprint(m["detail"]), tc.reason) {
				t.Fatalf("refusal: %d %v", w.Code, m)
			}
			if len(h.fake.CallsMatching("bcachefs", "subvolume", "delete")) != 0 {
				t.Fatal("ran delete")
			}
		})
	}
}

func TestSubvolumeDeleteRechecksDuringJob(t *testing.T) {
	h, path, _ := deleteHarness(t, deleteTree)
	var checks atomic.Int32
	h.svc.backupCheck = func(context.Context, string) error {
		if checks.Add(1) > 1 {
			return errors.New("restore started")
		}
		return nil
	}
	err := h.svc.DeleteSubvolume(t.Context(), path, "", false)
	if err == nil || !strings.Contains(err.Error(), "restore started") || len(h.fake.CallsMatching("bcachefs", "subvolume", "delete")) != 0 {
		t.Fatalf("delete: %v", err)
	}
}

func TestSubvolumeDeleteNewDataRequiresConsent(t *testing.T) {
	h, path, _ := deleteHarness(t, deleteTree)
	var checks atomic.Int32
	h.svc.stackCheck = func(context.Context, string) error {
		if checks.Add(1) == 2 {
			return os.Mkdir(path+"/arrived", 0755)
		}
		return nil
	}
	err := h.svc.DeleteSubvolume(t.Context(), path, "", false)
	if !errors.Is(err, ErrSubvolumeNotEmpty) || len(h.fake.CallsMatching("bcachefs", "subvolume", "delete")) != 0 {
		t.Fatalf("delete: %v", err)
	}
	preview, err := h.svc.previewDelete(t.Context(), path)
	if err != nil || !preview.NonEmpty || preview.Files != 0 || preview.Bytes != 0 {
		t.Fatalf("directory-only preview: %+v, %v", preview, err)
	}
}

func TestSubvolumeDeleteAlias(t *testing.T) {
	mp := t.TempDir()
	if err := os.Mkdir(mp+"/data", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mp+"/data", mp+"/alias"); err != nil {
		t.Fatal(err)
	}
	if used, err := OverlapsSubvolume(mp+"/data", mp+"/alias/future"); err != nil || !used {
		t.Fatalf("alias: %v, %v", used, err)
	}
}

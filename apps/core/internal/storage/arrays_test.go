package storage

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/config"
)

// tankWorld is a world whose sde and sdf hold a bcachefs "tank" that no
// array records. super is what show-super prints for it.
func tankWorld(t *testing.T, super string) *world {
	t.Helper()
	w := newWorld(t, false, false)
	for _, n := range []string{"sde", "sdf"} {
		d := w.disk(n)
		d.fstype, d.label, d.uuid = "bcachefs", "tank", "7a7a7a7a-0000-0000-0000-000000000001"
	}
	w.fake.On("bcachefs", "show-super").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if d := w.disk(strings.TrimPrefix(c.Args[1], "/dev/")); d == nil || d.fstype != "bcachefs" {
			return cmdrunner.Result{ExitCode: 1}, errors.New("not a bcachefs superblock")
		}
		return cmdrunner.Result{Stdout: super}, nil
	})
	w.fake.On("mount").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.disk("sde").mount = c.Args[len(c.Args)-1]
		return cmdrunner.Result{}, nil
	})
	return w
}

const tankSuper = "External UUID:  7a7a7a7a-0000-0000-0000-000000000001\nLabel:  tank\n" +
	"Sections:  replicas_v0,disk_groups,members_v2\n" +
	"  metadata_replicas:  2\n  data_replicas:  2\n  compression:  zstd\n  foreground_target:  none\n" +
	"Device 0:  /dev/sde  M\n  Label:  hdd.hdd1\n  State:  rw\n  Last device name:  sde\n" +
	"Device 1:  /dev/sdf  M\n  Label:  ssd.ssd1\n  State:  rw\n  Last device name:  sdf\n"

func TestFoundAndImport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const uuid = "7a7a7a7a-0000-0000-0000-000000000001"
	w := tankWorld(t, tankSuper)
	if _, err := w.cfg.UpsertPool(ctx, config.Pool{UUID: "other", Mountpoint: "/pool", Role: RolePool}); err != nil {
		t.Fatal(err)
	}

	st, err := w.svc.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Pools) != 0 || len(st.Found) != 1 {
		t.Fatalf("pools %+v, found %+v", st.Pools, st.Found)
	}
	f := st.Found[0]
	if f.Uuid != uuid || f.FsLabel != "tank" || len(f.Disks) != 2 || len(f.Missing) != 0 || f.Encrypted ||
		f.DataReplicas != 2 || f.Compression != "zstd" || f.Size != 8000 || f.State != Unmounted {
		t.Fatalf("found = %+v", f)
	}
	// Its disks can also be erased for a new array: they are spare.
	var spare []string
	for _, d := range st.Unassigned {
		spare = append(spare, d.Name+" "+d.Contents)
	}
	if !slices.Contains(spare, `sde bcachefs "tank"`) {
		t.Fatalf("spare = %q", spare)
	}

	for _, c := range []struct {
		name string
		in   ImportRequest
		want error
	}{
		{"no role", ImportRequest{Uuid: uuid}, ErrRole},
		{"a stranger", ImportRequest{Uuid: "nope", Role: RolePool}, ErrUnknownPool},
		{"an array already", ImportRequest{Uuid: "other", Role: RolePool}, ErrRecorded},
	} {
		if _, err := w.svc.Import(ctx, c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}

	p, err := w.svc.Import(ctx, ImportRequest{Uuid: uuid, Role: RolePool})
	if err != nil {
		t.Fatal(err)
	}
	if p.MountPath != "/pool2" || p.Label != "Pool 2" || p.Role != RolePool || p.FsLabel != "tank" || p.Mountdir != "/pool2" {
		t.Fatalf("imported = %+v", p)
	}
	if got := w.commands("mount"); !reflect.DeepEqual(got, []string{"mount -t bcachefs UUID=" + uuid + " /pool2"}) {
		t.Fatalf("mount = %v", got)
	}
	// Its own settings stay: nothing was formatted, wiped or set.
	for _, cmd := range [][]string{{"bcachefs", "format"}, {"bcachefs", "set-fs-option"}, {"wipefs"}} {
		if got := w.commands(cmd...); len(got) != 0 {
			t.Fatalf("an import ran %v", got)
		}
	}
	if sp, ok := w.cfg.Current().Pool(uuid); !ok || sp.Mountpoint != "/pool2" || !sp.AutoMount || sp.Label != "Pool 2" {
		t.Fatalf("stored = %+v", sp)
	}
}

func TestImportRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const uuid = "7a7a7a7a-0000-0000-0000-000000000001"
	t.Run("a member missing", func(t *testing.T) {
		w := tankWorld(t, tankSuper+"Device 2:  (unknown device)\n  Label:  hdd.hdd2\n  State:  rw\n  Last device name:  sdq\n")
		st, _ := w.svc.Status(ctx)
		if len(st.Found) != 1 || !reflect.DeepEqual(st.Found[0].Missing, []string{"sdq"}) {
			t.Fatalf("found = %+v", st.Found)
		}
		if _, err := w.svc.Import(ctx, ImportRequest{Uuid: uuid, Role: RoleCache}); !errors.Is(err, ErrMemberMissing) || !strings.Contains(err.Error(), "sdq") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("encrypted", func(t *testing.T) {
		w := tankWorld(t, strings.Replace(tankSuper, "members_v2", "members_v2,crypt", 1))
		if _, err := w.svc.Import(ctx, ImportRequest{Uuid: uuid, Role: RolePool}); !errors.Is(err, ErrEncrypted) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no mount point left", func(t *testing.T) {
		w := tankWorld(t, tankSuper)
		w.svc.isDir = func(string) bool { return false }
		if _, err := w.svc.Import(ctx, ImportRequest{Uuid: uuid, Role: RolePool}); !errors.Is(err, ErrNoMountPoint) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a disk and one of its partitions", func(t *testing.T) {
		w := newWorld(t, false, false)
		w.fake.On("lsblk").Reply(`{"blockdevices":[{"name":"sdz","path":"/dev/sdz","size":4000000000000,"type":"disk","rota":true,"ro":false,"mountpoints":[null],"children":[
			{"name":"sdz1","path":"/dev/sdz1","size":4000000000000,"type":"part","parttype":"0fc63daf-8483-4772-8e79-3d69d8477de4","mountpoints":[null]}]}]}`)
		_, err := w.svc.CreatePool(ctx, PoolCreateRequest{Role: RoleCache, Disks: []string{"/dev/sdz", "/dev/sdz1"}, Confirm: "Cache"})
		if !errors.Is(err, ErrDiskNotEligible) {
			t.Fatalf("err = %v", err)
		}
	})
}

type rewrite struct{ from, to string }

type rewriter struct{ got []rewrite }

func (r *rewriter) RewritePaths(_ context.Context, from, to string) error {
	r.got = append(r.got, rewrite{from, to})
	return nil
}

func TestMoveLegacy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.fake.On("lsblk").Reply(lsblk(false))
	h.fake.On("chattr").Reply("")
	h.fake.On("mount").Reply("")
	if _, err := h.cfg.UpsertPool(ctx, config.Pool{UUID: poolUUID, Mountpoint: "/pool", Legacy: "/var/mnt/tank", Role: RolePool, Label: "tank", AutoMount: true}); err != nil {
		t.Fatal(err)
	}
	h.svc.sizes["/var/mnt/tank/media"] = folderSize{Bytes: 7}
	var removed, links []string
	h.svc.rmdir = func(p string) error { removed = append(removed, p); return nil }
	h.svc.symlink = func(target, at string) error { links = append(links, at+" -> "+target); return nil }
	r := &rewriter{}
	h.svc.UseRewriters(r)

	// An image without /pool: the array stays where it was.
	h.svc.isDir = func(string) bool { return false }
	h.svc.moveLegacy(ctx)
	if sp := h.pool(t); sp.Legacy != "/var/mnt/tank" || len(r.got) != 0 {
		t.Fatalf("moved on an old image: %+v %v", sp, r.got)
	}

	h.svc.isDir = IsArrayPath
	h.svc.AutoMount(ctx)
	if sp := h.pool(t); sp.Legacy != "" || sp.Mountpoint != "/pool" || sp.Label != "tank" || !sp.AutoMount {
		t.Fatalf("after the move: %+v", sp)
	}
	if !reflect.DeepEqual(r.got, []rewrite{{"/var/mnt/tank", "/pool"}}) {
		t.Fatalf("rewrites = %v", r.got)
	}
	if !reflect.DeepEqual(removed, []string{"/var/mnt/tank"}) || !reflect.DeepEqual(links, []string{"/var/mnt/tank -> /pool"}) {
		t.Fatalf("removed %v, links %v", removed, links)
	}
	if _, ok := h.svc.sizes["/pool/media"]; !ok {
		t.Fatalf("sizes = %v", h.svc.sizes)
	}
	if got := h.fake.CallsMatching("mount"); len(got) != 1 || got[0].Args[len(got[0].Args)-1] != "/pool" {
		t.Fatalf("mounted with %v", got)
	}
}

func TestMoveLegacyLeavesAMountedOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.fake.On("lsblk").Reply(lsblk(true)) // mounted at /var/mnt/pool
	if _, err := h.cfg.UpsertPool(ctx, config.Pool{UUID: poolUUID, Mountpoint: "/pool", Legacy: "/var/mnt/pool", Role: RolePool}); err != nil {
		t.Fatal(err)
	}
	r := &rewriter{}
	h.svc.UseRewriters(r)
	h.svc.moveLegacy(ctx)
	if sp := h.pool(t); sp.Legacy != "/var/mnt/pool" || len(r.got) != 0 {
		t.Fatalf("a mounted array moved: %+v %v", sp, r.got)
	}
}

// A restore relabels an array this server records, imports the old
// server's file system with its role and label, and reports an array that is
// not here.
func TestRestoreArrays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const uuid = "7a7a7a7a-0000-0000-0000-000000000001"
	w := tankWorld(t, tankSuper)
	if _, err := w.cfg.UpsertPool(ctx, config.Pool{UUID: "other", Mountpoint: "/pool", Role: RolePool, Label: "Pool"}); err != nil {
		t.Fatal(err)
	}
	got := w.svc.RestoreArrays(ctx, []RestoredArray{
		{UUID: "other", Role: RoleCache, Label: "Fast"},
		{UUID: uuid, Role: RolePool, Label: "Media"},
		{UUID: "gone", Role: RolePool, Label: "Old"},
	})
	want := []string{ArrayRelabelled, ArrayImported, ArrayNotFound}
	for i, r := range got {
		if r.Outcome != want[i] || r.Error != "" {
			t.Fatalf("result %d = %+v, want %s", i, r, want[i])
		}
	}
	if sp, _ := w.cfg.Current().Pool("other"); sp.Label != "Fast" || sp.Role != RolePool || sp.Mountpoint != "/pool" {
		t.Fatalf("relabelled array = %+v", sp)
	}
	if sp, ok := w.cfg.Current().Pool(uuid); !ok || sp.Label != "Media" || sp.Role != RolePool || sp.Mountpoint != "/pool2" {
		t.Fatalf("imported array = %+v", sp)
	}
}

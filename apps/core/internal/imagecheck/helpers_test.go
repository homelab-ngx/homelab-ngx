//go:build imagecheck

package imagecheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"homelab-ngx.com/core/internal/imagecheck/fixture"
	"homelab-ngx.com/core/internal/imagecheck/guest"
	"homelab-ngx.com/core/internal/installer"
	"homelab-ngx.com/core/internal/nixbuild"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/sysupdates"
)

// JSON, read loosely: what an older release answers need not have the
// fields HEAD's types have, and a field that is absent must not read as a
// zero.

func parse(b []byte) any {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil
	}
	return v
}

// at is the value at a path of keys and indexes ("disks.0.name"); nil when
// any part is absent.
func at(v any, path string) any {
	if path == "" {
		return v
	}
	for _, k := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(x) {
				return nil
			}
			v = x[i]
		default:
			return nil
		}
	}
	return v
}

// str is a value as jq -r prints it.
func str(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// s is the string at path, "" when absent.
func sAt(v any, path string) string {
	x := at(v, path)
	if x == nil {
		return ""
	}
	return str(x)
}

func bAt(v any, path string) bool { b, _ := at(v, path).(bool); return b }
func nAt(v any, path string) float64 {
	n, _ := at(v, path).(float64)
	return n
}

func hasKey(v any, key string) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	_, ok = m[key]
	return ok
}

func list(v any, path string) []any { l, _ := at(v, path).([]any); return l }

// find is the first element of the list at path whose key is val.
func find(v any, path, key, val string) any {
	for _, e := range list(v, path) {
		if sAt(e, key) == val {
			return e
		}
	}
	return nil
}

func compact(v any) string { b, _ := json.Marshal(v); return string(b) }

// pick is v with only the keys named, for a failure's message.
func pick(v any, keys ...string) string {
	m := map[string]any{}
	for _, k := range keys {
		m[k] = at(v, k)
	}
	return compact(m)
}

// grep says whether the pattern is in s.
func grep(pattern, s string) bool { return regexp.MustCompile(pattern).MatchString(s) }

func lines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func oneLine(s string) string { return strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", ";") }

// The steps' helpers.

// booted: the machine runs version (from here on s.running, which has asks
// about), its boot check passed, on its verity root.
func (s *S) booted(version string) {
	s.t.Helper()
	got, err := s.g.Out(bg(), `. /etc/os-release && echo "$IMAGE_VERSION"`)
	if err != nil {
		s.die("could not read the booted version: %v", err)
	}
	if got != version {
		s.die("booted %s, not %s", got, version)
	}
	s.running = version
	// The boot check waits for the daemon (up to two minutes) before it
	// passes.
	if !s.until(240*time.Second, func() bool { return s.test("systemctl is-active -q boot-complete.target") }) {
		s.die("boot-complete.target not reached")
	}
	if !s.test("findmnt -no SOURCE / | grep -q /dev/mapper/root") {
		s.die("/ is not on the verity device")
	}
}

// nofailed: no unit has failed; else which, and what each last said.
func (s *S) nofailed(where string) {
	s.t.Helper()
	r, err := s.g.Run(bg(), "systemctl --failed --no-legend --plain", nil)
	if err != nil || r.Code != 0 {
		s.die("could not list the failed units%s", where)
	}
	if strings.TrimSpace(r.Stdout) == "" {
		return
	}
	s.note("%s", strings.TrimSpace(r.Stdout))
	more := s.out(`systemctl --failed --no-legend --plain | while read -r u _; do echo "== $u"; journalctl -b -u "$u" --no-pager -n 15 -o cat; done`)
	for _, l := range lines(more) {
		s.note("  %s", l)
	}
	s.die("failed units%s", where)
}

// consoleUsers: who is logged in on a console and on which (a login
// session, not SSH), a line each: "root ttyS0" on the serial port; the
// screen's is tty1, or a pty under kmscon.
func (s *S) consoleUsers() (string, error) {
	return s.g.Out(bg(), `for s in $(loginctl list-sessions --no-legend | awk '{print $1}'); do
  [ "$(loginctl show-session "$s" -p Service --value)" = login ] &&
    echo "$(loginctl show-session "$s" -p Name --value) $(loginctl show-session "$s" -p TTY --value)"; done; true`)
}

// installedLogin: an installed host logs root in on its screen and serial
// port, as the stick does, and nothing else lets root in without a key: its
// password matches nothing and sshd takes public keys only. A release from
// before that asks for a login on the console, so nobody is logged in there.
func (s *S) installedLogin(when string) {
	s.t.Helper()
	if !s.has("a console that logs root in on an installed host", s.probe("! grep -q /var/lib/homelab/installer /usr/lib/homelab/console-login")) {
		users, err := s.consoleUsers()
		if err != nil {
			s.die("could not list the logins on the consoles")
		}
		if users != "" {
			s.die("the installed host logs someone in on a console%s: %s", when, oneLine(users))
		}
		return
	}
	s.autologin()
	if pw := s.out("getent shadow root | cut -d: -f2"); pw != "*" {
		s.die("root has a password field of %q, not *", pw)
	}
	// sshd -T prints each setting once; OpenSSH 10 in CamelCase.
	cfg := s.out("sshd -T")
	for _, want := range []string{"AuthenticationMethods publickey", "PasswordAuthentication no", "KbdInteractiveAuthentication no", "PermitRootLogin (prohibit|without)-password"} {
		if !grep(`(?mi)^`+want+`$`, cfg) {
			s.die("sshd does not have %q", want)
		}
	}
}

// autologin: root is logged in on the screen and on the serial port.
func (s *S) autologin() {
	s.t.Helper()
	both := func() bool {
		users, err := s.consoleUsers()
		if err != nil {
			return false
		}
		serial, screen := false, false
		for _, l := range lines(users) {
			f := strings.Fields(l)
			if len(f) == 2 && f[0] == "root" {
				if f[1] == "ttyS0" {
					serial = true
				} else {
					screen = true
				}
			}
		}
		return serial && screen
	}
	if !s.until(60*time.Second, both) {
		users, _ := s.consoleUsers()
		s.die("root is not logged in on both the screen and the serial port: %s", oneLine(users))
	}
}

// overhttp: the dashboard's page answers on the host's port 80.
func (s *S) overhttp() {
	s.t.Helper()
	c := &http.Client{Timeout: 30 * time.Second}
	r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/", s.m.Config.HTTPPort))
	if err != nil {
		s.die("the dashboard does not answer over HTTP: %v", err)
	}
	defer r.Body.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(r.Body)
	if r.StatusCode != 200 || !strings.Contains(b.String(), "<html") {
		s.die("the dashboard does not answer over HTTP: HTTP %d", r.StatusCode)
	}
}

// installerState: the installer's state, once its API answers.
func (s *S) installerState() (installer.InstallerState, any) {
	s.t.Helper()
	ok := s.until(120*time.Second, func() bool {
		r, err := s.try(http.MethodGet, "installer", nil)
		return err == nil && r.Status == 200
	})
	if !ok {
		s.die("the installer does not answer")
	}
	b := s.get("installer")
	var st installer.InstallerState
	if err := json.Unmarshal(b, &st); err != nil {
		s.die("the installer's state: %v", err)
	}
	return st, parse(b)
}

func diskNamed(st installer.InstallerState, name string) *installer.InstallDisk {
	for i := range st.Disks {
		if st.Disks[i].Name == name {
			return &st.Disks[i]
		}
	}
	return nil
}

// stickName: the installer medium's kernel name in the machine (vda as a
// virtio disk, sda as a USB stick), found by its disk UUID.
func (s *S) stickName() string {
	for _, l := range lines(s.out("lsblk -dno NAME,PTUUID")) {
		f := strings.Fields(l)
		if len(f) == 2 && strings.EqualFold(f[1], s.st.Medium) {
			return f[0]
		}
	}
	return ""
}

// runsFrom: the running system is all disk's: its /var, its /nix (a folder
// of /var) and both halves of its verity root (data and hash), started by
// the boot loader on loader (disk when ""). Disks by kernel name. The
// initrd's two services never fail a boot; what they could not do is in the
// kernel log, and nothing may be.
func (s *S) runsFrom(disk, loader string) {
	s.t.Helper()
	if loader == "" {
		loader = disk
	}
	want := fmt.Sprintf("loader=%s var=%s nix=%s root=%s %s", loader, disk, disk, disk, disk)
	if got := s.out(`dmesg | grep -E "homelab-(loader-disk|machine-id):"; true`); got != "" {
		s.die("the initrd could not do its part: %s", got)
	}
	r, err := s.g.Run(bg(), "bash -s", strings.NewReader(runsFromScript))
	if err != nil || r.Code != 0 {
		s.die("could not tell which disk the system runs from: %v %s", err, strings.TrimSpace(r.Stderr))
	}
	if got := strings.TrimSpace(r.Stdout); got != want {
		s.die("the system does not run from one disk: %s (expected %s)", got, want)
	}
}

const runsFromScript = `set -eu
disk() { lsblk -ndo PKNAME "$1"; }
uuid=$(tail -c +5 /sys/firmware/efi/efivars/LoaderDevicePartUUID-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f | tr -d '\000' | tr A-F a-f)
# Every partition with the loader's UUID: more than one disk shows here.
loader=$(lsblk -lno PKNAME,PARTUUID | awk -v u="$uuid" '$2 == u { print $1 }' | tr '\n' ' ')
dm=$(basename "$(readlink -f /dev/mapper/root)")
root=$(for s in /sys/block/"$dm"/slaves/*; do disk "/dev/${s##*/}"; done | tr '\n' ' ')
var=$(disk "$(findmnt -no SOURCE -M /var | tail -1)")
nix=$(disk "$(findmnt -no SOURCE -M /nix | tail -1 | sed 's/\[.*//')")
echo "loader=${loader% } var=$var nix=$nix root=${root% }"
`

var machineID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ownID: the installed host's machine ID (in s.id) is the one kept on its
// /var, not the firmware's UUID, and no other install's of this run.
func (s *S) ownID() {
	s.t.Helper()
	id := s.out("cat /etc/machine-id")
	if !machineID.MatchString(id) {
		s.die("the machine ID is not one: %s", id)
	}
	if v := s.out("cat /var/lib/homelab/machine-id"); v != id {
		s.die("the machine ID %s is not the one on /var", id)
	}
	if src := s.out("findmnt -no SOURCE /etc/machine-id"); !grep(`\[/lib/homelab/machine-id\]$`, src) {
		s.die("/etc/machine-id is not /var's file bound over it: %s", src)
	}
	if id == strings.ReplaceAll(s.r.FWUUID, "-", "") {
		s.die("the machine ID is the firmware's UUID")
	}
	if !s.r.addID(id) {
		s.die("another install has the machine ID %s too", id)
	}
	s.id = id
}

// spare: the disks a pool can be made from, as "path:contents" words.
func (s *S) spare() string {
	var w []string
	for _, d := range list(s.getJ("storage"), "unassigned") {
		w = append(w, sAt(d, "path")+":"+sAt(d, "contents"))
	}
	return strings.Join(w, " ")
}

// arrays: the version that runs has arrays, with a role and a mount path
// fixed by it (/pool, /pool2 … /cache …), and imports a bcachefs it finds.
func (s *S) arrays() bool {
	return s.has("arrays with a role and a mount path", s.apiHas("storage", func(v any) bool { return hasKey(v, "found") }))
}

func (s *S) pool(uuid string) any { return find(s.getJ("storage"), "pools", "uuid", uuid) }

// poolLifecycle: a second pool on vde, vdf and vdg, made, grown, shrunk and
// deleted through the daemon. It runs once, on the first version that can:
// a release from before the daemon made pools lists no contents for a disk.
func (s *S) poolLifecycle() {
	s.t.Helper()
	if s.st.Lifecycle {
		return
	}
	if !s.has("pools made, changed and deleted by the daemon", s.apiHas("storage", func(v any) bool {
		u := list(v, "unassigned")
		return len(u) > 0 && hasKey(u[0], "contents")
	})) {
		return
	}
	if sp := s.spare(); sp != "/dev/vde: /dev/vdf: /dev/vdg:" {
		s.die("the spare disks are not vde, vdf and vdg, blank: %s", sp)
	}
	// Arrays mount at a path fixed by role and number; before them, a pool
	// mounted under /var/mnt by its name.
	arr := s.arrays()
	scratch, mainKey := "/var/mnt/scratch", "name"
	if arr {
		scratch, mainKey = "/pool2", "label"
	}
	create := func(disks string, copies int) string {
		if arr {
			return fmt.Sprintf(`{"role":"pool","label":"scratch","disks":%s,"copies":%d}`, disks, copies)
		}
		return fmt.Sprintf(`{"name":"scratch","disks":%s,"copies":%d}`, disks, copies)
	}
	if s.code("POST", "storage/pools", create(`["/dev/vde"]`, 2)) != 409 {
		s.die("two copies on one disk were not refused")
	}
	if s.code("POST", "storage/pools", create(`["/dev/vda"]`, 1)) != 409 {
		s.die("a pool on the system disk was not refused")
	}
	st := s.post("storage/pools", create(`["/dev/vde","/dev/vdf"]`, 2), "the pool was not made")
	uuid := sAt(st, "uuid")
	if got := fmt.Sprintf("%s %s %s %s %d", sAt(st, "state"), sAt(st, "mountdir"), sAt(st, "data_replicas"), sAt(st, "auto_mount"), len(list(st, "disks"))); got != "mounted "+scratch+" 2 true 2" {
		s.die("the new pool is not mounted at %s with 2 copies on 2 disks: %s", scratch, compact(st))
	}
	if !strings.Contains(s.out("findmnt -no FSTYPE "+scratch), "bcachefs") {
		s.die("%s is not mounted", scratch)
	}
	if arr && sAt(st, "label")+" "+sAt(st, "role")+" "+sAt(st, "mount_path") != "scratch pool "+scratch {
		s.die("the new pool's label, role and path: %s", compact(st))
	}

	// A disk with a file system on it is erased only with the pool's name.
	s.must("mkfs.ext4 -q -L Old /dev/vdg")
	if !s.until(30*time.Second, func() bool {
		return strings.Contains(" "+s.spare()+" ", ` /dev/vdg:ext4 "Old" `) || s.spare() == `/dev/vdg:ext4 "Old"`
	}) {
		s.die("vdg is not offered with its contents: %s", s.spare())
	}
	if s.code("POST", "storage/pools/"+uuid+"/disks", `{"disk":"/dev/vdg"}`) != 422 {
		s.die("a disk with contents was added without the pool's name")
	}
	if !strings.Contains(s.out("blkid -o value -s TYPE /dev/vdg"), "ext4") {
		s.die("the refused add touched vdg")
	}
	if s.code("POST", "storage/pools/"+uuid+"/disks", `{"disk":"/dev/vdg","confirm":"scratch"}`) != 204 {
		s.die("vdg was not added")
	}
	if n := len(list(s.pool(uuid), "disks")); n != 3 {
		s.die("the pool does not have 3 disks")
	}

	// Removing a disk moves its data to the others first.
	s.must("dd if=/dev/urandom of=" + scratch + "/file bs=1M count=300 status=none && sync")
	sum := s.must("sha256sum < " + scratch + "/file")
	if s.code("DELETE", "storage/pools/"+uuid+"/disks?disk=/dev/vde", nil) != 202 {
		s.die("the removal of vde did not start")
	}
	var op any
	if !s.until(300*time.Second, func() bool {
		r, err := s.try("GET", "storage", nil)
		if err != nil || r.Status != 200 {
			return false
		}
		op = at(find(parse(r.Body), "pools", "uuid", uuid), "operation")
		return at(op, "finished_at") != nil
	}) {
		s.die("the removal of vde did not end: %s", compact(op))
	}
	if sAt(op, "phase")+" "+sAt(op, "error") != "done " {
		s.die("the removal of vde did not end well: %s", compact(op))
	}
	var paths []string
	for _, d := range list(s.pool(uuid), "disks") {
		paths = append(paths, sAt(d, "path"))
	}
	if strings.Join(paths, " ") != "/dev/vdf /dev/vdg" {
		s.die("the pool's disks are not vdf and vdg after the removal")
	}
	if s.must("sha256sum < "+scratch+"/file") != sum {
		s.die("the file changed when vde left")
	}
	if sp := s.spare(); sp != "/dev/vde:" {
		s.die("the removed vde is not a blank spare disk: %s", sp)
	}
	if !s.test("! bcachefs show-super /dev/vde >/dev/null 2>&1") {
		s.die("the removed vde still has a superblock")
	}
	if s.code("DELETE", "storage/pools/"+uuid+"/disks?disk=/dev/vdf", nil) != 409 {
		s.die("a pool with two copies gave up its second disk")
	}

	// A pool a stack keeps a folder on is not deleted; this one is, by name.
	main := find(s.getJ("storage"), "pools", "mountdir", s.st.Pool)
	mainUUID, mainName := sAt(main, "uuid"), sAt(main, mainKey)
	if s.code("DELETE", "storage/pools/"+mainUUID+"?confirm="+mainName, nil) != 409 {
		s.die("the pool the stack uses was not refused")
	}
	if s.code("DELETE", "storage/pools/"+uuid+"?confirm="+mainName, nil) != 422 {
		s.die("a delete under another pool's name was not refused")
	}
	if s.code("DELETE", "storage/pools/"+uuid+"?confirm=scratch", nil) != 204 {
		s.die("the pool was not deleted")
	}
	if arr {
		// The image's empty mount point stays, and takes no writes.
		if !s.test("! findmnt " + scratch + " >/dev/null && test -d " + scratch + " && ! touch " + scratch + "/x 2>/dev/null") {
			s.die("%s is still mounted, or can be written to", scratch)
		}
	} else if !s.test("! findmnt /var/mnt/scratch >/dev/null && ! test -e /var/mnt/scratch") {
		s.die("/var/mnt/scratch is still there")
	}
	if sp := s.spare(); sp != "/dev/vde: /dev/vdf: /dev/vdg:" {
		s.die("the deleted pool's disks are not blank spare disks: %s", sp)
	}
	if !s.test("! bcachefs show-super /dev/vdf >/dev/null 2>&1") {
		s.die("a deleted pool's disk still has a superblock")
	}
	var dirs []string
	for _, p := range list(s.getJ("storage"), "pools") {
		dirs = append(dirs, sAt(p, "mountdir"))
	}
	if strings.Join(dirs, " ") != s.st.Pool {
		s.die("the pools left are not just %s", s.st.Pool)
	}
	if !strings.Contains(s.out("findmnt -no FSTYPE "+s.st.Pool), "bcachefs") {
		s.die("%s is not mounted any more", s.st.Pool)
	}
	s.st.Lifecycle = true
	s.ok("a pool made on vde and vdf, grown with vdg (erased by name), shrunk by vde with its file kept, and deleted; the stack's pool refused")
	if arr {
		s.cacheRole()
	}
}

// bcachefsLoop proves the image's bcachefs module and tools on loop devices,
// before any array: a format, a subvolume, a read-only snapshot that holds
// its data, the snapshot's delete, and a mount by UUID= as the daemon mounts.
// A release whose module does not load or work fails here.
func (s *S) bcachefsLoop() {
	s.t.Helper()
	const dir = "/var/tmp/bcachefs-loop"
	s.must("rm -rf " + dir + " && mkdir -p " + dir + "/mnt && truncate -s 1G " + dir + "/a.img")
	dev := s.must("losetup -f --show " + dir + "/a.img")
	defer func() {
		_, _ = s.g.Run(bg(), "umount -R "+dir+"/mnt 2>/dev/null; losetup -d "+dev+"; rm -rf "+dir, nil)
	}()
	s.must("bcachefs format -q " + dev + " >/dev/null")
	s.must("udevadm settle")
	uuid := s.must("blkid -s UUID -o value " + dev)
	if uuid == "" {
		s.die("blkid has no UUID for the bcachefs on %s", dev)
	}
	s.must("mount -t bcachefs UUID=" + uuid + " " + dir + "/mnt")
	if t := s.out("findmnt -no FSTYPE " + dir + "/mnt"); t != "bcachefs" {
		s.die("UUID=%s mounted as %q, not bcachefs", uuid, t)
	}
	m := dir + "/mnt"
	s.must("bcachefs subvolume create " + m + "/vol && echo kept > " + m + "/vol/file")
	s.must("bcachefs subvolume snapshot -r " + m + "/vol " + m + "/snap")
	s.must("echo changed > " + m + "/vol/file")
	if got := s.out("cat " + m + "/snap/file"); got != "kept" {
		s.die("the snapshot holds %q, not the data at the snapshot", got)
	}
	if s.test("touch " + m + "/snap/x 2>/dev/null") {
		s.die("the read-only snapshot takes writes")
	}
	s.must("bcachefs subvolume delete " + m + "/snap")
	if s.test("test -e " + m + "/snap") {
		s.die("the deleted snapshot is still there")
	}
	idmap := ""
	if s.has("bcachefs whiteouts owned through an idmapped mount", s.idmapWhiteout(m)) {
		idmap = "; an overlay through an idmapped mount leaves no file the mount cannot map"
	}
	s.ok("bcachefs %s on a loop device: formatted, mounted by UUID=, a read-only snapshot taken and deleted%s", s.out("cat /sys/module/bcachefs/version"), idmap)
}

// idmapWhiteout is a probe for has: an overlay whose upper and work dirs are
// reached through an idmapped mount of the bcachefs at m, as podman's are in
// a stack, leaves every file it makes owned by the mapped ids. A bcachefs
// that gives RENAME_WHITEOUT's whiteout the caller's unmapped ids leaves one
// in the work dir that nothing through the mount can remove (EOVERFLOW), and
// a stack's podman then fails on every command (image/base/mkosi.build.chroot).
func (s *S) idmapWhiteout(m string) func() (bool, error) {
	return func() (bool, error) {
		d := m + "/idmap"
		s.must("mkdir -p " + d + "/src/l " + d + "/src/u " + d + "/src/w " + d + "/mnt " + d + "/ovl && echo x > " + d + "/src/l/f && chown -R 5000:5000 " + d + "/src")
		s.must(`mount --bind -o X-mount.idmap="u:5000:0:1 g:5000:0:1" ` + d + "/src " + d + "/mnt")
		s.must("mount -t overlay overlay -o lowerdir=" + d + "/mnt/l,upperdir=" + d + "/mnt/u,workdir=" + d + "/mnt/w " + d + "/ovl")
		s.must("rm " + d + "/ovl/f && test -c " + d + "/src/u/f && umount " + d + "/ovl " + d + "/mnt")
		ok, err := s.g.Probe(bg(), `test -z "$(find `+d+`/src \( ! -uid 5000 -o ! -gid 5000 \))"`)
		s.must("rm -rf " + d)
		return ok, err
	}
}

// importPool imports the bcachefs step 5 formatted on vdb and vdc by hand,
// which no array records, as a Pool. It mounts at /pool by its UUID, keeps
// its own settings, and its folder takes no writes while it is unmounted.
func (s *S) importPool() string {
	s.t.Helper()
	uuid := s.must("blkid -o value -s UUID /dev/vdb")
	var f any
	if !s.until(30*time.Second, func() bool { f = find(s.getJ("storage"), "found", "uuid", uuid); return f != nil }) {
		s.die("the bcachefs on vdb and vdc is not found: %s", compact(at(s.getJ("storage"), "found")))
	}
	if got := fmt.Sprintf("%s %d %d %v", sAt(f, "state"), len(list(f, "disks")), int(nAt(f, "data_replicas")), at(f, "encrypted")); got != "unmounted 2 2 false" {
		s.die("the found bcachefs: %s", compact(f))
	}
	if c := s.call("POST", "storage/import", map[string]string{"uuid": uuid}); c.Status/100 != 4 {
		s.die("an import without a role answered %s", c)
	}
	p := s.post("storage/import", map[string]string{"uuid": uuid, "role": "pool", "label": "Main"}, "the import was refused")
	if got := fmt.Sprintf("%s %s %s %s %s %d", sAt(p, "label"), sAt(p, "role"), sAt(p, "mount_path"), sAt(p, "mountdir"), sAt(p, "state"), int(nAt(p, "data_replicas"))); got != "Main pool /pool /pool mounted 2" {
		s.die("the imported pool: %s", compact(p))
	}
	if !strings.Contains(s.out("findmnt -no FSTYPE /pool"), "bcachefs") {
		s.die("/pool is not mounted")
	}
	if c := s.call("POST", "storage/import", map[string]string{"uuid": uuid, "role": "pool"}).Problem(); c != "recorded" {
		s.die("a second import answered %q", c)
	}
	s.ask("POST", "storage/unmount", `{"mountpoint":"/pool"}`, "unmount refused")
	if !s.test("! findmnt /pool >/dev/null && ! touch /pool/x 2>/dev/null") {
		s.die("the unmounted /pool can be written to")
	}
	s.ask("POST", "storage/mount", map[string]string{"uuid": uuid}, "the mount by UUID was refused")
	if !strings.Contains(s.out("findmnt -no FSTYPE /pool"), "bcachefs") {
		s.die("/pool is not mounted again")
	}
	return "/pool"
}

// movedPool: the first boot of a version with arrays moved the pool a
// version before them mounted under /var/mnt to /pool, rewrote the stack's
// path to match, and left the old path as a link to the new one.
func (s *S) movedPool() {
	s.t.Helper()
	old := s.st.Pool
	p := find(s.getJ("storage"), "pools", "mount_path", "/pool")
	if got := fmt.Sprintf("%s %s %s", sAt(p, "role"), sAt(p, "mountdir"), sAt(p, "state")); got != "pool /pool mounted" {
		s.die("the pool from %s is not mounted at /pool: %s", old, compact(at(s.getJ("storage"), "pools")))
	}
	if got := s.out("readlink " + old); got != "/pool" {
		s.die("%s is not a link to /pool: %q", old, got)
	}
	if v := s.getJ("stacks/site"); !strings.Contains(compact(at(v, "variables")), `"/pool/site"`) {
		s.die("the stack's path did not move to /pool/site: %s", compact(at(v, "variables")))
	}
	s.st.Pool = "/pool"
	s.ok("the pool under %s moved to /pool, the stack's path with it, and %s is a link to it", old, old)
}

// cacheRole makes a Cache on vde: it takes the role's defaults (one copy,
// no targets) and the first Cache path, its label changes alone, and the
// folders stacks may not be given on it are refused.
func (s *S) cacheRole() {
	s.t.Helper()
	c := s.post("storage/pools", `{"role":"cache","disks":["/dev/vde"]}`, "the Cache was not made")
	uuid := sAt(c, "uuid")
	if got := fmt.Sprintf("%s %s %s %s %d %q", sAt(c, "label"), sAt(c, "role"), sAt(c, "mount_path"), sAt(c, "state"), int(nAt(c, "data_replicas")), sAt(c, "foreground_target")); got != `Cache cache /cache mounted 1 ""` {
		s.die("the new Cache: %s", compact(c))
	}
	if !strings.Contains(s.out("findmnt -no FSTYPE /cache"), "bcachefs") {
		s.die("/cache is not mounted")
	}
	s.ask("PATCH", "storage/pools/"+uuid, `{"label":"Fast"}`, "the rename was refused")
	if p := s.pool(uuid); sAt(p, "label")+" "+sAt(p, "mount_path")+" "+sAt(p, "mountdir") != "Fast /cache /cache" {
		s.die("the renamed Cache: %s", compact(p))
	}
	refused := []string{"/cache/appdata/site", "/cache/.snapshots/x"}
	if s.st.Part != "" {
		refused = append(refused, s.st.Part+"/site")
	}
	s.must("mkdir -p /cache/appdata/site /cache/.snapshots/x")
	for _, p := range refused {
		if c := s.code("PUT", "stacks/site/variables/SITE_DIR", map[string]string{"value": p}); c != 422 {
			s.die("a stack was given %s: %d", p, c)
		}
	}
	s.must("rm -rf /cache/appdata /cache/.snapshots")
	if c := s.code("DELETE", "storage/pools/"+uuid+"?confirm=Cache", nil); c != 422 {
		s.die("a delete under the old label answered %d", c)
	}
	s.ask("DELETE", "storage/pools/"+uuid+"?confirm=Fast", nil, "the Cache was not deleted")
	if sp := s.spare(); sp != "/dev/vde: /dev/vdf: /dev/vdg:" {
		s.die("the deleted Cache's disk is not a blank spare disk: %s", sp)
	}
	s.ok("a Cache on vde at /cache with one copy and no targets, renamed Fast, and deleted; app data, snapshots and partitions refused as a stack's folder")
}

// subvolumeProfiles checks per-disk fs usage, cache/reconcile stats, and
// per-subvolume placement/copy profiles on a mixed SSD+HDD pool. It runs
// once, on the first version whose storage status includes per-disk usage.
func (s *S) subvolumeProfiles() {
	s.t.Helper()
	if s.st.SubvolProfiles {
		return
	}
	if !s.has("subvolume profiles and disk usage stats", s.apiHas("storage", func(v any) bool {
		p := find(v, "pools", "mountdir", s.st.Pool)
		ds := list(p, "disks")
		return len(ds) > 0 && hasKey(ds[0], "usage")
	})) {
		return
	}

	// A. Main pool reports per-disk usage from `bcachefs fs usage`, and CLI status shows it.
	mainPool := find(s.getJ("storage"), "pools", "mountdir", s.st.Pool)
	for _, d := range list(mainPool, "disks") {
		if nAt(d, "usage.size_bytes") <= 0 || nAt(d, "usage.used_bytes") <= 0 {
			s.die("main pool disk %s missing usage breakdown: %s", sAt(d, "path"), compact(d))
		}
	}
	cliStatus := s.must("homelab storage status")
	if !strings.Contains(cliStatus, "USED") || !strings.Contains(cliStatus, "USE%") {
		s.die("homelab storage status lacks per-disk USED/USE%% columns:\n%s", cliStatus)
	}

	// B. Make a tiered pool (vde as SSD cache, vdf and vdg as HDD storage).
	s.must("echo 0 > /sys/block/vde/queue/rotational && echo 1 > /sys/block/vdf/queue/rotational && echo 1 > /sys/block/vdg/queue/rotational")
	defer func() {
		_, _ = s.g.Run(bg(), "echo 0 > /sys/block/vdf/queue/rotational && echo 0 > /sys/block/vdg/queue/rotational", nil)
	}()
	if ls := strings.TrimSpace(s.must("lsblk -dno NAME,ROTA /dev/vde /dev/vdf /dev/vdg | awk '{print $1\":\"$2}' | tr '\\n' ' '")); ls != "vde:0 vdf:1 vdg:1" {
		s.die("unexpected rotational flags on test disks: %q", ls)
	}
	body, dir := `{"name":"tiered","disks":["/dev/vde","/dev/vdf","/dev/vdg"],"copies":2}`, "/var/mnt/tiered"
	if s.arrays() {
		body, dir = `{"role":"pool","label":"tiered","disks":["/dev/vde","/dev/vdf","/dev/vdg"]}`, "/pool2"
	}
	tiered := s.post("storage/pools", body, "tiered pool was not made")
	uuid := sAt(tiered, "uuid")
	if got := fmt.Sprintf("%s %s %s %s %s %d %d",
		sAt(tiered, "foreground_target"), sAt(tiered, "promote_target"), sAt(tiered, "background_target"),
		sAt(tiered, "metadata_target"), sAt(tiered, "state"), int(nAt(tiered, "data_replicas")), int(nAt(tiered, "metadata_replicas"))); got != "ssd ssd hdd ssd mounted 2 2" {
		s.die("tiered pool targets/replicas unexpected: %q (%s)", got, compact(tiered))
	}
	s.must("dd if=/dev/urandom of=" + dir + "/warmup bs=1M count=32 status=none && sync")
	tieredAfterWrite := s.pool(uuid)
	for _, d := range list(tieredAfterWrite, "disks") {
		if nAt(d, "usage.used_bytes") <= 0 {
			s.die("tiered disk %s has 0 used_bytes after write: %s", sAt(d, "path"), compact(d))
		}
	}
	cachedBytes := int64(nAt(at(tieredAfterWrite, "usage"), "cached_bytes"))
	reconcileMeta := int64(nAt(at(tieredAfterWrite, "usage"), "reconcile_metadata_bytes"))

	// C. Create subvolumes and verify hot / cold / cached profiles and copies on real bcachefs.
	s.ask(http.MethodPost, "storage/subvolume", `{"path":"`+dir+`/hotvol"}`, "hotvol was not created")
	s.ask(http.MethodPost, "storage/subvolume", `{"path":"`+dir+`/coldvol"}`, "coldvol was not created")

	sub := func(path string) any { return find(s.getJ("storage"), "subvolumes", "path", path) }
	if p := sAt(sub(dir+"/hotvol"), "profile"); p != "cached" {
		s.die("initial hotvol profile = %q, want cached", p)
	}

	// Hot + 1 copy via API.
	if r := s.call(http.MethodPatch, "storage/subvolume", `{"path":"`+dir+`/hotvol","profile":"hot","copies":1}`); r.Status != http.StatusNoContent {
		s.die("PATCH hot+1x: %s", r)
	}
	hot := sub(dir + "/hotvol")
	if got := fmt.Sprintf("%s %d %s %s %s", sAt(hot, "profile"), int(nAt(hot, "data_replicas")), sAt(hot, "foreground_target"), sAt(hot, "background_target"), sAt(hot, "promote_target")); got != "hot 1 ssd ssd ssd" {
		s.die("hotvol after PATCH = %q (%s)", got, compact(hot))
	}
	s.must("dd if=/dev/urandom of=" + dir + "/hotvol/test bs=1M count=4 status=none && sync")
	hotSum := s.must("sha256sum < " + dir + "/hotvol/test")
	if got := s.must("sha256sum < " + dir + "/hotvol/test"); got != hotSum {
		s.die("hotvol file checksum mismatch")
	}

	// Cold via API (verifies real bcachefs `set-file-option --promote_target=none`).
	if r := s.call(http.MethodPatch, "storage/subvolume", `{"path":"`+dir+`/coldvol","profile":"cold"}`); r.Status != http.StatusNoContent {
		s.die("PATCH cold: %s", r)
	}
	cold := sub(dir + "/coldvol")
	if got := fmt.Sprintf("%s %s %s %s", sAt(cold, "profile"), sAt(cold, "foreground_target"), sAt(cold, "background_target"), sAt(cold, "promote_target")); got != "cold hdd hdd none" {
		s.die("coldvol after PATCH = %q (%s)", got, compact(cold))
	}
	rawColdOpt := s.must("bcachefs get-file-option " + dir + "/coldvol")
	if !strings.Contains(rawColdOpt, "promote_target") || !strings.Contains(rawColdOpt, "none") {
		s.die("unexpected bcachefs get-file-option output for coldvol:\n%s", rawColdOpt)
	}
	s.must("dd if=/dev/urandom of=" + dir + "/coldvol/test bs=1M count=4 status=none && sync")
	coldSum := s.must("sha256sum < " + dir + "/coldvol/test")
	if got := s.must("sha256sum < " + dir + "/coldvol/test"); got != coldSum {
		s.die("coldvol file checksum mismatch")
	}

	// Reset hotvol to Cached + pool default copies via CLI, confirming `-` clears overrides cleanly.
	s.must("homelab storage subvolume-profile --profile cached --copies 0 " + dir + "/hotvol")
	hotReset := sub(dir + "/hotvol")
	if sAt(hotReset, "profile") != "cached" || hasKey(hotReset, "data_replicas") {
		s.die("hotvol after CLI reset still has overrides: %s", compact(hotReset))
	}
	if rawHotOpt := strings.TrimSpace(s.out("bcachefs get-file-option " + dir + "/hotvol")); rawHotOpt != "" {
		s.die("bcachefs get-file-option not empty after CLI reset: %q", rawHotOpt)
	}

	// Error guards on untiered main pool and missing subvolume.
	if r := s.call(http.MethodPatch, "storage/subvolume", `{"path":"`+s.st.Pool+`/site","profile":"hot"}`); r.Status != http.StatusConflict || r.Problem() != "pool_not_tiered" {
		s.die("untiered profile expected 409 pool_not_tiered, got %s", r)
	}
	if r := s.call(http.MethodPatch, "storage/subvolume", `{"path":"`+s.st.Pool+`/site","copies":3}`); r.Status != http.StatusConflict || r.Problem() != "too_few_disks" {
		s.die("copies > disks expected 409 too_few_disks, got %s", r)
	}
	if r := s.call(http.MethodPatch, "storage/subvolume", `{"path":"`+dir+`/missing","profile":"hot"}`); r.Status != http.StatusNotFound || r.Problem() != "unknown_subvolume" {
		s.die("missing subvolume expected 404 unknown_subvolume, got %s", r)
	}

	// D. Clean up test subvolumes and pool so spare disks return blank.
	s.must("rm -f " + dir + "/warmup " + dir + "/hotvol/test " + dir + "/coldvol/test")
	if r := s.call(http.MethodDelete, "storage/subvolume?path="+dir+"/hotvol", nil); r.Status != http.StatusNoContent {
		s.die("delete hotvol: %s", r)
	}
	if r := s.call(http.MethodDelete, "storage/subvolume?path="+dir+"/coldvol", nil); r.Status != http.StatusNoContent {
		s.die("delete coldvol: %s", r)
	}
	if r := s.call(http.MethodDelete, "storage/pools/"+uuid+"?confirm=tiered", nil); r.Status != http.StatusNoContent {
		s.die("delete tiered pool: %s", r)
	}
	s.must("echo 0 > /sys/block/vdf/queue/rotational && echo 0 > /sys/block/vdg/queue/rotational")
	if sp := s.spare(); sp != "/dev/vde: /dev/vdf: /dev/vdg:" {
		s.die("spare disks after tiered cleanup = %q", sp)
	}

	s.st.SubvolProfiles = true
	s.ok("tiered subvolume profiles (hot/cold/cached, 1x/reset via API and CLI) and disk usage stats (cached=%d, reconcile_meta=%d)", cachedBytes, reconcileMeta)
}

// deploy is an operation's record, read loosely.
type deploy = sysupdates.CoreDeploy

// op starts an operation and waits for its result (the daemon may restart
// on the way): polled every 5 s, up to wait.
// hasStackBackupSources reports whether the daemon under test uses the
// stack-unit source model (and has dropped the rclone destination kind).
func (s *S) hasStackBackupSources() (bool, error) {
	r, err := s.try(http.MethodGet, "openapi.json", nil)
	if err != nil {
		return false, err
	}
	if r.Status == http.StatusNotFound {
		return false, nil
	}
	if r.Status/100 != 2 {
		return false, fmt.Errorf("GET /api/openapi.json: %s", r)
	}
	return at(parse(r.Body), "components.schemas.SourceInput.properties.skip_folders") != nil, nil
}

// backupLifecycle: on older releases (before rclone removal), previews, stops
// mid-file and completes a local rclone mirror; on the stack-unit model,
// verifies that rclone destinations are rejected and server_id is stable.
func (s *S) backupLifecycle() {
	s.t.Helper()
	if s.st.Backups {
		return
	}
	stackModel, err := s.hasStackBackupSources()
	if err != nil {
		s.die("probe backup source model: %v", err)
	}
	if stackModel {
		if c := s.call(http.MethodPost, "backup-destinations", map[string]any{
			"name": "old-rclone", "kind": "rclone",
		}).Status; c != http.StatusBadRequest && c != http.StatusUnprocessableEntity {
			s.die("rclone destination was not refused: HTTP %d", c)
		}
		v := s.getJ("version")
		if sAt(v, "server_id") == "" || sAt(v, "server_name") == "" {
			s.die("/version missing server_id or server_name: %s", compact(v))
		}
		s.st.Backups = true
		s.ok("rclone destination refused and /version reports server_id %s (%s)", sAt(v, "server_id"), sAt(v, "server_name"))
		return
	}
	const src, dst = "/var/bkcheck/src", "/var/bkcheck/dst"
	// Not under /tmp or /var/tmp: the runner's unit has its own.
	s.must("rm -rf /var/bkcheck && mkdir -p " + src + "/sub " + dst + "/data && " +
		"echo same > " + src + "/same.txt && cp -p " + src + "/same.txt " + dst + "/data/ && " +
		"echo new > " + src + "/sub/new.txt && echo changed-here > " + src + "/chg.txt && echo old > " + dst + "/data/chg.txt && " +
		"echo extra > " + dst + "/data/extra.txt")
	d := s.post("backup-destinations", map[string]any{"name": "check-disk", "kind": "rclone", "delete_removed": true,
		"rclone": map[string]any{"config": "[disk]\ntype = local\n", "path": dst}}, "the destination was not made")
	destID := int(nAt(d, "destination.id"))
	b := s.post("backups", map[string]any{"name": "check", "destination_ids": []int{destID},
		"sources": []any{map[string]any{"kind": "path", "path": src, "remote_path": "data"}}}, "the backup was not made")
	id := int(nAt(b, "id"))
	bk := fmt.Sprintf("backups/%d", id)
	clean := func() {
		s.ask(http.MethodDelete, bk, nil, "the backup was not deleted")
		s.ask(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", destID), nil, "the destination was not removed")
		s.must("rm -rf /var/bkcheck")
	}
	if !s.has("a backup that can be previewed and stopped", func() (bool, error) { return hasKey(b, "previewing"), nil }) {
		clean()
		return
	}
	unit := fmt.Sprintf("homelab-backup-%d.service", id)
	listing := func() string {
		return s.must("cd " + dst + " && find . -type f -printf '%p %s %T@\\n' | sort | sha256sum")
	}
	preview := func() any {
		s.ask(http.MethodPost, bk+"/preview", nil, "the preview did not start")
		var p any
		if !s.until(120*time.Second, func() bool {
			r, err := s.try(http.MethodGet, bk+"/preview", nil)
			if err != nil || r.Status != 200 {
				return false
			}
			p = parse(r.Body)
			return sAt(p, "result") != "running"
		}) {
			s.die("the preview did not end: %s", compact(p))
		}
		return p
	}
	counts := func(p any) string {
		it := find(p, "items", "kind", "folder")
		return fmt.Sprintf("%s new=%v changed=%v unchanged=%v extra=%v deletes=%v", sAt(p, "result"),
			nAt(it, "new"), nAt(it, "changed"), nAt(it, "unchanged"), nAt(it, "extra"), bAt(it, "deletes"))
	}

	// A preview says what a run would do and leaves the destination alone.
	before := listing()
	p := preview()
	if got := counts(p); got != "success new=1 changed=1 unchanged=1 extra=1 deletes=true" {
		s.die("the preview of a filled destination: %s: %s", got, compact(p))
	}
	if listing() != before {
		s.die("the preview changed the destination")
	}
	if n := len(list(s.getJ(bk+"/runs"), "")); n != 0 {
		s.die("the preview left %d runs in the backup's history", n)
	}

	// A run is stopped mid-file: it ends cancelled, its unit is gone, and no
	// part of the file shows at the destination.
	s.must("dd if=/dev/urandom of=" + src + "/big.bin bs=1M count=200 status=none")
	s.ask(http.MethodPatch, bk, map[string]any{"bwlimit": "2M"}, "the speed limit was refused")
	run := int(nAt(s.post(bk+"/run", nil, "the run did not start"), "run_id"))
	runPath := fmt.Sprintf("backup-runs/%d", run)
	if !s.until(60*time.Second, func() bool { return nAt(s.getJ(runPath), "progress.bytes_done") > 0 }) {
		s.die("the run never reported progress: %s", compact(s.getJ(runPath)))
	}
	if s.code(http.MethodGet, bk+"/preview", nil) != 404 {
		s.die("the backup still has its preview after a run started")
	}
	if c := s.code(http.MethodPost, bk+"/cancel", nil); c != 204 {
		s.die("the run was not stopped: HTTP %d", c)
	}
	r := s.getJ(runPath)
	if sAt(r, "result") != "cancelled" || sAt(find(r, "items", "kind", "folder"), "result") != "cancelled" {
		s.die("the stopped run is not cancelled: %s", compact(r))
	}
	if st := s.out("systemctl is-active " + unit); st == "active" || st == "deactivating" {
		s.die("%s is still %s after the stop", unit, st)
	}
	if got := s.out("ls -A " + dst + "/data | grep -c big.bin"); got != "0" {
		s.die("part of big.bin is at the destination after the stop: %s", s.out("ls -lA "+dst+"/data"))
	}
	if s.code(http.MethodPost, bk+"/cancel", nil) != 409 {
		s.die("stopping a backup that is not running was not refused")
	}

	// The run after it sends the rest, and a preview then finds nothing to do.
	s.ask(http.MethodPatch, bk, map[string]any{"bwlimit": ""}, "the speed limit was not lifted")
	run = int(nAt(s.post(bk+"/run", nil, "the second run did not start"), "run_id"))
	runPath = fmt.Sprintf("backup-runs/%d", run)
	if !s.until(180*time.Second, func() bool { return sAt(s.getJ(runPath), "result") != "running" }) {
		s.die("the second run did not end")
	}
	if r := s.getJ(runPath); sAt(r, "result") != "success" {
		s.die("the second run: %s", compact(r))
	}
	if s.out("cmp "+src+"/big.bin "+dst+"/data/big.bin && test ! -e "+dst+"/data/extra.txt && echo same") != "same" {
		s.die("the destination does not match the source after the run: %s", s.out("ls -lAR "+dst))
	}
	if got := counts(preview()); got != "success new=0 changed=0 unchanged=4 extra=0 deletes=true" {
		s.die("the preview after a run: %s", got)
	}
	clean()
	s.st.Backups = true
	s.ok("a backup previewed against a filled folder with nothing changed there, stopped mid-file with no partial file left, then run to the counts the preview gave")
}

func (s *S) hasBackupSnapshots() (bool, error) {
	r, err := s.try(http.MethodGet, "openapi.json", nil)
	if err != nil {
		return false, err
	}
	if r.Status == http.StatusNotFound {
		return false, nil
	}
	if r.Status/100 != 2 {
		return false, fmt.Errorf("GET /api/openapi.json: %s", r)
	}
	return at(parse(r.Body), "components.schemas.BackupRunDetail.properties.steps") != nil, nil
}

// backupSnapshotLifecycle checks snapshot-then-backup end to end on bcachefs:
// a PostgreSQL stack with a prepare unit whose PGDATA is a bcachefs subvolume,
// a parent subvolume with a nested subvolume (proving --one-file-system crosses
// bound bcachefs snapshot boundaries), and an ext4 folder read live. It checks
// the run's steps, snapshot cleanup after both a finished run and a stopped
// run, live paths in restic, and a manual restore of PostgreSQL from restic.
func (s *S) backupSnapshotLifecycle() {
	s.t.Helper()
	if s.st.BackupSnapshots {
		return
	}
	if !s.has("snapshot-then-backup", s.hasBackupSnapshots) {
		return
	}
	if stackModel, err := s.hasStackBackupSources(); err == nil && stackModel {
		// Covered by backupStackSnapshotLifecycle on the stack-unit model.
		s.st.BackupSnapshots = true
		return
	}
	pool := s.st.Pool
	if pool == "" {
		s.die("backupSnapshotLifecycle called with no mounted pool")
	}

	const (
		stackName  = "pgcheck"
		srcRepo    = "/var/lib/stack-src/pgcheck"
		resticRepo = "/var/bk-snap-repo"
		liveDir    = "/var/bk-snap-live"
		restoreDir = "/var/bk-snap-restore"
	)
	resticPass := "snap-check-pass"
	pgSubvol := pool + "/pgcheck"
	parentSubvol := pool + "/snap-parent"
	nestedSubvol := parentSubvol + "/sub/nested"

	s.must("rm -rf " + srcRepo + " " + resticRepo + " " + liveDir + " " + restoreDir +
		" && mkdir -p " + srcRepo + " " + resticRepo + " " + liveDir +
		" && echo live-ext4 > " + liveDir + "/live.txt")
	s.putData(srcRepo+"/homelab-stack.json", `{
  "version": "1.1",
  "name": "pgcheck",
  "description": "PostgreSQL snapshot backup check.",
  "nixpkgs": "nixos-unstable",
  "services": [{ "unit": "postgresql.service", "label": "PostgreSQL" }],
  "variables": [
    {
      "name": "PGDATA",
      "kind": "path",
      "required": true,
      "mount": "/var/lib/pgdata",
      "owner": "postgres",
      "group": "postgres",
      "description": "PostgreSQL data directory."
    }
  ],
  "backup": {
    "prepare": "pg-dump.service",
    "folders": [{ "label": "PostgreSQL", "variable": "PGDATA" }]
  },
  "health": { "units": ["postgresql.service"] }
}
`)
	s.putData(srcRepo+"/flake.nix", `{
  description = "pgcheck, a homelab stack";
  outputs = _: {
    nixosModules.default =
      { lib, pkgs, ... }:
      {
        users.users.postgres.isSystemUser = true;
        services.postgresql = {
          enable = true;
          package = pkgs.postgresql_16;
          dataDir = "/var/lib/pgdata";
          initialScript = pkgs.writeText "init.sql" ''
            CREATE TABLE IF NOT EXISTS items (id int primary key, val text);
            INSERT INTO items VALUES (1, 'before-snapshot') ON CONFLICT DO NOTHING;
          '';
        };
        systemd.services.postgresql.preStart = lib.mkBefore ''
          chmod 0700 /var/lib/pgdata
        '';
        systemd.services.pg-dump = {
          description = "Dump PostgreSQL";
          serviceConfig = {
            Type = "oneshot";
            User = "postgres";
          };
          script = ''
            ${pkgs.postgresql_16}/bin/pg_dumpall > /tmp/pg-dump.sql
          '';
        };
      };
  };
}
`)
	s.must("cd " + srcRepo + " && git init -q && git add -A && git -c user.name=check -c user.email=check@example.com commit -qm pgcheck")
	rev := s.must("git -C " + srcRepo + " rev-parse HEAD")

	var destID, bkID int
	var stackCreated, cleaned bool
	waitStackStopped := func(timeout time.Duration) bool {
		return s.until(timeout, func() bool {
			r, err := s.try(http.MethodGet, "stacks/"+stackName, nil)
			if err != nil {
				return false
			}
			if r.Status == http.StatusNotFound {
				return true
			}
			if r.Status != http.StatusOK {
				return false
			}
			v := parse(r.Body)
			return !bAt(v, "running") && (at(v, "operation") == nil || at(v, "operation.finished_at") != nil)
		})
	}
	cleanBestEffort := func() {
		if cleaned {
			return
		}
		if bkID != 0 {
			_, _ = s.try(http.MethodDelete, fmt.Sprintf("backups/%d", bkID), nil)
		}
		if destID != 0 {
			_, _ = s.try(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", destID), nil)
		}
		if stackCreated {
			_, _ = s.try(http.MethodPost, "stacks/"+stackName+"/stop", nil)
			_ = waitStackStopped(2 * time.Minute)
			_, _ = s.try(http.MethodDelete, "stacks/"+stackName, nil)
		}
		_ = s.test("test ! -e " + nestedSubvol + " || bcachefs subvolume delete " + nestedSubvol)
		_ = s.test("test ! -e " + parentSubvol + " || bcachefs subvolume delete " + parentSubvol)
		_ = s.test("test ! -e " + pgSubvol + " || bcachefs subvolume delete " + pgSubvol)
		_ = s.test("test ! -e " + pgSubvol + ".old || bcachefs subvolume delete " + pgSubvol + ".old")
		_ = s.test("rm -rf " + srcRepo + " " + resticRepo + " " + liveDir + " " + restoreDir)
	}
	defer cleanBestEffort()

	s.ask(http.MethodPost, "stacks", `{"name":"pgcheck","source":"git+file://`+srcRepo+`"}`, "pgcheck install refused")
	stackCreated = true
	s.ask(http.MethodPost, "stacks/pgcheck/variables/PGDATA/folder", map[string]string{"place": pool, "folder": "pgcheck"}, "pgcheck subvolume refused")
	s.ask(http.MethodPost, "stacks/pgcheck/approve", map[string]string{"rev": rev}, "pgcheck approve refused")
	s.ask(http.MethodPost, "stacks/pgcheck/start", nil, "pgcheck start refused")

	waitStackRunning := func(label string) {
		running := false
		for i := 0; i < 120 && !running; i++ {
			time.Sleep(5 * time.Second)
			r, err := s.try(http.MethodGet, "stacks/"+stackName, nil)
			if err != nil || r.Status != 200 {
				continue
			}
			v := parse(r.Body)
			if e := sAt(v, "operation.error"); e != "" {
				s.die("pgcheck failed (%s): %s", label, e)
			}
			running = bAt(v, "running") && at(v, "operation.finished_at") != nil || (bAt(v, "running") && at(v, "operation") == nil)
		}
		if !running {
			s.die("pgcheck did not become healthy (%s)", label)
		}
	}
	waitStackRunning("initial start")

	// Insert a row into live Postgres before the backup.
	s.must(`systemd-run -M pgcheck --pipe --wait -q --uid=postgres /run/current-system/sw/bin/psql -d postgres -c "INSERT INTO items VALUES (2, 'live-row');"`)

	// Create a parent bcachefs subvolume with a nested subvolume inside it.
	s.must("bcachefs subvolume create " + parentSubvol +
		" && echo parent-orig > " + parentSubvol + "/p.txt" +
		" && mkdir -p " + parentSubvol + "/sub" +
		" && bcachefs subvolume create " + nestedSubvol +
		" && echo nested-orig > " + nestedSubvol + "/n.txt")

	destProbe, err := s.hasDestProbe()
	if err != nil {
		s.die("probe backup destination probe API: %v", err)
	}
	var d any
	if destProbe {
		d = s.post("backup-destinations", map[string]any{
			"name": "snap-repo", "kind": "restic",
			"restic": map[string]any{"intent": "new", "repository": resticRepo},
		}, "snap-repo destination refused")
		destID = int(nAt(d, "destination.id"))
		resticPass = sAt(d, "generated_password")
		if resticPass == "" {
			s.die("snap-repo did not return generated_password")
		}
		s.ask(http.MethodPost, fmt.Sprintf("backup-destinations/%d/confirm-password", destID), nil, "snap-repo confirm refused")
	} else {
		// Pre-initialize local restic repository and register it (older release).
		s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " init >/dev/null")
		d = s.post("backup-destinations", map[string]any{
			"name": "snap-repo", "kind": "restic",
			"restic": map[string]any{"repository": resticRepo, "password": resticPass},
		}, "snap-repo destination refused")
		destID = int(nAt(d, "destination.id"))
	}

	stackModel, err := s.hasStackBackupSources()
	if err != nil {
		s.die("probe backup source model: %v", err)
	}
	stackSource := map[string]any{"kind": "stack", "stack": stackName}
	if !stackModel {
		pgFolderKey := sAt(find(s.getJ("backup-coverage"), "stacks", "stack", stackName), "folders.0.key")
		if pgFolderKey == "" {
			s.die("pgcheck has no backup folder in backup-coverage")
		}
		stackSource["folder"] = pgFolderKey
	}
	b := s.post("backups", map[string]any{
		"name": "snap-check", "destination_ids": []int{destID},
		"sources": []any{
			stackSource,
			map[string]any{"kind": "path", "path": parentSubvol},
			map[string]any{"kind": "path", "path": liveDir},
		},
	}, "snap-check backup refused")
	bkID = int(nAt(b, "id"))
	bk := fmt.Sprintf("backups/%d", bkID)

	// Run the backup to completion.
	runID := int(nAt(s.post(bk+"/run", nil, "snap-check run refused"), "run_id"))
	runPath := fmt.Sprintf("backup-runs/%d", runID)
	if !s.until(180*time.Second, func() bool { return sAt(s.getJ(runPath), "result") != "running" }) {
		s.die("snap-check run did not finish: %s", compact(s.getJ(runPath)))
	}
	runDetail := s.getJ(runPath)
	if sAt(runDetail, "result") != "success" {
		s.die("snap-check run failed: %s", compact(runDetail))
	}

	// Verify run steps: dumps (1), snapshots (3: pgcheck + parent + nested), copy (3 folders, 1 live), cleanup (3).
	dumpsStep := find(runDetail, "steps", "kind", "dumps")
	snapsStep := find(runDetail, "steps", "kind", "snapshots")
	copyStep := find(runDetail, "steps", "kind", "copy")
	cleanStep := find(runDetail, "steps", "kind", "cleanup")
	if dumpsStep == nil || sAt(dumpsStep, "result") != "success" || nAt(dumpsStep, "count") != 1 {
		s.die("unexpected dumps step: %s", compact(runDetail))
	}
	if snapsStep == nil || sAt(snapsStep, "result") != "success" || nAt(snapsStep, "count") != 3 {
		s.die("unexpected snapshots step: %s", compact(runDetail))
	}
	if copyStep == nil || sAt(copyStep, "result") != "success" || nAt(copyStep, "count") != 3 || nAt(copyStep, "live_count") != 1 {
		s.die("unexpected copy step: %s", compact(runDetail))
	}
	if cleanStep == nil || sAt(cleanStep, "result") != "success" || nAt(cleanStep, "count") != 3 {
		s.die("unexpected cleanup step: %s", compact(runDetail))
	}

	// Verify zero leftover *@run-* snapshots remain in /<pool>/.snapshots.
	if left := s.out("ls -A " + pool + "/.snapshots 2>/dev/null | grep '@run-' || true"); left != "" {
		s.die("leftover run snapshots after finished run: %s", left)
	}

	// Verify restic recorded the live paths (never .snapshots) and traversed the
	// nested bcachefs subvolume under --one-file-system.
	snapJSON := s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " snapshots --json")
	if strings.Contains(snapJSON, ".snapshots") {
		s.die("restic snapshots recorded a .snapshots path: %s", snapJSON)
	}
	for _, want := range []string{pgSubvol, parentSubvol, liveDir} {
		if !strings.Contains(snapJSON, `"`+want+`"`) {
			s.die("restic snapshots missing live path %s: %s", want, snapJSON)
		}
	}
	parentLS := s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " ls latest --path " + parentSubvol)
	if !strings.Contains(parentLS, parentSubvol+"/p.txt") || !strings.Contains(parentLS, nestedSubvol+"/n.txt") {
		s.die("restic did not back up both parent and nested bcachefs subvolumes under --one-file-system:\n%s", parentLS)
	}

	// Verify snapshots are also cleaned up after a stopped/killed run.
	s.must("dd if=/dev/urandom of=" + parentSubvol + "/big.bin bs=1M count=80 status=none")
	s.ask(http.MethodPatch, bk, map[string]any{"bwlimit": "1M"}, "snap-check bwlimit refused")
	cancelRun := int(nAt(s.post(bk+"/run", nil, "cancel test run refused"), "run_id"))
	cancelPath := fmt.Sprintf("backup-runs/%d", cancelRun)
	if !s.until(60*time.Second, func() bool {
		st := s.getJ(cancelPath)
		return sAt(st, "result") != "running" || at(st, "progress") != nil
	}) {
		s.die("cancel test run never started copying")
	}
	_ = s.code(http.MethodPost, bk+"/cancel", nil)
	if !s.until(60*time.Second, func() bool { return sAt(s.getJ(cancelPath), "result") != "running" }) {
		s.die("cancelled run did not settle")
	}
	if left := s.out("ls -A " + pool + "/.snapshots 2>/dev/null | grep '@run-' || true"); left != "" {
		s.die("leftover run snapshots after cancelled run: %s", left)
	}

	// Manual restore of the PostgreSQL stack from the restic snapshot (decision 19):
	// insert a post-backup row, stop stack, restore into a fresh subvolume, start stack,
	// and verify Postgres starts cleanly with the pre-backup rows and without the post-backup row.
	s.must(`systemd-run -M pgcheck --pipe --wait -q --uid=postgres /run/current-system/sw/bin/psql -d postgres -c "INSERT INTO items VALUES (3, 'after-backup');"`)
	s.ask(http.MethodPost, "stacks/"+stackName+"/stop", nil, "pgcheck stop refused")
	if !waitStackStopped(2 * time.Minute) {
		s.die("pgcheck did not stop before restore")
	}
	s.must("mkdir -p " + restoreDir +
		" && RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " restore latest --path " + pgSubvol + " --target " + restoreDir + " >/dev/null")
	s.must("mv " + pgSubvol + " " + pgSubvol + ".old" +
		" && bcachefs subvolume create " + pgSubvol +
		" && cp -a " + restoreDir + pgSubvol + "/. " + pgSubvol + "/" +
		" && chown --reference=" + pgSubvol + ".old " + pgSubvol +
		" && chmod 0700 " + pgSubvol)
	s.ask(http.MethodPost, "stacks/"+stackName+"/start", nil, "pgcheck start after restore refused")
	waitStackRunning("after manual restore")

	rows := s.must(`systemd-run -M pgcheck --pipe --wait -q --uid=postgres /run/current-system/sw/bin/psql -d postgres -tAc "SELECT id || ':' || val FROM items ORDER BY id;"`)
	if rows != "1:before-snapshot\n2:live-row" {
		s.die("restored PostgreSQL rows = %q, want 1:before-snapshot\\n2:live-row", rows)
	}

	// Clean up strictly so pgcheck does not remain registered and autostart on later reboots.
	s.ask(http.MethodDelete, fmt.Sprintf("backups/%d", bkID), nil, "snap-check backup removal refused")
	bkID = 0
	s.ask(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", destID), nil, "snap-repo destination removal refused")
	destID = 0
	s.ask(http.MethodPost, "stacks/"+stackName+"/stop", nil, "pgcheck stop refused")
	if !waitStackStopped(2 * time.Minute) {
		s.die("pgcheck did not stop during cleanup")
	}
	s.ask(http.MethodDelete, "stacks/"+stackName, nil, "pgcheck removal refused")
	stackCreated = false
	s.must("bcachefs subvolume delete " + nestedSubvol +
		" && bcachefs subvolume delete " + parentSubvol +
		" && bcachefs subvolume delete " + pgSubvol +
		" && bcachefs subvolume delete " + pgSubvol + ".old" +
		" && rm -rf " + srcRepo + " " + resticRepo + " " + liveDir + " " + restoreDir)
	cleaned = true

	s.st.BackupSnapshots = true
	s.ok("snapshot-then-backup ran dumps, snapshotted Postgres + nested bcachefs subvolumes, recorded live paths in restic, cleaned snapshots after both finished and stopped runs, and manual restore started Postgres with its pre-backup rows")
}

// backupStackSnapshotLifecycle checks stack and server restic snapshots end to
// end on bcachefs: one snapshot per stack with /homelab/stack.json and stable
// /stack/<key>/ paths (covering both a path-variable subvolume and a state
// folder), a server snapshot with /homelab/server.json, custom path snapshots
// tagged path= (with nested bcachefs subvolumes under --one-file-system),
// backup.after running after snapshots (on both success and cancellation),
// forget pruning cleanly, and restoring PostgreSQL from /stack/PGDATA.
func (s *S) backupStackSnapshotLifecycle() {
	s.t.Helper()
	if s.st.BackupStackSnapshots {
		return
	}
	if !s.has("stack and server restic snapshots", s.hasStackBackupSources) {
		return
	}
	pool := s.st.Pool
	if pool == "" {
		s.die("backupStackSnapshotLifecycle called with no mounted pool")
	}

	const (
		stackName  = "pgcheck"
		srcRepo    = "/var/lib/stack-src/pgcheck"
		mediaStack = "mediacheck"
		mediaSrc   = "/var/lib/stack-src/mediacheck"
		resticRepo = "/var/bk-snap-repo"
		liveDir    = "/var/bk-snap-live"
		restoreDir = "/var/bk-snap-restore"
		kitFile    = "/var/bk-snap-recovery-kit.txt"
		futureDir  = "/var/bk-snap-future"
	)
	resticPass := "snap-check-pass"
	pgSubvol := pool + "/pgcheck"
	mediaSubvol := pool + "/mediacheck"
	parentSubvol := pool + "/snap-parent"
	nestedSubvol := parentSubvol + "/sub/nested"

	hasRestore, err := s.hasBackupRestore()
	if err != nil {
		s.die("probe backup restore API: %v", err)
	}

	s.must("rm -rf " + srcRepo + " " + mediaSrc + " " + resticRepo + " " + liveDir + " " + restoreDir + " " + kitFile + " " + futureDir +
		" && mkdir -p " + srcRepo + " " + mediaSrc + " " + resticRepo + " " + liveDir +
		" && echo live-ext4 > " + liveDir + "/live.txt")
	s.putData(srcRepo+"/homelab-stack.json", `{
  "version": "1.4",
  "name": "pgcheck",
  "description": "PostgreSQL stack snapshot check.",
  "nixpkgs": "nixos-unstable",
  "services": [{ "unit": "postgresql.service", "label": "PostgreSQL" }],
  "variables": [
    {
      "name": "PGDATA",
      "kind": "path",
      "required": true,
      "mount": "/var/lib/pgdata",
      "owner": "postgres",
      "group": "postgres",
      "description": "PostgreSQL data directory."
    },
    {
      "name": "PG_NOTE",
      "kind": "secret",
      "required": false,
      "description": "Test secret recorded in stack.json."
    }
  ],
  "backup": {
    "prepare": "pg-dump.service",
    "after": "pg-after.service",
    "restored": "pg-restored.service",
    "folders": [
      { "label": "PostgreSQL", "variable": "PGDATA" },
      { "label": "Database dump", "path": "/var/backup/pgcheck" }
    ]
  },
  "health": { "units": ["postgresql.service"] }
}
`)
	s.putData(srcRepo+"/flake.nix", `{
  description = "pgcheck, a homelab stack";
  outputs = _: {
    nixosModules.default =
      { lib, pkgs, ... }:
      {
        users.users.postgres.isSystemUser = true;
        systemd.tmpfiles.rules = [
          "d /var/backup/pgcheck 0755 postgres postgres -"
        ];
        services.postgresql = {
          enable = true;
          package = pkgs.postgresql_16;
          dataDir = "/var/lib/pgdata";
          initialScript = pkgs.writeText "init.sql" ''
            CREATE TABLE IF NOT EXISTS items (id int primary key, val text);
            INSERT INTO items VALUES (1, 'before-snapshot') ON CONFLICT DO NOTHING;
          '';
        };
        systemd.services.postgresql.preStart = lib.mkBefore ''
          chmod 0700 /var/lib/pgdata
        '';
        systemd.services.pg-dump = {
          description = "Dump PostgreSQL";
          serviceConfig = {
            Type = "oneshot";
            User = "postgres";
          };
          script = ''
            mkdir -p /var/backup/pgcheck
            ${pkgs.postgresql_16}/bin/pg_dumpall > /var/backup/pgcheck/dump.sql
          '';
        };
        systemd.services.pg-after = {
          description = "Post-backup hook";
          serviceConfig = {
            Type = "oneshot";
          };
          script = ''
            echo after-ran >> /run/pg-after-ran
          '';
        };
        systemd.services.pg-restored = {
          description = "Post-restore hook";
          serviceConfig = {
            Type = "oneshot";
          };
          script = ''
            echo restored-ran >> /run/pg-restored-ran
          '';
        };
      };
  };
}
`)
	s.must("cd " + srcRepo + " && git init -q && git add -A && git -c user.name=check -c user.email=check@example.com commit -qm pgcheck")
	rev := s.must("git -C " + srcRepo + " rev-parse HEAD")

	var mediaRev string
	if hasRestore {
		s.putData(mediaSrc+"/homelab-stack.json", `{
  "version": "1.4",
  "name": "mediacheck",
  "description": "Path-variable library restore check.",
  "nixpkgs": "nixos-unstable",
  "services": [{ "unit": "nginx.service", "label": "Media" }],
  "variables": [
    {
      "name": "MEDIA_DIR",
      "kind": "path",
      "required": true,
      "mount": "/var/lib/media",
      "owner": "nginx",
      "group": "nginx",
      "description": "Media library directory."
    }
  ],
  "backup": {
    "folders": [
      { "label": "Media library", "variable": "MEDIA_DIR" }
    ]
  },
  "health": { "units": ["nginx.service"] }
}
`)
		s.putData(mediaSrc+"/flake.nix", `{
  description = "mediacheck, a homelab stack";
  outputs = _: {
    nixosModules.default =
      { ... }:
      {
        services.nginx = {
          enable = true;
          virtualHosts.default.root = "/var/lib/media";
        };
      };
  };
}
`)
		s.must("cd " + mediaSrc + " && git init -q && git add -A && git -c user.name=check -c user.email=check@example.com commit -qm mediacheck")
		mediaRev = s.must("git -C " + mediaSrc + " rev-parse HEAD")
	}

	var destID, restoreDestID, bkID int
	var stackCreated, mediaCreated, cleaned bool
	waitStackStopped := func(name string, timeout time.Duration) bool {
		return s.until(timeout, func() bool {
			r, err := s.try(http.MethodGet, "stacks/"+name, nil)
			if err != nil {
				return false
			}
			if r.Status == http.StatusNotFound {
				return true
			}
			if r.Status != http.StatusOK {
				return false
			}
			v := parse(r.Body)
			return !bAt(v, "running") && (at(v, "operation") == nil || at(v, "operation.finished_at") != nil)
		})
	}
	cleanBestEffort := func() {
		if cleaned {
			return
		}
		if bkID != 0 {
			_, _ = s.try(http.MethodDelete, fmt.Sprintf("backups/%d", bkID), nil)
		}
		if destID != 0 {
			_, _ = s.try(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", destID), nil)
		}
		if restoreDestID != 0 {
			_, _ = s.try(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", restoreDestID), nil)
		}
		if stackCreated {
			_, _ = s.try(http.MethodPost, "stacks/"+stackName+"/stop", nil)
			_ = waitStackStopped(stackName, 2*time.Minute)
			_, _ = s.try(http.MethodDelete, "stacks/"+stackName, nil)
		}
		if mediaCreated {
			_, _ = s.try(http.MethodPost, "stacks/"+mediaStack+"/stop", nil)
			_ = waitStackStopped(mediaStack, 2*time.Minute)
			_, _ = s.try(http.MethodDelete, "stacks/"+mediaStack, nil)
		}
		_ = s.test("test ! -e " + nestedSubvol + " || bcachefs subvolume delete " + nestedSubvol)
		_ = s.test("test ! -e " + parentSubvol + " || bcachefs subvolume delete " + parentSubvol)
		_ = s.test("test ! -e " + pgSubvol + " || bcachefs subvolume delete " + pgSubvol)
		_ = s.test("test ! -e " + pgSubvol + ".old || bcachefs subvolume delete " + pgSubvol + ".old")
		_ = s.test("test ! -e " + mediaSubvol + " || bcachefs subvolume delete " + mediaSubvol)
		_ = s.test("rm -rf " + srcRepo + " " + mediaSrc + " " + resticRepo + " " + liveDir + " " + restoreDir + " " + kitFile + " " + futureDir)
	}
	defer cleanBestEffort()

	s.ask(http.MethodPost, "stacks", `{"name":"pgcheck","source":"git+file://`+srcRepo+`"}`, "pgcheck install refused")
	stackCreated = true
	s.ask(http.MethodPost, "stacks/pgcheck/variables/PGDATA/folder", map[string]string{"place": pool, "folder": "pgcheck"}, "pgcheck subvolume refused")
	s.put("stacks/pgcheck/variables/PG_NOTE", map[string]string{"value": "secret-marker"}, "PG_NOTE variable refused")
	s.ask(http.MethodPost, "stacks/pgcheck/approve", map[string]string{"rev": rev}, "pgcheck approve refused")
	s.ask(http.MethodPost, "stacks/pgcheck/start", nil, "pgcheck start refused")

	waitStackRunning := func(name, label string) {
		running := false
		for i := 0; i < 120 && !running; i++ {
			time.Sleep(5 * time.Second)
			r, err := s.try(http.MethodGet, "stacks/"+name, nil)
			if err != nil || r.Status != 200 {
				continue
			}
			v := parse(r.Body)
			if e := sAt(v, "operation.error"); e != "" {
				s.die("%s failed (%s): %s", name, label, e)
			}
			running = bAt(v, "running") && at(v, "operation.finished_at") != nil || (bAt(v, "running") && at(v, "operation") == nil)
		}
		if !running {
			s.die("%s did not become healthy (%s)", name, label)
		}
	}
	waitStackRunning(stackName, "initial start")

	if hasRestore {
		s.ask(http.MethodPost, "stacks", `{"name":"mediacheck","source":"git+file://`+mediaSrc+`"}`, "mediacheck install refused")
		mediaCreated = true
		s.ask(http.MethodPost, "stacks/mediacheck/variables/MEDIA_DIR/folder", map[string]string{"place": pool, "folder": "mediacheck"}, "mediacheck subvolume refused")
		s.must("echo immich-media-data > " + mediaSubvol + "/photo.jpg")
		s.ask(http.MethodPost, "stacks/mediacheck/approve", map[string]string{"rev": mediaRev}, "mediacheck approve refused")
		s.ask(http.MethodPost, "stacks/mediacheck/start", nil, "mediacheck start refused")
		waitStackRunning(mediaStack, "initial start")
	}

	// Insert a row into live Postgres before the backup.
	s.must(`systemd-run -M pgcheck --pipe --wait -q --uid=postgres /run/current-system/sw/bin/psql -d postgres -c "INSERT INTO items VALUES (2, 'live-row');"`)

	// Create a parent bcachefs subvolume with a nested subvolume inside it.
	s.must("bcachefs subvolume create " + parentSubvol +
		" && echo parent-orig > " + parentSubvol + "/p.txt" +
		" && mkdir -p " + parentSubvol + "/sub" +
		" && bcachefs subvolume create " + nestedSubvol +
		" && echo nested-orig > " + nestedSubvol + "/n.txt")

	serverID := sAt(s.getJ("version"), "server_id")
	if serverID == "" {
		s.die("/version missing server_id")
	}

	destProbe, err := s.hasDestProbe()
	if err != nil {
		s.die("probe backup destination probe API: %v", err)
	}
	var d any
	if destProbe {
		d = s.post("backup-destinations", map[string]any{
			"name": "snap-repo", "kind": "restic",
			"keep":   map[string]int{"daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
			"restic": map[string]any{"intent": "new", "repository": resticRepo},
		}, "snap-repo destination refused")
		destID = int(nAt(d, "destination.id"))
		resticPass = sAt(d, "generated_password")
		if resticPass == "" {
			s.die("snap-repo did not return generated_password")
		}
		s.ask(http.MethodPost, fmt.Sprintf("backup-destinations/%d/confirm-password", destID), nil, "snap-repo confirm refused")
	} else {
		// Pre-initialize local restic repository (v2) and register it with keep rules.
		s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " init --repository-version 2 >/dev/null")
		d = s.post("backup-destinations", map[string]any{
			"name": "snap-repo", "kind": "restic",
			"keep":   map[string]int{"daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
			"restic": map[string]any{"repository": resticRepo, "password": resticPass},
		}, "snap-repo destination refused")
		destID = int(nAt(d, "destination.id"))
	}

	sources := []any{
		map[string]any{"kind": "stack", "stack": stackName},
		map[string]any{"kind": "path", "path": parentSubvol},
		map[string]any{"kind": "path", "path": liveDir},
		map[string]any{"kind": "server"},
	}
	if hasRestore {
		sources = append(sources, map[string]any{"kind": "stack", "stack": mediaStack})
	}
	b := s.post("backups", map[string]any{
		"name": "snap-check", "destination_ids": []int{destID},
		"sources": sources,
	}, "snap-check backup refused")
	bkID = int(nAt(b, "id"))
	bk := fmt.Sprintf("backups/%d", bkID)

	// Run the backup to completion.
	runID := int(nAt(s.post(bk+"/run", nil, "snap-check run refused"), "run_id"))
	runPath := fmt.Sprintf("backup-runs/%d", runID)
	if !s.until(180*time.Second, func() bool { return sAt(s.getJ(runPath), "result") != "running" }) {
		s.die("snap-check run did not finish: %s", compact(s.getJ(runPath)))
	}
	runDetail := s.getJ(runPath)
	if sAt(runDetail, "result") != "success" {
		s.die("snap-check run failed: %s", compact(runDetail))
	}

	// Verify run steps and zero leftover *@run-* snapshots.
	dumpsStep := find(runDetail, "steps", "kind", "dumps")
	snapsStep := find(runDetail, "steps", "kind", "snapshots")
	cleanStep := find(runDetail, "steps", "kind", "cleanup")
	if dumpsStep == nil || sAt(dumpsStep, "result") != "success" || nAt(dumpsStep, "count") != 1 {
		s.die("unexpected dumps step: %s", compact(runDetail))
	}
	wantBcachefsSnaps := float64(3)
	if hasRestore {
		wantBcachefsSnaps = 4
	}
	if snapsStep == nil || sAt(snapsStep, "result") != "success" || nAt(snapsStep, "count") != wantBcachefsSnaps {
		s.die("unexpected snapshots step: %s", compact(runDetail))
	}
	if cleanStep == nil || sAt(cleanStep, "result") != "success" || nAt(cleanStep, "count") != wantBcachefsSnaps {
		s.die("unexpected cleanup step: %s", compact(runDetail))
	}
	if left := s.out("ls -A " + pool + "/.snapshots 2>/dev/null | grep '@run-' || true"); left != "" {
		s.die("leftover run snapshots after finished run: %s", left)
	}

	// Verify backup.after ran inside pgcheck.
	leader := s.out("machinectl show pgcheck -p Leader --value")
	if got := s.out("cat /proc/" + leader + "/root/run/pg-after-ran 2>/dev/null || true"); !strings.Contains(got, "after-ran") {
		s.die("backup.after unit did not run inside pgcheck: %q", got)
	}

	// Verify restic snapshots metadata: --host is server_id, tags match D5/D6,
	// no .snapshots path anywhere.
	snapJSON := s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " snapshots --json")
	if strings.Contains(snapJSON, ".snapshots") {
		s.die("restic snapshots recorded a .snapshots path: %s", snapJSON)
	}
	snaps := list(parse([]byte(snapJSON)), "")
	wantSnaps := 4
	if hasRestore {
		wantSnaps = 5
	}
	if len(snaps) != wantSnaps {
		s.die("got %d restic snapshots, want %d: %s", len(snaps), wantSnaps, snapJSON)
	}
	hasTag := func(snap any, want string) bool {
		for _, t := range list(snap, "tags") {
			if str(t) == want {
				return true
			}
		}
		return false
	}
	var sawStack, sawServer, sawParent, sawLive bool
	for _, sn := range snaps {
		if h := sAt(sn, "hostname"); h != serverID {
			s.die("snapshot hostname = %q, want server_id %q: %s", h, serverID, compact(sn))
		}
		if !hasTag(sn, "homelab-ngx") || !hasTag(sn, "backup=snap-check") {
			s.die("snapshot missing homelab-ngx or backup=snap-check tag: %s", compact(sn))
		}
		switch {
		case hasTag(sn, "stack=pgcheck"):
			sawStack = true
		case hasTag(sn, "server"):
			sawServer = true
		case hasTag(sn, "path="+parentSubvol):
			sawParent = true
		case hasTag(sn, "path="+liveDir):
			sawLive = true
		}
	}
	if !sawStack || !sawServer || !sawParent || !sawLive {
		s.die("missing expected snapshot tags (stack=%v server=%v parent=%v live=%v): %s", sawStack, sawServer, sawParent, sawLive, snapJSON)
	}

	// Verify restic ls of the stack snapshot shows stable paths (/homelab/stack.json,
	// /stack/PGDATA/... and /stack/var/backup/pgcheck/dump.sql).
	stackLS := s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " ls --tag stack=pgcheck latest")
	for _, wantPath := range []string{"/homelab/stack.json", "/stack/PGDATA/PG_VERSION", "/stack/var/backup/pgcheck/dump.sql"} {
		if !strings.Contains(stackLS, wantPath) {
			s.die("stack snapshot restic ls missing %s:\n%s", wantPath, stackLS)
		}
	}

	// Verify /homelab/stack.json is readable and carries D5 fields including plain-text secret.
	stackMetaRaw := s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " dump -q --tag stack=pgcheck latest /homelab/stack.json")
	stackMeta := parse([]byte(stackMetaRaw))
	if nAt(stackMeta, "format") != 1 || sAt(stackMeta, "stack") != stackName || sAt(stackMeta, "commit") != rev ||
		sAt(stackMeta, "server_id") != serverID || sAt(stackMeta, "core_version") == "" || sAt(stackMeta, "taken_at") == "" {
		s.die("unexpected stack.json header: %s", stackMetaRaw)
	}
	if v := find(stackMeta, "variables", "name", "PG_NOTE"); sAt(v, "value") != "secret-marker" {
		s.die("stack.json missing plain-text secret PG_NOTE: %s", stackMetaRaw)
	}
	pgFolder := find(stackMeta, "folders", "key", "PGDATA")
	dumpFolder := find(stackMeta, "folders", "key", "/var/backup/pgcheck")
	if sAt(pgFolder, "kind") != "path_variable" || sAt(pgFolder, "snapshot_path") != "/stack/PGDATA" ||
		sAt(dumpFolder, "kind") != "state" || sAt(dumpFolder, "snapshot_path") != "/stack/var/backup/pgcheck" {
		s.die("stack.json folders mismatch: %s", stackMetaRaw)
	}

	// Verify /homelab/server.json is readable and holds D6 sections with plain-text secrets.
	serverLS := s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " ls --tag server latest")
	if !strings.Contains(serverLS, "/homelab/server.json") {
		s.die("server snapshot restic ls missing /homelab/server.json:\n%s", serverLS)
	}
	serverMetaRaw := s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " dump -q --tag server latest /homelab/server.json")
	serverMeta := parse([]byte(serverMetaRaw))
	if nAt(serverMeta, "format") != 1 || sAt(serverMeta, "server_id") != serverID {
		s.die("unexpected server.json header: %s", serverMetaRaw)
	}
	if repoDest := find(serverMeta, "backups.destinations", "name", "snap-repo"); sAt(repoDest, "restic.password") != resticPass {
		s.die("server.json missing plain-text destination password: %s", serverMetaRaw)
	}
	if find(serverMeta, "backups.jobs", "name", "snap-check") == nil || len(list(serverMeta, "arrays")) == 0 {
		s.die("server.json missing backups.jobs or arrays: %s", serverMetaRaw)
	}

	// Verify custom path snapshot traversed the nested bcachefs subvolume under --one-file-system.
	parentLS := s.must("RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " ls --tag path=" + parentSubvol + " latest")
	if !strings.Contains(parentLS, parentSubvol+"/p.txt") || !strings.Contains(parentLS, nestedSubvol+"/n.txt") {
		s.die("restic did not back up both parent and nested bcachefs subvolumes under --one-file-system:\n%s", parentLS)
	}

	// Verify snapshots are cleaned up after a cancelled run and backup.after still runs.
	s.must("dd if=/dev/urandom of=" + parentSubvol + "/big.bin bs=1M count=80 status=none")
	s.ask(http.MethodPatch, bk, map[string]any{"bwlimit": "1M"}, "snap-check bwlimit refused")
	cancelRun := int(nAt(s.post(bk+"/run", nil, "cancel test run refused"), "run_id"))
	cancelPath := fmt.Sprintf("backup-runs/%d", cancelRun)
	if !s.until(60*time.Second, func() bool {
		st := s.getJ(cancelPath)
		return sAt(st, "result") != "running" || at(st, "progress") != nil
	}) {
		s.die("cancel test run never started copying")
	}
	_ = s.code(http.MethodPost, bk+"/cancel", nil)
	if !s.until(60*time.Second, func() bool { return sAt(s.getJ(cancelPath), "result") != "running" }) {
		s.die("cancelled run did not settle")
	}
	if left := s.out("ls -A " + pool + "/.snapshots 2>/dev/null | grep '@run-' || true"); left != "" {
		s.die("leftover run snapshots after cancelled run: %s", left)
	}
	if n := len(lines(s.out("cat /proc/" + leader + "/root/run/pg-after-ran 2>/dev/null || true"))); n < 2 {
		s.die("backup.after did not run after cancelled run (lines=%d)", n)
	}

	// Restore PostgreSQL from the stack snapshot's stable /stack/PGDATA path.
	s.must(`systemd-run -M pgcheck --pipe --wait -q --uid=postgres /run/current-system/sw/bin/psql -d postgres -c "INSERT INTO items VALUES (3, 'after-backup');"`)
	s.ask(http.MethodPost, "stacks/"+stackName+"/stop", nil, "pgcheck stop refused")
	if !waitStackStopped(stackName, 2*time.Minute) {
		s.die("pgcheck did not stop before restore")
	}
	s.must("mkdir -p " + restoreDir +
		" && RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo + " restore --tag stack=pgcheck latest --include /stack/PGDATA --target " + restoreDir + " >/dev/null")
	s.must("mv " + pgSubvol + " " + pgSubvol + ".old" +
		" && bcachefs subvolume create " + pgSubvol +
		" && cp -a " + restoreDir + "/stack/PGDATA/. " + pgSubvol + "/" +
		" && chown --reference=" + pgSubvol + ".old " + pgSubvol +
		" && chmod 0700 " + pgSubvol)
	s.ask(http.MethodPost, "stacks/"+stackName+"/start", nil, "pgcheck start after restore refused")
	waitStackRunning(stackName, "after stack-snapshot restore")

	rows := s.must(`systemd-run -M pgcheck --pipe --wait -q --uid=postgres /run/current-system/sw/bin/psql -d postgres -tAc "SELECT id || ':' || val FROM items ORDER BY id;"`)
	if rows != "1:before-snapshot\n2:live-row" {
		s.die("restored PostgreSQL rows = %q, want 1:before-snapshot\\n2:live-row", rows)
	}

	// Capture the recovery kit before wiping all local backup & stack state.
	var recoveryKit string
	if hasRestore {
		revKit := s.post(fmt.Sprintf("backup-destinations/%d/reveal-password", destID),
			map[string]string{"confirm": "snap-repo"}, "reveal snap-repo recovery kit refused")
		recoveryKit = sAt(revKit, "recovery_kit")
		if !strings.Contains(recoveryKit, "RESTIC_REPOSITORY="+resticRepo+"\n") ||
			!strings.Contains(recoveryKit, "RESTIC_PASSWORD="+resticPass+"\n") {
			s.die("unexpected recovery kit: %q", recoveryKit)
		}
		s.putData(kitFile, recoveryKit)
	}

	// Clean up original backup, destination, stacks and their subvolumes.
	s.ask(http.MethodDelete, fmt.Sprintf("backups/%d", bkID), nil, "snap-check backup removal refused")
	bkID = 0
	s.ask(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", destID), nil, "snap-repo destination removal refused")
	destID = 0
	s.ask(http.MethodPost, "stacks/"+stackName+"/stop", nil, "pgcheck stop refused")
	if !waitStackStopped(stackName, 2*time.Minute) {
		s.die("pgcheck did not stop during cleanup")
	}
	s.ask(http.MethodDelete, "stacks/"+stackName, nil, "pgcheck removal refused")
	stackCreated = false
	if mediaCreated {
		s.ask(http.MethodPost, "stacks/"+mediaStack+"/stop", nil, "mediacheck stop refused")
		if !waitStackStopped(mediaStack, 2*time.Minute) {
			s.die("mediacheck did not stop during cleanup")
		}
		s.ask(http.MethodDelete, "stacks/"+mediaStack, nil, "mediacheck removal refused")
		mediaCreated = false
	}
	s.must("bcachefs subvolume delete " + nestedSubvol +
		" && bcachefs subvolume delete " + parentSubvol +
		" && bcachefs subvolume delete " + pgSubvol +
		" && bcachefs subvolume delete " + pgSubvol + ".old" +
		" && rm -rf /var/lib/homelab/appdata/stacks/" + stackName + " " + restoreDir)
	if hasRestore {
		s.must("bcachefs subvolume delete " + mediaSubvol + " && rm -rf /var/lib/homelab/appdata/stacks/" + mediaStack)

		// Unit 6 (D11, D12, D17): add the repository back from the recovery kit alone,
		// verify D17 newer-format refusal, inspect --plan, and restore both pgcheck
		// (Postgres + secret + state folder + backup.restored hook) and mediacheck
		// (Immich-like path-variable folder) in one operation via `homelab backup restore`.
		s.must("homelab backup dest add --existing --value-stdin RestoreRepo < " + kitFile)
		rd := find(s.getJ("backup-destinations"), "", "name", "RestoreRepo")
		if rd == nil {
			s.die("RestoreRepo destination not found after adding from recovery kit")
		}
		restoreDestID = int(nAt(rd, "id"))

		// Verify D17 refusal on a snapshot with format 2.
		s.must("mkdir -p " + futureDir + "/homelab")
		s.putData(futureDir+"/homelab/stack.json", `{"format":2,"stack":"futurecheck","core_version":"9.9.9"}`)
		s.must("cd " + futureDir + " && RESTIC_PASSWORD=" + resticPass + " restic -r " + resticRepo +
			" backup --host " + serverID + " --tag homelab-ngx --tag stack=futurecheck --tag backup=snap-check homelab >/dev/null")
		// hostSteps runs against the previous published release, so assert the
		// structured Problem code and required version rather than error prose.
		d17Out := s.out("homelab backup restore --server " + serverID + " --stack futurecheck RestoreRepo 2>&1 || true")
		if !strings.Contains(d17Out, "[update_required]") || !strings.Contains(d17Out, "9.9.9") {
			s.die("D17 newer format refusal output = %q, want [update_required] and version 9.9.9", d17Out)
		}

		// Verify --plan lists folders for both stacks.
		planOut := s.must("homelab backup restore --plan --server " + serverID + " --stack " + stackName + " --stack " + mediaStack + " RestoreRepo")
		if !strings.Contains(planOut, "PGDATA") || !strings.Contains(planOut, "/var/backup/pgcheck") || !strings.Contains(planOut, "MEDIA_DIR") {
			s.die("restore --plan output missing folders:\n%s", planOut)
		}

		// Restore both stacks in one sequential operation through the daemon.
		restoreOut := s.must("homelab backup restore --server " + serverID + " --stack " + stackName + " --stack " + mediaStack + " RestoreRepo")
		stackCreated = true
		mediaCreated = true
		if !strings.Contains(restoreOut, "finished: success") {
			s.die("homelab backup restore did not succeed:\n%s", restoreOut)
		}

		// Verify pgcheck data, secret, state dump, and backup.restored hook.
		restoredRows := s.must(`systemd-run -M pgcheck --pipe --wait -q --uid=postgres /run/current-system/sw/bin/psql -d postgres -tAc "SELECT id || ':' || val FROM items ORDER BY id;"`)
		if restoredRows != "1:before-snapshot\n2:live-row" {
			s.die("daemon-restored PostgreSQL rows = %q, want 1:before-snapshot\\n2:live-row", restoredRows)
		}
		pgLeader := s.out("machinectl show pgcheck -p Leader --value")
		if sec := strings.TrimSpace(s.out("cat /proc/" + pgLeader + "/root/run/secrets/PG_NOTE 2>/dev/null || true")); sec != "secret-marker" {
			s.die("restored secret PG_NOTE = %q, want secret-marker", sec)
		}
		if !s.test("test -s /proc/" + pgLeader + "/root/var/backup/pgcheck/dump.sql") {
			s.die("restored state folder /var/backup/pgcheck/dump.sql missing in pgcheck")
		}
		if hook := s.out("cat /proc/" + pgLeader + "/root/run/pg-restored-ran 2>/dev/null || true"); !strings.Contains(hook, "restored-ran") {
			s.die("backup.restored hook did not run inside restored pgcheck: %q", hook)
		}

		// Verify mediacheck path-variable folder came back on the pool and is mounted in the stack.
		mediaLeader := s.out("machinectl show mediacheck -p Leader --value")
		if got := strings.TrimSpace(s.out("cat /proc/" + mediaLeader + "/root/var/lib/media/photo.jpg 2>/dev/null || true")); got != "immich-media-data" {
			s.die("restored mediacheck MEDIA_DIR photo.jpg = %q, want immich-media-data", got)
		}
		if !grep(`\bmediacheck\b`, s.out("bcachefs subvolume list "+pool)) {
			s.die("restored mediacheck MEDIA_DIR is not a bcachefs subvolume on %s", pool)
		}

		// Final cleanup of restored stacks and destination.
		s.ask(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", restoreDestID), nil, "RestoreRepo destination removal refused")
		restoreDestID = 0
		s.ask(http.MethodPost, "stacks/"+stackName+"/stop", nil, "restored pgcheck stop refused")
		if !waitStackStopped(stackName, 2*time.Minute) {
			s.die("restored pgcheck did not stop during final cleanup")
		}
		s.ask(http.MethodDelete, "stacks/"+stackName, nil, "restored pgcheck removal refused")
		stackCreated = false
		s.ask(http.MethodPost, "stacks/"+mediaStack+"/stop", nil, "restored mediacheck stop refused")
		if !waitStackStopped(mediaStack, 2*time.Minute) {
			s.die("restored mediacheck did not stop during final cleanup")
		}
		s.ask(http.MethodDelete, "stacks/"+mediaStack, nil, "restored mediacheck removal refused")
		mediaCreated = false
		s.must("bcachefs subvolume delete " + pgSubvol +
			" && bcachefs subvolume delete " + mediaSubvol +
			" && rm -rf /var/lib/homelab/appdata/stacks/" + stackName + " /var/lib/homelab/appdata/stacks/" + mediaStack)
	}
	s.must("rm -rf " + srcRepo + " " + mediaSrc + " " + resticRepo + " " + liveDir + " " + restoreDir + " " + kitFile + " " + futureDir)
	cleaned = true

	s.st.BackupStackSnapshots = true
	if hasRestore {
		s.ok("restic backed up pgcheck and mediacheck; wiped local state, re-added repository from recovery kit alone, verified D17 newer-format refusal, restored both stacks in one operation with Postgres data, re-sealed secrets, state dump, backup.restored hook and path-variable subvolume")
	} else {
		s.ok("restic backed up pgcheck as one stack snapshot (/homelab/stack.json + /stack/PGDATA + /stack/var/backup/pgcheck), server as /homelab/server.json, and custom paths with path= tags under --host %s; backup.after ran on success and cancel; Postgres restored cleanly from /stack/PGDATA", serverID)
	}
}

func (s *S) hasBackupRestore() (bool, error) {
	r, err := s.try(http.MethodGet, "openapi.json", nil)
	if err != nil {
		return false, err
	}
	if r.Status == http.StatusNotFound {
		return false, nil
	}
	if r.Status/100 != 2 {
		return false, fmt.Errorf("GET /api/openapi.json: %s", r)
	}
	paths, _ := at(parse(r.Body), "paths").(map[string]any)
	return paths["/backup-destinations/{id}/restore"] != nil, nil
}

func (s *S) hasDestProbe() (bool, error) {
	r, err := s.try(http.MethodGet, "openapi.json", nil)
	if err != nil {
		return false, err
	}
	if r.Status == http.StatusNotFound {
		return false, nil
	}
	if r.Status/100 != 2 {
		return false, fmt.Errorf("GET /api/openapi.json: %s", r)
	}
	paths, _ := at(parse(r.Body), "paths").(map[string]any)
	return paths["/backup-destinations/probe"] != nil, nil
}

// backupDestinationProbeCheck runs on a fresh VM (zero stacks, zero
// destinations) to verify new vs existing restic destinations: format-2 init,
// recovery kit + reveal, format-1 refusal, mismatch errors, and adding an
// existing homelab-ngx repository with its per-server summary.
func (s *S) backupDestinationProbeCheck() {
	s.t.Helper()
	if !s.has("restic destination probe and summary", s.hasDestProbe) {
		return
	}
	const (
		newRepo      = "/var/bk-probe-new"
		emptyRepo    = "/var/bk-probe-empty"
		v1Repo       = "/var/bk-probe-v1"
		existingRepo = "/var/bk-probe-existing"
		stageDir     = "/var/bk-probe-stage"
		existingPass = "existing-pass-123"
		oldServerID  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	)
	var newID, oldID int
	clean := func() {
		if newID != 0 {
			_, _ = s.try(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", newID), nil)
		}
		if oldID != 0 {
			_, _ = s.try(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", oldID), nil)
		}
		_ = s.test("rm -rf " + newRepo + " " + emptyRepo + " " + v1Repo + " " + existingRepo + " " + stageDir)
	}
	defer clean()

	s.must("rm -rf " + newRepo + " " + emptyRepo + " " + v1Repo + " " + existingRepo + " " + stageDir +
		" && mkdir -p " + newRepo + " " + emptyRepo + " " + v1Repo + " " + existingRepo + " " + stageDir + "/homelab " + stageDir + "/stack/data")

	// 1. New restic destination: initializes format 2, returns recovery kit,
	// blocks runs until confirmed, and refuses re-adding as new.
	created := s.post("backup-destinations", map[string]any{
		"name": "probe-new", "kind": "restic",
		"restic": map[string]any{"intent": "new", "repository": newRepo},
	}, "new restic destination refused")
	newID = int(nAt(created, "destination.id"))
	genPass := sAt(created, "generated_password")
	kit := sAt(created, "recovery_kit")
	if genPass == "" || bAt(created, "destination.password_confirmed") ||
		!strings.Contains(kit, "RESTIC_REPOSITORY="+newRepo+"\n") ||
		!strings.Contains(kit, "RESTIC_PASSWORD="+genPass+"\n") {
		s.die("new destination response missing generated password or recovery kit: %s", compact(created))
	}
	cfgJSON := s.must("RESTIC_PASSWORD=" + genPass + " restic -r " + newRepo + " cat config --json")
	if nAt(parse([]byte(cfgJSON)), "version") != 2 {
		s.die("new restic repository is not format 2: %s", cfgJSON)
	}
	if r := s.call(http.MethodPost, "backup-destinations", map[string]any{
		"name": "probe-new-dup", "kind": "restic",
		"restic": map[string]any{"intent": "new", "repository": newRepo},
	}); r.Status != http.StatusConflict || r.Problem() != "repository_exists" {
		s.die("adding an existing repo as new answered %s, want 409 repository_exists", r)
	}
	revealed := s.post(fmt.Sprintf("backup-destinations/%d/reveal-password", newID),
		map[string]string{"confirm": "probe-new"}, "reveal recovery kit refused")
	if sAt(revealed, "password") != genPass || sAt(revealed, "recovery_kit") != kit {
		s.die("revealed recovery kit did not match created kit")
	}
	confirmed := s.post(fmt.Sprintf("backup-destinations/%d/confirm-password", newID), nil, "confirm recovery kit refused")
	if !bAt(confirmed, "password_confirmed") {
		s.die("confirm-password did not set password_confirmed")
	}
	s.ask(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", newID), nil, "delete probe-new refused")
	newID = 0

	// 2. Existing probe error cases: empty location, wrong password, no homelab-ngx snapshots, format 1.
	pEmpty := s.post("backup-destinations/probe", map[string]any{
		"kind": "restic", "restic": map[string]any{"intent": "existing", "repository": emptyRepo, "password": "pw"},
	}, "probe empty failed")
	if bAt(pEmpty, "ok") || sAt(pEmpty, "status") != "repository_not_found" {
		s.die("probe empty = %s, want repository_not_found", compact(pEmpty))
	}
	pWrong := s.post("backup-destinations/probe", map[string]any{
		"kind": "restic", "restic": map[string]any{"intent": "existing", "repository": newRepo, "password": "wrong"},
	}, "probe wrong password failed")
	if bAt(pWrong, "ok") || sAt(pWrong, "status") != "wrong_password" {
		s.die("probe wrong password = %s, want wrong_password", compact(pWrong))
	}
	pNoSnaps := s.post("backup-destinations/probe", map[string]any{
		"kind": "restic", "restic": map[string]any{"intent": "existing", "repository": newRepo, "password": genPass},
	}, "probe no snapshots failed")
	if bAt(pNoSnaps, "ok") || sAt(pNoSnaps, "status") != "no_snapshots" {
		s.die("probe no snapshots = %s, want no_snapshots", compact(pNoSnaps))
	}
	s.must("RESTIC_PASSWORD=v1pass restic -r " + v1Repo + " init --repository-version 1 >/dev/null")
	pV1 := s.post("backup-destinations/probe", map[string]any{
		"kind": "restic", "restic": map[string]any{"intent": "existing", "repository": v1Repo, "password": "v1pass"},
	}, "probe v1 failed")
	if bAt(pV1, "ok") || sAt(pV1, "status") != "old_format" || !strings.Contains(sAt(pV1, "detail"), "restic migrate upgrade_repo_v2") {
		s.die("probe format 1 = %s, want old_format naming restic migrate upgrade_repo_v2", compact(pV1))
	}

	// 3. Existing format-2 repository with homelab-ngx snapshots on a fresh VM -> shows summary and saves via CLI.
	s.must("RESTIC_PASSWORD=" + existingPass + " restic -r " + existingRepo + " init --repository-version 2 >/dev/null")
	s.putData(stageDir+"/stack/data/hello.txt", "hello\n")
	for _, stack := range []string{"immich", "paperless"} {
		s.putData(stageDir+"/homelab/stack.json", fmt.Sprintf(
			`{"format":1,"stack":%q,"core_version":"0.7.3","server_id":%q,"server_name":"oldbox","taken_at":"2026-12-09T04:00:00Z"}`,
			stack, oldServerID,
		))
		s.must("cd " + stageDir + " && RESTIC_PASSWORD=" + existingPass + " restic -r " + existingRepo +
			" backup --host " + oldServerID + " --tag homelab-ngx --tag stack=" + stack + " --tag backup=Daily homelab stack >/dev/null")
	}

	pOK := s.post("backup-destinations/probe", map[string]any{
		"kind": "restic", "restic": map[string]any{"intent": "existing", "repository": existingRepo, "password": existingPass},
	}, "probe existing failed")
	if !bAt(pOK, "ok") || sAt(pOK, "status") != "ok" || nAt(pOK, "repo_version") != 2 {
		s.die("probe existing = %s, want ok format 2", compact(pOK))
	}
	srv := at(pOK, "summary.servers.0")
	if sAt(srv, "server_id") != oldServerID || sAt(srv, "server_name") != "oldbox" || nAt(srv, "stacks") != 2 || sAt(srv, "core_version") != "0.7.3" {
		s.die("probe existing summary = %s", compact(pOK))
	}

	// hostSteps runs against the previous published release; assert the
	// version token on CLI output and structured fields on the stored API
	// destination rather than product wording ("core" vs "Live Extension").
	cliOut := s.must("printf 'RESTIC_PASSWORD=" + existingPass + "\\n' | homelab backup dest add --existing --repository " + existingRepo + " --value-stdin OldBox")
	if !strings.Contains(cliOut, "oldbox: 2 stacks") || !strings.Contains(cliOut, "0.7.3") {
		s.die("CLI dest add --existing output missing summary:\n%s", cliOut)
	}
	oldDest := find(s.getJ("backup-destinations"), "", "name", "OldBox")
	if oldDest == nil || !bAt(oldDest, "password_confirmed") || sAt(oldDest, "summary.servers.0.server_name") != "oldbox" || nAt(oldDest, "summary.servers.0.stacks") != 2 || sAt(oldDest, "summary.servers.0.core_version") != "0.7.3" {
		s.die("stored OldBox destination missing summary: %s", compact(oldDest))
	}
	oldID = int(nAt(oldDest, "id"))
	refreshed := s.post(fmt.Sprintf("backup-destinations/%d/refresh", oldID), nil, "refresh summary refused")
	if sAt(refreshed, "summary.servers.0.server_name") != "oldbox" || nAt(refreshed, "summary.servers.0.stacks") != 2 {
		s.die("refreshed summary mismatch: %s", compact(refreshed))
	}
	s.ask(http.MethodDelete, fmt.Sprintf("backup-destinations/%d", oldID), nil, "delete OldBox refused")
	oldID = 0

	s.ok("restic destination probe initialized format 2 with recovery kit, refused format 1 and mismatches, and added an existing repository on a fresh VM with its per-server summary (oldbox, 2 stacks, core 0.7.3)")
}

func (s *S) op(path string, body any, wait time.Duration) deploy {
	s.t.Helper()
	d, err := s.tryOp(path, body, wait)
	if err != nil {
		s.die("%v", err)
	}
	return d
}

func (s *S) tryOp(path string, body any, wait time.Duration) (deploy, error) {
	r, err := s.try("POST", path, body)
	if err != nil {
		return deploy{}, fmt.Errorf("%s refused: %v", path, err)
	}
	if r.Status/100 != 2 {
		return deploy{}, fmt.Errorf("%s refused: %s", path, r)
	}
	id := at(parse(r.Body), "id")
	if id == nil {
		return deploy{}, fmt.Errorf("%s started no operation: %s", path, r)
	}
	end := time.Now().Add(wait)
	for time.Now().Before(end) {
		time.Sleep(5 * time.Second)
		r, err := s.try("GET", "system-updates/deploys", nil)
		if err != nil || r.Status != 200 {
			continue
		}
		var ds []deploy
		if json.Unmarshal(r.Body, &ds) != nil {
			continue
		}
		for _, d := range ds {
			if float64(d.Id) == id.(float64) && d.Result != "running" {
				return d, nil
			}
		}
	}
	return deploy{}, fmt.Errorf("%s did not finish", path)
}

func deployString(d deploy) string { return compact(d) }

// web is a browser of the machine's own HTTPS.
func (s *S) https(name, path string) (guest.Response, error) {
	return s.g.Web().Get(bg(), name+"."+s.r.Domain, path)
}

// serves: GET https://NAME.domain/PATH answers 200 with text in it.
func (s *S) serves(name, path, text string) bool {
	r, err := s.https(name, path)
	return err == nil && r.Status == 200 && strings.Contains(string(r.Body), text)
}

// apicode is the status the dashboard's API answers with through Caddy at
// homelab.domain; 0 for none.
func (s *S) apicode(path string) int {
	r, err := s.https("homelab", path)
	if err != nil {
		return 0
	}
	return r.Status
}

// served: the dashboard's API answers through Caddy: 200, or 401 on a
// version with the sign-in.
func (s *S) served() bool { c := s.apicode("/api/version"); return c == 200 || c == 401 }

// hasSignin is a probe for has: no status at all is no answer.
func (s *S) hasSignin() (bool, error) {
	switch s.apicode("/api/auth") {
	case 200:
		return true, nil
	case 0:
		return false, fmt.Errorf("no answer from https://homelab.%s/api/auth", s.r.Domain)
	}
	return false, nil
}

// signin: through Caddy the dashboard's API wants a session; the first
// visitor sets the password, a second cannot, and the CLI can remove it.
func (s *S) signin() {
	s.t.Helper()
	host := "homelab." + s.r.Domain
	origin := "https://" + host
	pw := `{"password":"image-check-pw"}`
	codeOf := func(w *guest.Web, method, path string, body any, hdr ...string) string {
		r, err := w.Do(bg(), method, host, path, body, hdr...)
		if err != nil {
			return ""
		}
		return r.Problem()
	}
	anon := s.g.Web()
	if codeOf(anon, "GET", "/api/stacks", nil) != "setup_required" {
		s.die("the API answers before a password is set")
	}
	user := s.g.Web()
	r, err := user.Do(bg(), "POST", host, "/api/auth/setup", pw, "Origin", origin)
	if err != nil || !bAt(parse(r.Body), "signed_in") {
		s.die("the first password was refused: %v %s", err, r)
	}
	if r, err := user.Get(bg(), host, "/api/stacks"); err != nil || r.Status != 200 {
		s.die("signed in, the API still refuses: %v %s", err, r)
	}
	if codeOf(s.g.Web(), "GET", "/api/stacks", nil) != "login_required" {
		s.die("the API answers without a session")
	}
	if codeOf(s.g.Web(), "POST", "/api/auth/setup", pw, "Origin", origin) != "password_set" {
		s.die("a second visitor could set the password")
	}
	if !strings.Contains(s.out("homelab auth status"), "has a password") {
		s.die("the CLI does not see the password")
	}
	if r := s.sh("homelab auth reset"); r.Code != 0 {
		s.die("the CLI could not remove the password")
	}
	if codeOf(user, "GET", "/api/stacks", nil) != "setup_required" {
		s.die("a session outlived the reset")
	}
}

// stackRefused: from inside the stack's network the dashboard is refused
// and the stack's own route is not. (A probe from the host's side of the
// veth would leave through lo and be masqueraded to 127.0.0.1.)
func (s *S) stackRefused(name string) {
	s.t.Helper()
	leader := s.out("machinectl show " + name + " -p Leader --value")
	host := ""
	for _, l := range lines(s.out("ip -4 -o addr show dev " + stacks.HostIface(name))) {
		f := strings.Fields(l)
		if len(f) >= 4 && strings.HasPrefix(f[3], "10.99.") {
			host = strings.Split(f[3], "/")[0]
			break
		}
	}
	if leader == "" || host == "" {
		s.die("no leader or host address for %s", name)
	}
	probe := func(site, path string) string {
		return s.out(fmt.Sprintf("nsenter -t %s -n curl -sk -o /dev/null -w '%%{http_code}' --max-time 10 --resolve %s.%s:443:%s https://%s.%s%s",
			leader, site, s.r.Domain, host, site, s.r.Domain, path))
	}
	if c := probe("homelab", "/api/auth"); c != "403" {
		s.die("the dashboard answered %s inside %s, not 403", c, name)
	}
	if c := probe(name, "/"); c != "200" {
		s.die("%s's own route answered %s inside %s, not 200", name, c, name)
	}
}

// fixedIDs: the image's own accounts keep their ids from one version to the
// next, since files in /var are owned by number
// (usr/lib/sysusers.d/homelab.conf). False on a version from before they
// were fixed.
func (s *S) fixedIDs() bool {
	s.t.Helper()
	if !s.has("fixed ids for the image's accounts", s.probe(`grep -qs "^u caddy 956 " /usr/lib/sysusers.d/homelab.conf || exit 1`)) {
		return false
	}
	got := s.out(`echo "$(id -u caddy):$(id -g caddy) $(getent group homelab-daemon | cut -d: -f3) $(id -u homelab-nixd)"`)
	if got != "956:956 957 955" {
		s.die("the image's accounts have other ids than the ones it fixes: caddy, homelab-daemon, homelab-nixd are %s", got)
	}
	return true
}

// storeOnVar: a probe for has: the version keeps the Nix store on /var.
// (Its generator came with the reason a 100 MB ESP is refused, which step 1
// tells by it.)
func (s *S) storeOnVar() func() (bool, error) {
	return s.probe("test -e /usr/lib/systemd/system-generators/homelab-nix")
}

// hasDeviceKeys: the version makes a VPN device's keys: it answers an add
// without a name with 422; an older release has no such route (404).
func (s *S) hasDeviceKeys() func() (bool, error) {
	return s.answers(422, "POST", "host-settings/wireguard/peers", `{}`)
}

var privateKey = regexp.MustCompile(`PrivateKey = ([^\n]+)`)

// deviceKeys: a VPN device whose keys the host makes. Its config holds the
// next address, the endpoint and the private key of the public key the VPN
// now has.
func (s *S) deviceKeys() {
	s.t.Helper()
	dev := s.post("host-settings/wireguard/peers", `{"name":"phone"}`, "adding a VPN device refused")
	cfg := sAt(dev, "config")
	if !strings.Contains(cfg, "Address = 10.10.0.3/32") || !strings.Contains(cfg, "Endpoint = vpn.example.net:51820") {
		s.die("the new device's config: %s", compact(dev))
	}
	m := privateKey.FindStringSubmatch(cfg)
	if m == nil {
		s.die("the new device's config has no private key")
	}
	r, err := s.g.Run(bg(), "wg pubkey", strings.NewReader(m[1]+"\n"))
	if err != nil || r.Code != 0 {
		s.die("wg pubkey: %v", err)
	}
	pub := strings.TrimSpace(r.Stdout)
	if find(dev, "settings.wireguard.peers", "public_key", pub) == nil {
		s.die("the new device's private key is not its peer's")
	}
	s.st.VPNDevices, s.st.Made = 2, " (one with keys the host made)"
}

// The stack after a boot, an update or a change to the network, checked
// from the inside out so that a failure names the layer that broke:
//   - the daemon has the stack running;
//   - the host end of its link, ve-site, has the gateway address (the
//     stack's own address with .1);
//   - nginx in the stack answers on the stack's address;
//   - the page comes through Caddy at its route.
//
// stackFault is the first layer that does not hold, or "". A version from
// before the daemon reported a stack's address is checked at its route
// only.
func (s *S) stackFault() string {
	r, err := s.try("GET", "stacks/site", nil)
	if err != nil || r.Status != 200 {
		return "the daemon does not answer for the stack"
	}
	v := parse(r.Body)
	if !bAt(v, "running") {
		return "the daemon does not have the stack running"
	}
	if addr := sAt(v, "address"); addr != "" {
		gw := addr[:strings.LastIndex(addr, ".")] + ".1"
		if !strings.Contains(s.out("ip -4 -o addr show dev ve-site"), " "+gw+"/") {
			return "ve-site does not have the host's address " + gw
		}
		if !strings.Contains(s.out("curl -sf -m 5 http://"+addr+":8080/"), "image-check") {
			return "the stack does not answer at " + addr + ":8080"
		}
	}
	if !s.serves("site", "/", "image-check") {
		return "the stack's route is not served at site." + s.r.Domain
	}
	return ""
}

// stackEvidence: what each layer looks like, for the log of a failed run.
func (s *S) stackEvidence() {
	s.note("the stack, layer by layer:")
	if r, err := s.try("GET", "stacks/site", nil); err == nil {
		s.note("  %s", pick(parse(r.Body), "running", "want_running", "generation", "address", "operation"))
	}
	for _, l := range lines(s.out(`ip -4 -o addr show dev ve-site
systemctl status homelab-stack-site.service --no-pager -n 0
journalctl -b -u systemd-networkd -o short-precise --no-pager | grep -iE "ve-site|reconfigur" | tail -15
journalctl -b -u homelab-daemon -o cat --no-pager | grep -E '"module":"(stacks|hostcfg)"' | grep -vF '"kind":"cmd"' | tail -15; true`)) {
		s.note("  %s", l)
	}
}

// stack is the stack as the daemon has it.
func (s *S) stack() (stackState, any, error) {
	r, err := s.try("GET", "stacks/site", nil)
	if err != nil {
		return stackState{}, nil, err
	}
	if r.Status != 200 {
		return stackState{}, nil, fmt.Errorf("%s", r)
	}
	st, err := decodeStackState(r.Body)
	return st, parse(r.Body), err
}

// stopped: the stack is down and its stop has finished. The daemon refuses
// a start (busy) until the stop's finished_at is set.
func (s *S) stopped() bool {
	st, _, err := s.stack()
	return err == nil && !st.Running && (st.Operation == nil || st.Operation.FinishedAt != nil)
}

// stackRunning: the daemon has the stack running within limit. After a
// boot it answers before it has started the stacks again, so this is the
// wait that may be long. It is how long that took.
func (s *S) stackRunning(limit time.Duration) time.Duration {
	s.t.Helper()
	start := time.Now()
	for {
		st, _, err := s.stack()
		var decErr *stackDecodeError
		if errors.As(err, &decErr) {
			s.stackEvidence()
			s.die("GET /api/stacks/site: %v", err)
		}
		if err == nil && st.Running && (st.Operation == nil || st.Operation.FinishedAt != nil) {
			return time.Since(start).Round(time.Second)
		}
		if err == nil && st.Operation != nil && st.Operation.Error != "" {
			s.stackEvidence()
			s.die("the stack failed to start: %s", st.Operation.Error)
		}
		if time.Since(start) > limit {
			s.stackEvidence()
			s.die("the daemon did not have the stack running within %d s", int(limit.Seconds()))
		}
		time.Sleep(2 * time.Second)
	}
}

// stackUp: every layer holds within limit. A running stack is reachable
// at once, so the limit is short.
func (s *S) stackUp(limit time.Duration, when string) {
	s.t.Helper()
	start := time.Now()
	for {
		fault := s.stackFault()
		if fault == "" {
			return
		}
		if time.Since(start) >= limit {
			s.stackEvidence()
			if when != "" {
				fault += " " + when
			}
			s.die("%s", fault)
		}
		time.Sleep(2 * time.Second)
	}
}

// stackFreeze: the stack frozen keeps its processes and stops answering;
// the daemon and its service list still answer at once; thawed, the same
// processes serve the page. False on a version without freezing.
func (s *S) stackFreeze() bool {
	s.t.Helper()
	if !s.has("freezing a stack", s.apiHas("stacks/site", func(v any) bool { return hasKey(v, "frozen") })) {
		return false
	}
	leader := s.out("machinectl show site -p Leader --value")
	st := s.post("stacks/site/freeze", `{}`, "the freeze was refused")
	if !bAt(st, "frozen") || !bAt(st, "running") {
		s.die("the stack is not frozen after a freeze: %s", pick(st, "frozen", "running"))
	}
	if s.out("systemctl show -p FreezerState --value site.scope") != "frozen" {
		s.die("the stack's scope is not frozen")
	}
	// No answer in 5 s, or Caddy's own error for a silent backend.
	ctx, cancel := context.WithTimeout(bg(), 5*time.Second)
	r, err := s.g.Web().Get(ctx, "site."+s.r.Domain, "/")
	cancel()
	if err == nil && r.Status/100 <= 3 && r.Status/100 >= 2 {
		s.die("the frozen stack still answers (%d)", r.Status)
	}
	t0 := time.Now()
	if !bAt(s.getJ("stacks/site"), "frozen") {
		s.die("the stack does not show as frozen")
	}
	if r, err := s.try("GET", "services", nil); err != nil || r.Status != 200 {
		s.die("the service list fails while a stack is frozen")
	}
	if d := time.Since(t0); d > 5*time.Second {
		s.die("the API took %ds with a frozen stack", int(d.Seconds()))
	}
	if s.code("POST", "system/power", `{"action":"reboot"}`) != 409 {
		s.die("a reboot was not refused with a frozen stack")
	}
	if bAt(s.post("stacks/site/thaw", `{}`, "the thaw was refused"), "frozen") {
		s.die("the stack is still frozen after a thaw")
	}
	// Thaw clears the service units cache, so this is a cold read of the
	// container's systemd and must succeed over D-Bus without falling back.
	svcs := s.getJ("services")
	if svc := find(svcs, "", "unit_name", "site-nginx.service"); sAt(svc, "active_state") != "active" || sAt(svc, "started_at") == "" {
		s.die("site-nginx.service is not active with started_at after thaw: %s", compact(svcs))
	}
	if fb := s.out(`journalctl -b -u homelab-daemon --no-pager -o cat | grep -F "over D-Bus failed" || true`); fb != "" {
		s.die("daemon fell back from D-Bus to systemctl: %s", fb)
	}
	if !s.serves("site", "/", "image-check") {
		s.die("the thawed stack does not serve its page")
	}
	if s.out("machinectl show site -p Leader --value") != leader {
		s.die("the stack restarted over the freeze")
	}
	return true
}

// stackFork: the stack moves onto a draft of its own name (a fork of its
// approved commit), a file saved in the draft arrives as an approved
// update, and the stack runs that commit after the update. A version from
// before forks has no such operation, and nothing is checked.
func (s *S) stackFork(rev string) {
	s.t.Helper()
	forks := func() (bool, error) {
		r, err := s.try("POST", "stacks/nope/fork", nil)
		if err != nil {
			return false, err
		}
		return r.Problem() == "unknown_stack", nil
	}
	if !s.has("a stack forked into a draft", forks) {
		return
	}
	d := s.post("stacks/site/fork", nil, "the fork was refused")
	if got := sAt(d, "forked_from") + " " + sAt(d, "forked_rev"); got != "git+file:///var/lib/stack-src/site "+rev {
		s.die("the draft does not record its origin: %s", pick(d, "forked_from", "forked_rev"))
	}
	r := s.call("PUT", "drafts/site", `{"changes":[{"path":"notes/fork.txt","content":"forked\n"}],"message":"Add a note"}`)
	if r.Status/100 != 2 {
		s.die("the save was refused: %s", r)
	}
	saved := sAt(parse(r.Body), "rev")
	st := s.getJ("stacks/site")
	if src := sAt(st, "source"); src != "git+file:///var/lib/homelab-daemon/drafts/site" {
		s.die("the stack's source is %s", src)
	}
	if a := sAt(st, "approved.rev"); a != saved {
		s.die("the saved commit %s is not approved: %s", saved, a)
	}
	s.siteUpdate(saved)
	s.ok("stack site forked into a draft; a saved file arrived as an update and runs (commit %.12s)", saved)
}

// siteUpdate updates stack site and waits until it runs the commit rev.
func (s *S) siteUpdate(rev string) {
	s.t.Helper()
	s.ask("POST", "stacks/site/update", nil, "update refused")
	start := time.Now()
	for {
		st, v, err := s.stack()
		var decErr *stackDecodeError
		if errors.As(err, &decErr) {
			s.die("GET /api/stacks/site: %v", err)
		}
		if err == nil {
			runs := false
			for _, g := range st.Generations {
				if g.ID == st.Generation && g.Rev == rev {
					runs = true
				}
			}
			if st.Running && st.Operation != nil && st.Operation.FinishedAt != nil && runs {
				break
			}
			if e := sAt(v, "operation.error"); e != "" {
				s.die("the update failed: %s", e)
			}
		}
		if time.Since(start) > 10*time.Minute {
			s.die("the stack did not run %s within 10 minutes", rev)
		}
		time.Sleep(5 * time.Second)
	}
}

// stackLongName: a stack name longer than the 12 characters its interface
// takes. The site's repo again, with its name and route host changed, under
// a name of 14 characters: the host side of its link is ve- and the first
// 12, nspawn makes the same name, and the stack serves its route. A name
// that agrees in those 12 is refused, site keeps ve-site, and the stack is
// removed again so the steps after see only site. A version from before
// long names refuses the name.
func (s *S) stackLongName(pool string) {
	s.t.Helper()
	const name, clash = "site-long-name", "site-long-namx"
	ifc := stacks.HostIface(name)
	dir := "/var/lib/stack-src/" + name
	s.must("rm -rf " + dir + " && cp -a /var/lib/stack-src/site " + dir + " && cd " + dir +
		` && sed -i 's/"site"/"` + name + `"/g' homelab-stack.json` +
		" && git -c user.name=check -c user.email=check@example.com commit -qam " + name)
	rev := s.must("git -C " + dir + " rev-parse HEAD")
	add := map[string]string{"name": name, "source": "git+file://" + dir}
	long := func() (bool, error) {
		r, err := s.try("POST", "stacks", add)
		if err != nil {
			return false, err
		}
		switch {
		case r.Status == 201:
			return true, nil
		case r.Problem() == "invalid_name":
			return false, nil
		}
		return false, fmt.Errorf("POST /api/stacks: %s", r)
	}
	if !s.has("a stack name longer than 12 characters", long) {
		return
	}
	s.put("stacks/"+name+"/variables/SITE_DIR", map[string]string{"value": pool + "/site"}, "variable refused")
	s.ask("POST", "stacks/"+name+"/approve", map[string]string{"rev": rev}, "approve refused")
	s.ask("POST", "stacks/"+name+"/start", nil, "start refused")
	addr := ""
	if !s.until(10*time.Minute, func() bool {
		v := s.getJ("stacks/" + name)
		if e := sAt(v, "operation.error"); e != "" {
			s.die("%s failed: %s", name, e)
		}
		addr = sAt(v, "address")
		return bAt(v, "running") && addr != "" && (at(v, "operation") == nil || at(v, "operation.finished_at") != nil)
	}) {
		s.die("%s did not start in 10 minutes", name)
	}
	gw := addr[:strings.LastIndex(addr, ".")] + ".1"
	if !strings.Contains(s.out("ip -4 -o addr show dev "+ifc), " "+gw+"/") {
		s.die("%s does not have the host's address %s: links %s", ifc, gw, s.out("ip -o link show type veth | cut -d: -f2"))
	}
	if !s.serves(name, "/", "image-check") {
		s.die("the route of %s is not served", name)
	}
	r := s.call("POST", "stacks", map[string]string{"name": clash, "source": "git+file://" + dir})
	if r.Status != 409 || r.Problem() != "iface_taken" {
		s.die("%s, which shares %s, was not refused: %s", clash, ifc, r)
	}
	if !s.test("ip link show dev ve-site") {
		s.die("site no longer has ve-site")
	}
	linked := s.stackLinks("site", name, addr)
	s.ask("POST", "stacks/"+name+"/stop", nil, "stop refused")
	if !s.until(2*time.Minute, func() bool {
		v := s.getJ("stacks/" + name)
		return !bAt(v, "running") && (at(v, "operation") == nil || at(v, "operation.finished_at") != nil)
	}) {
		s.die("%s did not stop", name)
	}
	s.ask("DELETE", "stacks/"+name, nil, "removal refused")
	if linked {
		if len(list(s.getJ("stacks/site"), "links")) != 0 {
			s.die("removing %s did not drop site's link to it", name)
		}
		if s.test("systemd-run -M site --pipe --wait -q /run/current-system/sw/bin/getent hosts " + name) {
			s.die("%s still resolves in site after removal", name)
		}
		s.ok("stack links: site reaches %s by name without a restart, reverse is refused, unlinked names do not resolve, and removing %s drops the link", name, name)
	}
	s.ok("stack %s runs on %s and serves its route; %s is refused, site keeps ve-site", name, ifc, clash)
}

// stackManifestV1 installs a stack at manifest version 1.0 with a declined
// grant and a disabled service, moves it to a second version 1.0 commit (with
// added grant reasons), and checks that no approval is asked and both choices
// hold after the update. It then checks legacyManifestRefused.
func (s *S) stackManifestV1() {
	s.t.Helper()
	hasV1 := func() (bool, error) {
		r, err := s.try(http.MethodGet, "stacks-manifest-schema", nil)
		if err != nil {
			return false, err
		}
		if r.Status == http.StatusNotFound {
			return false, nil
		}
		if r.Status/100 != 2 {
			return false, fmt.Errorf("GET /api/stacks-manifest-schema: %s", r)
		}
		return strings.HasPrefix(sAt(parse(r.Body), "x-minor"), "1."), nil
	}
	if !s.has("manifest version 1.0", hasV1) {
		return
	}

	const name = "v1check"
	const dir = "/var/lib/stack-src/" + name
	declinedKey := "route:v1extra." + s.r.Domain

	flake := func(body string) string {
		return `{
  outputs = _: {
    nixosModules.default =
      { pkgs, ... }:
      {
        services.nginx = {
          enable = true;
          virtualHosts.default = {
            default = true;
            listen = [{ addr = "0.0.0.0"; port = 8080; }];
            locations."/".extraConfig = "default_type text/html; return 200 '<p>` + body + `</p>';";
          };
        };
        systemd.services.aux = {
          wantedBy = [ "multi-user.target" ];
          serviceConfig.ExecStart = "${pkgs.coreutils}/bin/sleep infinity";
        };
      };
  };
}
`
	}
	v1Manifest := `{
  "$schema": "https://homelab-ngx.com/schema/stack-1.json",
  "version": "1.0",
  "name": "v1check",
  "nixpkgs": "nixos-unstable",
  "services": [
    { "unit": "nginx.service", "label": "Web", "required": true },
    { "unit": "aux.service", "label": "Aux" }
  ],
  "grants": {
    "routes": [
      { "host": "v1check", "port": 8080 },
      { "host": "v1extra", "port": 8080 }
    ]
  },
  "health": { "http": { "port": 8080, "path": "/" } }
}
`
	v1ManifestWithReasons := `{
  "$schema": "https://homelab-ngx.com/schema/stack-1.json",
  "version": "1.0",
  "name": "v1check",
  "nixpkgs": "nixos-unstable",
  "services": [
    { "unit": "nginx.service", "label": "Web", "required": true },
    { "unit": "aux.service", "label": "Aux" }
  ],
  "grants": {
    "routes": [
      { "host": "v1check", "port": 8080, "reason": "Main page." },
      { "host": "v1extra", "port": 8080, "reason": "Extra route." }
    ]
  },
  "health": { "http": { "port": 8080, "path": "/" } }
}
`
	s.must("rm -rf " + dir + " && mkdir -p " + dir)
	s.putData(dir+"/flake.nix", flake("v1check"))
	s.putData(dir+"/homelab-stack.json", v1Manifest)
	s.must("cd " + dir + " && git init -q && git add -A && git -c user.name=check -c user.email=check@example.com commit -qm v1-initial")
	rev1 := s.must("git -C " + dir + " rev-parse HEAD")

	s.ask("POST", "stacks", map[string]string{"name": name, "source": "git+file://" + dir}, "v1check install refused")
	s.ask("POST", "stacks/"+name+"/approve", map[string]any{
		"rev":      rev1,
		"disabled": []string{"aux.service"},
		"declined": []string{declinedKey},
	}, "v1check approve refused")
	s.ask("POST", "stacks/"+name+"/start", nil, "v1check start refused")
	if !s.until(10*time.Minute, func() bool {
		v := s.getJ("stacks/" + name)
		if e := sAt(v, "operation.error"); e != "" {
			s.die("%s v1.0 start failed: %s", name, e)
		}
		return bAt(v, "running") && nAt(v, "generation") == 1 && (at(v, "operation") == nil || at(v, "operation.finished_at") != nil)
	}) {
		s.die("%s did not start at v1.0 in 10 minutes", name)
	}
	if !s.serves(name, "/", "v1check") {
		s.die("%s main route is not served at v1.0", name)
	}
	if s.serves("v1extra", "/", "v1check") {
		s.die("%s declined route v1extra is served at v1.0", name)
	}
	if s.test("systemctl -M " + name + " is-active -q aux.service") {
		s.die("%s disabled service aux.service is active at v1.0", name)
	}

	// Move the repo to a second version 1.0 commit with the same grants and services.
	s.putData(dir+"/flake.nix", flake("v1check-2"))
	s.putData(dir+"/homelab-stack.json", v1ManifestWithReasons)
	s.must("cd " + dir + " && git -c user.name=check -c user.email=check@example.com commit -qam v1-reasons")
	rev2 := s.must("git -C " + dir + " rev-parse HEAD")

	s.ask("POST", "stacks/"+name+"/fetch", nil, "v1check fetch refused")
	st := s.getJ("stacks/" + name)
	if sAt(st, "approved.rev") != rev2 {
		s.die("%s asked for approval on 1.0 update: approved=%s fetched=%s new_grants=%s new_services=%s",
			name, sAt(st, "approved.rev"), sAt(st, "fetched.rev"), compact(at(st, "new_grants")), compact(at(st, "new_services")))
	}
	if len(list(st, "new_grants")) != 0 || len(list(st, "new_services")) != 0 {
		s.die("%s reported new grants or services on 1.0 update: %s", name, pick(st, "new_grants", "new_services"))
	}
	if sAt(st, "approved.manifest.version") != "1.0" {
		s.die("%s approved manifest version = %q, want 1.0", name, sAt(st, "approved.manifest.version"))
	}
	hasItem := func(xs []any, want string) bool {
		for _, x := range xs {
			if str(x) == want {
				return true
			}
		}
		return false
	}
	if !hasItem(list(st, "declined_grants"), declinedKey) {
		s.die("%s lost declined grant %s after fetch: %s", name, declinedKey, compact(at(st, "declined_grants")))
	}
	if !hasItem(list(st, "disabled_services"), "aux.service") {
		s.die("%s lost disabled service aux.service after fetch: %s", name, compact(at(st, "disabled_services")))
	}

	// Update directly without calling /approve; choices must hold on rev2.
	s.ask("POST", "stacks/"+name+"/update", nil, "v1check update refused")
	if !s.until(10*time.Minute, func() bool {
		v := s.getJ("stacks/" + name)
		if e := sAt(v, "operation.error"); e != "" {
			s.die("%s v1.0 update failed: %s", name, e)
		}
		if !bAt(v, "running") || (at(v, "operation") != nil && at(v, "operation.finished_at") == nil) {
			return false
		}
		cur := nAt(v, "generation")
		for _, g := range list(v, "generations") {
			if nAt(g, "id") == cur && sAt(g, "rev") == rev2 {
				return true
			}
		}
		return false
	}) {
		s.die("%s did not update to rev2 in 10 minutes", name)
	}
	if !s.serves(name, "/", "v1check-2") {
		s.die("%s main route is not serving updated content", name)
	}
	if s.serves("v1extra", "/", "v1check-2") {
		s.die("%s declined route v1extra is served after update", name)
	}
	if s.test("systemctl -M " + name + " is-active -q aux.service") {
		s.die("%s disabled service aux.service is active after update", name)
	}
	st = s.getJ("stacks/" + name)
	if !hasItem(list(st, "declined_grants"), declinedKey) || !hasItem(list(st, "disabled_services"), "aux.service") {
		s.die("%s lost choices after 1.0 update: %s", name, pick(st, "declined_grants", "disabled_services"))
	}

	// Clean up so later steps see only site.
	s.ask("POST", "stacks/"+name+"/stop", nil, "v1check stop refused")
	if !s.until(2*time.Minute, func() bool {
		v := s.getJ("stacks/" + name)
		return !bAt(v, "running") && (at(v, "operation") == nil || at(v, "operation.finished_at") != nil)
	}) {
		s.die("%s did not stop", name)
	}
	s.ask("DELETE", "stacks/"+name, nil, "v1check removal refused")
	s.must("rm -rf " + dir)
	s.ok("stack %s updated on manifest version 1.0 with no approval asked, keeping its declined grant and disabled service", name)

	s.legacyManifestRefused()
}

// legacyManifestRefused checks that a legacy integer manifest (version 15) is
// refused with invalid_manifest and a message naming homelab stacks migrate.
// On transition release 0.6.13, integer manifests are still accepted and the
// check is deferred to the upgraded version in step 10.
func (s *S) legacyManifestRefused() {
	s.t.Helper()
	const name = "legacycheck"
	const dir = "/var/lib/stack-src/" + name
	s.must("rm -rf " + dir + " && mkdir -p " + dir)
	s.putData(dir+"/flake.nix", "{ outputs = _: { nixosModules.default = _: {}; }; }\n")
	s.putData(dir+"/homelab-stack.json", `{"version":15,"name":"legacycheck","nixpkgs":"nixos-unstable","health":{"units":["app.service"]}}`+"\n")
	s.must("cd " + dir + " && git init -q && git add -A && git -c user.name=check -c user.email=check@example.com commit -qm v15")
	defer s.must("rm -rf " + dir)

	r := s.call(http.MethodPost, "stacks", map[string]string{"name": name, "source": "git+file://" + dir})
	if r.Status/100 == 2 {
		s.ask("DELETE", "stacks/"+name, nil, "legacycheck cleanup refused")
		s.has("legacy integer manifests refused", func() (bool, error) { return false, nil })
		return
	}
	if r.Problem() != "invalid_manifest" || !strings.Contains(sAt(parse(r.Body), "detail"), "homelab stacks migrate") {
		s.die("legacy manifest version 15 refusal = %s, want invalid_manifest naming homelab stacks migrate", r)
	}
	s.st.LegacyRefused = true
	s.ok("legacy integer manifest version 15 refused with migrate guidance")
}

// hasStackFolders is a probe for has: the API's source parts name a folder
// of the repo (nix's ?dir=). A version without /api/openapi.json has not.
func (s *S) hasStackFolders() (bool, error) {
	r, err := s.try(http.MethodGet, "openapi.json", nil)
	if err != nil {
		return false, err
	}
	if r.Status == http.StatusNotFound {
		return false, nil
	}
	if r.Status/100 != 2 {
		return false, fmt.Errorf("GET /api/openapi.json: %s", r)
	}
	return at(parse(r.Body), "components.schemas.Parts.properties.folder") != nil, nil
}

// stackFolders installs two stacks from two folders of one local repo
// (git+file://…?dir=stacks/a and ?dir=stacks/b); suba imports a module from
// shared/, outside its folder. One commit that changes only shared/ is an
// update for both: after a fetch each has it approved (no new grants or
// services) and waiting as a definition update, and the update builds it.
// It then removes both, restores them from the lock's entries, and checks
// that both come back from their folders and run the same commit.
func (s *S) stackFolders() {
	s.t.Helper()
	if !s.has("stacks in a folder of a repo", s.hasStackFolders) {
		return
	}
	const repo = "/var/lib/stack-src/mono"
	names := []string{"suba", "subb"}
	folder := map[string]string{"suba": "stacks/a", "subb": "stacks/b"}
	source := func(n string) string { return "git+file://" + repo + "?dir=" + folder[n] }
	manifest := func(n string) string {
		return `{
  "$schema": "https://homelab-ngx.com/schema/stack-1.json",
  "version": "1.0",
  "name": "` + n + `",
  "nixpkgs": "nixos-unstable",
  "services": [{ "unit": "nginx.service", "label": "Web", "required": true }],
  "grants": { "routes": [{ "host": "` + n + `", "port": 8080 }] },
  "health": { "http": { "port": 8080, "path": "/" } }
}
`
	}
	web := func(body string) string {
		return `{ ... }:
{
  services.nginx = {
    enable = true;
    virtualHosts.default = {
      default = true;
      listen = [{ addr = "0.0.0.0"; port = 8080; }];
      locations."/".extraConfig = "default_type text/html; return 200 '<p>` + body + `</p>';";
    };
  };
}
`
	}
	const commit = "git -c user.name=check -c user.email=check@example.com commit -q"
	stop := func(n string) {
		s.ask("POST", "stacks/"+n+"/stop", nil, n+" stop refused")
		if !s.until(2*time.Minute, func() bool {
			v := s.getJ("stacks/" + n)
			return !bAt(v, "running") && (at(v, "operation") == nil || at(v, "operation.finished_at") != nil)
		}) {
			s.die("%s did not stop", n)
		}
	}
	// runsRev waits until n runs a generation built from rev.
	runsRev := func(n, rev, what string) {
		if !s.until(10*time.Minute, func() bool {
			v := s.getJ("stacks/" + n)
			if e := sAt(v, "operation.error"); e != "" {
				s.die("%s %s failed: %s", n, what, e)
			}
			if !bAt(v, "running") || (at(v, "operation") != nil && at(v, "operation.finished_at") == nil) {
				return false
			}
			cur := nAt(v, "generation")
			for _, g := range list(v, "generations") {
				if nAt(g, "id") == cur && sAt(g, "rev") == rev {
					return true
				}
			}
			return false
		}) {
			s.die("%s did not run %s after its %s in 10 minutes: %s", n, rev, what,
				pick(s.getJ("stacks/"+n), "running", "generation", "operation"))
		}
	}

	s.must("rm -rf " + repo + " && mkdir -p " + repo + "/shared " + repo + "/stacks/a " + repo + "/stacks/b")
	s.putData(repo+"/shared/web.nix", web("suba-1"))
	s.putData(repo+"/stacks/a/flake.nix", "{\n  outputs = _: { nixosModules.default = import ../../shared/web.nix; };\n}\n")
	s.putData(repo+"/stacks/a/homelab-stack.json", manifest("suba"))
	s.putData(repo+"/stacks/b/flake.nix", "{\n  outputs = _: {\n    nixosModules.default =\n"+web("subb-1")+"    ;\n  };\n}\n")
	s.putData(repo+"/stacks/b/homelab-stack.json", manifest("subb"))
	s.must("cd " + repo + " && git init -q && git add -A && " + commit + "m folders-1")
	rev1 := s.must("git -C " + repo + " rev-parse HEAD")

	for _, n := range names {
		st := s.post("stacks", map[string]string{"name": n, "source": source(n)}, n+" install from "+folder[n]+" refused")
		if sAt(st, "fetched.rev") != rev1 {
			s.die("%s fetched %s from %s, want %s", n, sAt(st, "fetched.rev"), source(n), rev1)
		}
		if sAt(st, "source_parts.folder") != folder[n] {
			s.die("%s source_parts = %s, want folder %s", n, compact(at(st, "source_parts")), folder[n])
		}
		s.ask("POST", "stacks/"+n+"/approve", map[string]any{"rev": rev1}, n+" approve refused")
		// A restore starts the stacks that start at boot, and a new stack
		// does not until the operator turns it on.
		s.ask("PATCH", "stacks/"+n, map[string]bool{"autostart": true}, n+" start at boot refused")
		s.ask("POST", "stacks/"+n+"/start", nil, n+" start refused")
	}
	for _, n := range names {
		runsRev(n, rev1, "start")
		if !s.serves(n, "/", n+"-1") {
			s.die("%s does not serve its page from %s", n, folder[n])
		}
	}

	// One commit that changes only shared/, outside both folders.
	s.putData(repo+"/shared/web.nix", web("suba-2"))
	s.must("cd " + repo + " && " + commit + "am shared-2")
	rev2 := s.must("git -C " + repo + " rev-parse HEAD")
	for _, n := range names {
		s.ask("POST", "stacks/"+n+"/fetch", nil, n+" fetch refused")
		st := s.getJ("stacks/" + n)
		if sAt(st, "fetched.rev") != rev2 || sAt(st, "approved.rev") != rev2 {
			s.die("%s after a commit outside its folder: fetched=%s approved=%s, want %s for both",
				n, sAt(st, "fetched.rev"), sAt(st, "approved.rev"), rev2)
		}
		if sAt(st, "update_state") != "commits_available" || !contains(list(st, "update_reasons"), "definition") {
			s.die("%s offers no update for %s: %s", n, rev2, pick(st, "update_state", "update_reasons"))
		}
	}
	for _, n := range names {
		s.ask("POST", "stacks/"+n+"/update", nil, n+" update refused")
		runsRev(n, rev2, "update")
	}
	if !s.serves("suba", "/", "suba-2") {
		s.die("suba does not serve the changed module from shared/ after its update")
	}
	if !s.serves("subb", "/", "subb-1") {
		s.die("subb does not serve its page after its update")
	}

	// The lock's entries, before a removal rewrites it.
	var entries []any
	for _, e := range list(s.getJ("stacks-lock"), "stacks") {
		n := sAt(e, "name")
		if folder[n] == "" {
			continue
		}
		if sAt(e, "rev") != rev2 || !strings.Contains(sAt(e, "source"), "dir="+folder[n]) || !strings.Contains(sAt(e, "url"), "dir="+folder[n]) {
			s.die("the lock's entry for %s does not name %s at %s: %s", n, folder[n], rev2, pick(e, "source", "url", "rev"))
		}
		entries = append(entries, e)
	}
	if len(entries) != len(names) {
		s.die("the lock has %d of %v", len(entries), names)
	}
	version := nAt(s.getJ("stacks-lock"), "version")
	for _, n := range names {
		stop(n)
		s.ask("DELETE", "stacks/"+n, nil, n+" removal refused")
		if c := s.code(http.MethodGet, "stacks/"+n, nil); c != http.StatusNotFound {
			s.die("GET /api/stacks/%s after removal = %d, want 404", n, c)
		}
	}
	res := s.post("stacks-lock/restore", map[string]any{"version": int(version), "stacks": entries}, "restoring the folder stacks refused")
	for _, n := range names {
		if !contains(list(res, "restored"), n) {
			s.die("the restore did not bring back %s: %s", n, compact(res))
		}
	}
	for _, n := range names {
		// Both start at boot, so the restore starts them.
		runsRev(n, rev2, "restore")
		if st := s.getJ("stacks/" + n); sAt(st, "source_parts.folder") != folder[n] || sAt(st, "approved.rev") != rev2 {
			s.die("%s after the restore: %s", n, pick(st, "source", "source_parts", "approved"))
		}
	}
	if !s.serves("suba", "/", "suba-2") || !s.serves("subb", "/", "subb-1") {
		s.die("the restored folder stacks do not serve their pages")
	}

	// Clean up so later steps see only site.
	for _, n := range names {
		stop(n)
		s.ask("DELETE", "stacks/"+n, nil, n+" removal refused")
	}
	s.must("rm -rf " + repo)
	s.st.StackFolders = true
	s.ok("two stacks installed from two folders of one repo, one importing a module outside its folder; one commit there was an update for both, and both came back from the lock")
}

// stackEnabledLive exercises a later service toggle (with manifest dependency
// cascade) and a live route decline/re-approval on a running stack through
// POST /stacks/{name}/enabled/check and PUT /stacks/{name}/enabled.
func (s *S) stackEnabledLive() {
	s.t.Helper()
	if !s.has("unified stack enabled-state endpoint", s.answers(http.StatusOK, http.MethodPost, "stacks/site/enabled/check", map[string]any{})) {
		return
	}

	const name = "enlive"
	const dir = "/var/lib/stack-src/" + name
	extraKey := "route:enextra." + s.r.Domain

	flake := `{
  outputs = _: {
    nixosModules.default =
      { pkgs, ... }:
      {
        services.nginx = {
          enable = true;
          virtualHosts.default = {
            default = true;
            listen = [{ addr = "0.0.0.0"; port = 8080; }];
            locations."/".extraConfig = "default_type text/html; return 200 '<p>enlive</p>';";
          };
        };
        systemd.services.aux = {
          wantedBy = [ "multi-user.target" ];
          serviceConfig.ExecStart = "${pkgs.coreutils}/bin/sleep infinity";
        };
        systemd.services.worker = {
          wantedBy = [ "multi-user.target" ];
          serviceConfig.ExecStart = "${pkgs.coreutils}/bin/sleep infinity";
        };
      };
  };
}
`
	manifest := `{
  "$schema": "https://homelab-ngx.com/schema/stack-1.json",
  "version": "1.0",
  "name": "enlive",
  "nixpkgs": "nixos-unstable",
  "services": [
    { "unit": "nginx.service", "label": "Web", "required": true },
    { "unit": "aux.service", "label": "Aux" },
    { "unit": "worker.service", "label": "Worker", "needs": ["aux.service"] }
  ],
  "grants": {
    "routes": [
      { "host": "enlive", "port": 8080 },
      { "host": "enextra", "port": 8080 }
    ]
  },
  "health": { "http": { "port": 8080, "path": "/" } }
}
`
	s.must("rm -rf " + dir + " && mkdir -p " + dir)
	defer s.must("rm -rf " + dir)
	s.putData(dir+"/flake.nix", flake)
	s.putData(dir+"/homelab-stack.json", manifest)
	s.must("cd " + dir + " && git init -q && git add -A && git -c user.name=check -c user.email=check@example.com commit -qm enlive-initial")
	rev := s.must("git -C " + dir + " rev-parse HEAD")

	s.ask("POST", "stacks", map[string]string{"name": name, "source": "git+file://" + dir}, "enlive install refused")
	s.ask("POST", "stacks/"+name+"/approve", map[string]any{"rev": rev}, "enlive approve refused")
	s.ask("POST", "stacks/"+name+"/start", nil, "enlive start refused")
	if !s.until(10*time.Minute, func() bool {
		v := s.getJ("stacks/" + name)
		if e := sAt(v, "operation.error"); e != "" {
			s.die("%s start failed: %s", name, e)
		}
		return bAt(v, "running") && nAt(v, "generation") == 1 && (at(v, "operation") == nil || at(v, "operation.finished_at") != nil)
	}) {
		s.die("%s did not start in 10 minutes", name)
	}
	if !s.until(15*time.Second, func() bool { return s.serves(name, "/", "enlive") && s.serves("enextra", "/", "enlive") }) {
		s.die("%s routes are not both served after start", name)
	}
	if !s.test("systemctl -M "+name+" is-active -q aux.service") || !s.test("systemctl -M "+name+" is-active -q worker.service") {
		s.die("%s aux.service and worker.service are not both active after start", name)
	}

	hasItem := func(xs []any, want string) bool {
		for _, x := range xs {
			if str(x) == want {
				return true
			}
		}
		return false
	}

	// 1. Later toggle on a running stack: check + apply disabling aux cascades to worker.
	chkOff := s.post("stacks/"+name+"/enabled/check", map[string]any{
		"toggle": map[string]any{"service": "aux.service", "on": false},
	}, "enlive disable check refused")
	if !hasItem(list(chkOff, "disabled"), "aux.service") || !hasItem(list(chkOff, "disabled"), "worker.service") || !hasItem(list(chkOff, "switched"), "worker.service") {
		s.die("%s disable check = %s, want aux+worker disabled and worker switched", name, compact(chkOff))
	}
	s.put("stacks/"+name+"/enabled", map[string]any{"disabled": []string{"aux.service", "worker.service"}}, "enlive disable refused")
	if s.test("systemctl -M "+name+" is-active -q aux.service") || s.test("systemctl -M "+name+" is-active -q worker.service") {
		s.die("%s aux.service or worker.service is still active after disable", name)
	}

	// 2. Later toggle on a running stack: check + apply enabling worker cascades to aux.
	chkOn := s.post("stacks/"+name+"/enabled/check", map[string]any{
		"toggle": map[string]any{"service": "worker.service", "on": true},
	}, "enlive enable check refused")
	if len(list(chkOn, "disabled")) != 0 || !hasItem(list(chkOn, "switched"), "aux.service") {
		s.die("%s enable check = %s, want empty disabled and aux switched", name, compact(chkOn))
	}
	s.put("stacks/"+name+"/enabled", map[string]any{"disabled": []string{}}, "enlive enable refused")
	s.must("systemctl -M " + name + " start aux.service worker.service")
	if !s.test("systemctl -M "+name+" is-active -q aux.service") || !s.test("systemctl -M "+name+" is-active -q worker.service") {
		s.die("%s aux.service or worker.service did not start after re-enable", name)
	}

	// 3. Live decline and re-approval of a route without container restart.
	leader := s.out("machinectl show " + name + " -p Leader --value")
	s.put("stacks/"+name+"/enabled", map[string]any{"declined": []string{extraKey}}, "enlive route decline refused")
	if !s.until(15*time.Second, func() bool { return !s.serves("enextra", "/", "enlive") }) {
		s.die("%s declined route enextra is still served", name)
	}
	if !s.serves(name, "/", "enlive") {
		s.die("%s main route stopped serving when enextra was declined", name)
	}
	if got := s.out("machinectl show " + name + " -p Leader --value"); got != leader {
		s.die("%s container restarted on live route decline: leader %s -> %s", name, leader, got)
	}

	s.put("stacks/"+name+"/enabled", map[string]any{"declined": []string{}}, "enlive route re-approve refused")
	if !s.until(15*time.Second, func() bool { return s.serves("enextra", "/", "enlive") }) {
		s.die("%s re-approved route enextra did not come back", name)
	}
	if got := s.out("machinectl show " + name + " -p Leader --value"); got != leader {
		s.die("%s container restarted on live route re-approve: leader %s -> %s", name, leader, got)
	}

	// Clean up so later steps see only site.
	s.ask("POST", "stacks/"+name+"/stop", nil, "enlive stop refused")
	if !s.until(2*time.Minute, func() bool {
		v := s.getJ("stacks/" + name)
		return !bAt(v, "running") && (at(v, "operation") == nil || at(v, "operation.finished_at") != nil)
	}) {
		s.die("%s did not stop", name)
	}
	s.ask("DELETE", "stacks/"+name, nil, "enlive removal refused")
	s.st.EnabledLive = true
	s.ok("stack %s toggled services with cascade and declined/re-approved a route live without restart", name)
}

// stackLinks checks one-way stack links and live name resolution between two
// running stacks without restarting either container.
func (s *S) stackLinks(client, target, targetAddr string) bool {
	s.t.Helper()
	if !s.has("stack links", s.apiHas("stacks/"+client, func(v any) bool { return hasKey(v, "links") })) {
		return false
	}
	clientV := s.getJ("stacks/" + client)
	clientAddr := sAt(clientV, "address")
	clientGw := clientAddr[:strings.LastIndex(clientAddr, ".")] + ".1"
	clientLeader := s.out("machinectl show " + client + " -p Leader --value")
	targetLeader := s.out("machinectl show " + target + " -p Leader --value")
	if clientAddr == "" || clientLeader == "" || targetLeader == "" {
		s.die("missing address or leader for %s or %s", client, target)
	}
	// Before linking: target's name does not resolve and traffic is refused;
	// "host" resolves to client's gateway.
	if s.test("systemd-run -M " + client + " --pipe --wait -q /run/current-system/sw/bin/getent hosts " + target) {
		s.die("unlinked stack %s resolved inside %s", target, client)
	}
	if s.test(fmt.Sprintf("nsenter -t %s -n curl -sf --max-time 3 http://%s:8080/ >/dev/null", clientLeader, targetAddr)) {
		s.die("unlinked %s reached %s:%s", client, target, targetAddr)
	}
	if got := s.out("systemd-run -M " + client + " --pipe --wait -q /run/current-system/sw/bin/getent hosts host"); !strings.HasPrefix(got, clientGw+" ") {
		s.die("host inside %s resolved to %q, want %s", client, got, clientGw)
	}
	// Link client -> target live, with no restart.
	// Releases before 0.6.1 use PUT /stacks/{name}/links instead of POST.
	if r := s.call(http.MethodPost, "stacks/"+client+"/links", map[string]any{"target": target}); r.Status/100 != 2 {
		if (r.Status == http.StatusNotFound || r.Status == http.StatusMethodNotAllowed) && s.running != s.r.Latest {
			s.put("stacks/"+client+"/links", map[string]any{"links": []string{target}}, "linking stacks refused")
		} else {
			s.die("linking stacks refused: %s", r)
		}
	}
	// systemd-resolved throttles stat("/etc/hosts") to once every 5s, so poll
	// briefly after an earlier negative lookup.
	resolved := ""
	if !s.until(15*time.Second, func() bool {
		resolved = s.out("systemd-run -M " + client + " --pipe --wait -q /run/current-system/sw/bin/getent hosts " + target)
		return strings.HasPrefix(resolved, targetAddr+" ")
	}) {
		s.die("%s inside %s resolved to %q without a restart, want %s (hosts: %q)", target, client, resolved, targetAddr,
			s.out("cat /var/lib/homelab/appdata/stacks/"+client+"/net/hosts"))
	}
	body := s.out(fmt.Sprintf("nsenter -t %s -n curl -sf --max-time 5 --resolve %s:8080:%s http://%s:8080/", clientLeader, target, targetAddr, target))
	if !strings.Contains(body, "image-check") {
		s.die("%s could not reach http://%s:8080/ after linking: %q", client, target, body)
	}
	// One-way: target cannot resolve or reach client.
	if s.test("systemd-run -M " + target + " --pipe --wait -q /run/current-system/sw/bin/getent hosts " + client) {
		s.die("reverse: unlinked %s resolved inside %s", client, target)
	}
	if s.test(fmt.Sprintf("nsenter -t %s -n curl -sf --max-time 3 http://%s:8080/ >/dev/null", targetLeader, clientAddr)) {
		s.die("reverse: %s reached %s without a link", target, client)
	}
	return true
}

// stackRace: systemd-networkd reading its configuration again leaves the
// stack's link alone. The daemon gives ve-site its address, and networkd
// also has a file for ve-* links, so a reconfigure takes the address off:
// the first change to the host's settings after a boot does one. Checked
// with the stack running, and with reloads going on while it starts. Only
// on the version under test: a release before cannot be fixed by this run.
func (s *S) stackRace() {
	s.t.Helper()
	// What a change to the host settings runs. The first one after a boot
	// makes networkd configure every link again; later ones do not.
	if !s.test("systemd-confext refresh --always-refresh=yes && networkctl reload") {
		s.die("confext refresh and networkctl reload refused")
	}
	time.Sleep(3 * time.Second)
	s.stackUp(0, "after the host's settings were applied as a change does")
	if !s.test("networkctl reconfigure ve-site") {
		s.die("networkctl reconfigure refused")
	}
	time.Sleep(3 * time.Second)
	s.stackUp(0, "after systemd-networkd reconfigured the link")
	s.ask("POST", "stacks/site/stop", nil, "stop refused")
	if !s.until(180*time.Second, s.stopped) {
		s.die("the stack did not stop in 3 minutes")
	}
	racer := make(chan struct{})
	go func() {
		defer close(racer)
		_, _ = s.g.Run(bg(), "for _ in $(seq 1 60); do networkctl reload; networkctl reconfigure ve-site 2>/dev/null; sleep 0.5; done", nil)
	}()
	s.ask("POST", "stacks/site/start", nil, "start refused")
	s.stackRunning(300 * time.Second)
	<-racer
	time.Sleep(3 * time.Second)
	s.stackUp(0, "after systemd-networkd reloads during its start")
}

// hasSMTPRelay reports whether the running image includes opensmtpd and the
// daemon API exposes the smtp host-settings section.
func (s *S) hasSMTPRelay() func() (bool, error) {
	return func() (bool, error) {
		ok, err := s.probe("test -x /usr/bin/smtpd")()
		if err != nil || !ok {
			return ok, err
		}
		return s.apiHas("host-settings", func(v any) bool { return hasKey(v, "smtp") })()
	}
}

// testSMTPRelay checks outbound mail relay from the host and across a stack's
// veth boundary using a temporary socket-activated SMTP sink on 127.0.0.1:2525,
// then leaves the authenticated STARTTLS relay configuration active.
func (s *S) testSMTPRelay() {
	s.t.Helper()
	if s.st.SMTPRelay {
		return
	}
	if !s.has("host SMTP relay", s.hasSMTPRelay()) {
		return
	}
	const sinkScript = `#!/bin/bash
set -u
printf '220 check-sink ESMTP\r\n'
in_data=0
msg=""
while IFS= read -r line; do
  line="${line%$'\r'}"
  if ((in_data)); then
    if [[ "$line" == "." ]]; then
      in_data=0
      printf '%s---\n' "$msg" >> /run/check-smtp-received.txt
      msg=""
      printf '250 OK\r\n'
    else
      msg+="${line}"$'\n'
    fi
    continue
  fi
  upper="${line^^}"
  case "$upper" in
    EHLO*|HELO*) printf '250 check-sink\r\n' ;;
    MAIL\ FROM:*|RCPT\ TO:*|RSET*|NOOP*) printf '250 OK\r\n' ;;
    DATA*) in_data=1; msg=""; printf '354 End data\r\n' ;;
    QUIT*) printf '221 Bye\r\n'; break ;;
    *) printf '250 OK\r\n' ;;
  esac
done
`
	s.putData("/run/check-smtp-sink.sh", sinkScript)
	s.putData("/run/systemd/system/check-smtp-sink.socket", "[Socket]\nListenStream=127.0.0.1:2525\nAccept=yes\nTriggerLimitIntervalSec=0\n")
	s.putData("/run/systemd/system/check-smtp-sink@.service", "[Unit]\nDescription=Temporary SMTP sink for imagecheck\nStartLimitIntervalSec=0\n\n[Service]\nType=simple\nStandardInput=socket\nStandardOutput=socket\nStandardError=journal\nExecStart=/bin/bash /run/check-smtp-sink.sh\n")
	s.must("rm -f /run/check-smtp-received.txt && systemctl daemon-reload && systemctl start check-smtp-sink.socket")
	cleanupSink := func() {
		s.must("systemctl stop check-smtp-sink.socket && rm -f /run/systemd/system/check-smtp-sink.socket '/run/systemd/system/check-smtp-sink@.service' /run/check-smtp-sink.sh /run/check-smtp-received.txt && systemctl daemon-reload")
	}

	s.put("host-settings/smtp", map[string]any{"enabled": true, "host": "127.0.0.1", "port": 2525, "tls": "none"}, "smtp plaintext refused")
	if errs := list(s.getJ("host-settings"), "applied.errors"); len(errs) > 0 {
		cleanupSink()
		s.die("smtp plaintext apply errors: %s", compact(errs))
	}
	if !s.test("systemctl is-active -q homelab-smtpd.service") {
		cleanupSink()
		s.die("homelab-smtpd.service is not active for local sink test")
	}

	s.must(`printf 'From: <host@example.test>\r\nTo: <dest@example.test>\r\nSubject: probe\r\n\r\nhost-relay-probe\r\n' | curl --silent --show-error --max-time 10 --url smtp://127.0.0.1:25 --mail-from host@example.test --mail-rcpt dest@example.test --upload-file -`)
	if !s.until(15*time.Second, func() bool { return s.test("grep -qF host-relay-probe /run/check-smtp-received.txt") }) {
		cleanupSink()
		s.die("host mail did not reach the temporary SMTP sink through homelab-smtpd")
	}

	leader := s.out("machinectl show site -p Leader --value")
	gw := ""
	for _, l := range lines(s.out("ip -4 -o addr show dev " + stacks.HostIface("site"))) {
		f := strings.Fields(l)
		if len(f) >= 4 && strings.HasPrefix(f[3], "10.99.") {
			gw = strings.Split(f[3], "/")[0]
			break
		}
	}
	if leader == "" || gw == "" {
		cleanupSink()
		s.die("no leader or gateway address for site stack")
	}
	sendFromSite := func(tag string, maxSec int, verbose bool) string {
		vflag := ""
		if verbose {
			vflag = "-v "
		}
		return fmt.Sprintf(`printf 'From: <stack@example.test>\r\nTo: <dest@example.test>\r\nSubject: stack\r\n\r\n%s\r\n' | nsenter -t %s -n curl %s--silent --show-error --max-time %d --url smtp://%s:25 --mail-from stack@example.test --mail-rcpt dest@example.test --upload-file -`, tag, leader, vflag, maxSec, gw)
	}
	if s.test(sendFromSite("blocked-probe", 5, false)) {
		cleanupSink()
		s.die("stack site reached host port 25 without an egress grant")
	}

	// Open port 25 temporarily on site's veth input hook (matching an egress grant to host:25).
	s.must(`nft insert rule inet homelab_stack_site input iifname "ve-site" tcp dport 25 accept`)
	r := s.sh(sendFromSite("stack-relay-probe", 15, true))
	if r.Code != 0 {
		s.note("smtp stack failure evidence:\n%s", s.out(
			`ss -tlnp 'sport = :25'; echo '=== RESOLV ==='; ls -la /etc/resolv.conf; cat /etc/resolv.conf; `+
				`echo '=== RESOLVECTL ==='; timeout 6 resolvectl query 10.99.0.2 2>&1 || true; `+
				`echo '=== SITE NFT ==='; nft -a list table inet homelab_stack_site; `+
				`echo '=== HOST NFT ==='; nft list table inet homelab_host; `+
				`echo '=== SMTPD CONF ==='; cat /var/lib/homelab/smtp/smtpd.conf; `+
				`echo '=== SMTPD LOG ==='; journalctl -b -u homelab-smtpd --no-pager -n 20`))
	}
	h := s.out(`nft -a list chain inet homelab_stack_site input | awk '/tcp dport 25 accept/ {print $NF; exit}'`)
	if h != "" {
		s.must("nft delete rule inet homelab_stack_site input handle " + h)
	}
	if r.Code != 0 {
		cleanupSink()
		s.die("stack site failed to send to %s:25 with egress permitted (exit %d): %s", gw, r.Code, strings.TrimSpace(r.Stderr))
	}
	if !s.until(15*time.Second, func() bool { return s.test("grep -qF stack-relay-probe /run/check-smtp-received.txt") }) {
		cleanupSink()
		s.die("stack mail did not reach the temporary SMTP sink through homelab-smtpd")
	}
	cleanupSink()

	s.put("host-settings/smtp", map[string]any{
		"enabled": true, "host": "smtp.example.net", "port": 587, "tls": "starttls",
		"username": "apikey", "password": "check-smtp-secret",
	}, "smtp relay refused")
	raw := string(s.get("host-settings"))
	if strings.Contains(raw, "check-smtp-secret") {
		s.die("GET /api/host-settings leaked the SMTP password")
	}
	if !bAt(parse([]byte(raw)), "smtp.password_set") {
		s.die("smtp.password_set is false after saving password")
	}
	if perm := s.out("stat -c '%a:%G' /var/lib/homelab/smtp/secrets"); perm != "640:smtpd" {
		s.die("/var/lib/homelab/smtp/secrets permissions = %s, want 640:smtpd", perm)
	}
	s.st.SMTPRelay = true
}

func (s *S) hasTunnelStatus() func() (bool, error) {
	return s.answers(200, "GET", "host-settings/tunnel/status", "")
}

func (s *S) testTunnelStatus() {
	s.t.Helper()
	st := s.getJ("host-settings/tunnel/status")
	if got := sAt(st, "state"); got != "starting" && got != "down" && got != "degraded" && got != "connected" {
		s.die("tunnel status state = %q (%s)", got, compact(st))
	}
	routes := list(st, "routes")
	if len(routes) != 1 || sAt(routes[0], "hostname") != "site.example.net" || sAt(routes[0], "dns") != "manual" {
		s.die("tunnel status routes = %s", compact(st))
	}
	if bAt(routes[0], "no_target") {
		s.die("tunnel route for installed stack site flagged no_target: %s", compact(st))
	}
	// Logs viewer includes homelab-cloudflared once the tunnel is configured.
	lvc := s.getJ("log-viewer-config")
	if find(lvc, "units", "id", "homelab-cloudflared") == nil {
		s.die("homelab-cloudflared missing from log-viewer-config: %s", compact(lvc))
	}
	// Stopping homelab-cloudflared flips status to down and Settings tile to bad.
	s.must("systemctl stop homelab-cloudflared.service")
	down := s.getJ("host-settings/tunnel/status")
	if got := sAt(down, "state"); got != "down" {
		s.die("after stop: tunnel status state = %q, want down (%s)", got, compact(down))
	}
	tiles := s.getJ("settings/status")
	if got := sAt(tiles, "tiles.tunnel.state"); got != "bad" {
		s.die("after stop: tunnel tile = %q, want bad (%s)", got, compact(tiles))
	}
	// Restart brings the unit back and cancel login answers idle.
	s.post("host-settings/tunnel/restart", `{}`, "tunnel restart refused")
	cancel := s.post("host-settings/tunnel/login/cancel", `{}`, "tunnel login cancel refused")
	if got := sAt(cancel, "state"); got != "idle" {
		s.die("tunnel login cancel state = %q, want idle", got)
	}
}

// testSigninGate checks the host OIDC sign-in gate (oauth2-proxy + Caddy
// forward-auth) offline on the VM: local OIDC discovery over tls internal via
// bound /etc/hosts, unauthenticated 302 redirect to signin.<domain>/oauth2/start,
// bypass path, stripping of forged X-Forwarded-* headers, and fail-closed 5xx
// when the gate is stopped.
func (s *S) testSigninGate() {
	s.t.Helper()
	if s.st.SigninGate {
		return
	}
	if !s.has("host sign-in gate", s.apiHas("host-settings", func(v any) bool { return hasKey(v, "signin") })) {
		return
	}
	pool := s.st.Pool
	domain := s.r.Domain
	idpHost := "idp." + domain
	gatedHost := "gated." + domain
	signinHost := "signin." + domain

	siteRoute := find(s.getJ("routes"), "", "host", "site."+domain)
	if siteRoute == nil {
		s.die("site route missing before sign-in gate check")
	}
	port := int(nAt(siteRoute, "port"))

	// Serve a minimal static OIDC discovery document + JWKS and a bypass path
	// from stack site's nginx so oauth2-proxy completes discovery offline.
	s.must("mkdir -p " + pool + "/site/.well-known " + pool + "/site/bypass")
	oidcDoc := fmt.Sprintf(
		`{"issuer":"https://%s","authorization_endpoint":"https://%s/authorize","token_endpoint":"https://%s/token","jwks_uri":"https://%s/jwks.json","response_types_supported":["code"],"subject_types_supported":["public"],"id_token_signing_alg_values_supported":["RS256"]}`,
		idpHost, idpHost, idpHost, idpHost,
	)
	s.putData(pool+"/site/.well-known/openid-configuration", oidcDoc)
	s.putData(pool+"/site/jwks.json", `{"keys":[]}`)
	s.putData(pool+"/site/bypass/ping", "bypass-ok")
	s.must("chmod -R a+rX " + pool + "/site/.well-known " + pool + "/site/bypass " + pool + "/site/jwks.json")

	idpRoute := s.post("routes", map[string]any{
		"label":  "idp",
		"domain": domain,
		"stack":  "site",
		"port":   port,
	}, "idp route refused")
	idpID := int64(nAt(idpRoute, "id"))

	if !s.until(15*time.Second, func() bool {
		return s.test(fmt.Sprintf("curl -sk --resolve %s:443:127.0.0.1 https://%s/.well-known/openid-configuration | grep -qF %q", idpHost, idpHost, "https://"+idpHost))
	}) {
		s.die("local OIDC discovery endpoint %s did not answer through Caddy", idpHost)
	}

	s.put("host-settings/signin", map[string]any{
		"provider_route_id": idpID,
		"client_id":         "check-client",
		"client_secret":     "check-secret",
	}, "signin settings refused")
	if errs := list(s.getJ("host-settings"), "applied.errors"); len(errs) > 0 {
		s.die("signin apply errors: %s", compact(errs))
	}

	gatedRoute := s.post("routes", map[string]any{
		"label":          "gated",
		"domain":         domain,
		"stack":          "site",
		"port":           port,
		"require_signin": true,
		"signin_bypass":  "^/bypass(/|$)",
	}, "gated route refused")
	gatedID := int64(nAt(gatedRoute, "id"))

	hs := s.getJ("host-settings")
	if !bAt(hs, "signin.enabled") || !bAt(hs, "signin.client_secret_set") {
		s.die("signin settings not active: %s", compact(at(hs, "signin")))
	}
	if strings.Contains(compact(hs), "check-secret") {
		s.die("signin client secret leaked in GET /host-settings")
	}
	wantCB := "https://" + signinHost + "/oauth2/callback"
	if !strings.Contains(compact(at(hs, "signin.callback_urls")), wantCB) {
		s.die("callback_urls missing %s: %s", wantCB, compact(at(hs, "signin")))
	}

	// oauth2-proxy must start from rendered config, resolve idp.<domain> via
	// its bound /etc/hosts to local Caddy, trust Caddy's local root CA, and
	// pass /ready.
	if !s.until(30*time.Second, func() bool {
		return s.test("systemctl is-active -q homelab-signin.service && curl -sf http://127.0.0.1:4180/ready >/dev/null")
	}) {
		s.note("homelab-signin diagnostics:\n%s", s.out(
			"systemctl status homelab-signin.service --no-pager || true; "+
				"echo '=== JOURNAL ==='; journalctl -b -u homelab-signin.service --no-pager -n 40; "+
				"echo '=== CONFIG ==='; cat /var/lib/homelab/signin/config.cfg || true; "+
				"echo '=== HOSTS ==='; cat /var/lib/homelab/signin/hosts || true; "+
				"echo '=== ROUTES ==='; cat /var/lib/homelab-stack-routes/domain_"+domain+"_routes.caddy || true"))
		s.die("homelab-signin.service did not become ready")
	}
	if st := sAt(s.getJ("host-settings/signin/status"), "state"); st != "running" {
		s.die("signin status = %q, want running", st)
	}

	// 1. Unauthenticated request redirects to https://signin.<domain>/oauth2/start?rd=...
	redirOut := strings.TrimSpace(s.must(fmt.Sprintf("curl -sk --resolve %s:443:127.0.0.1 -o /dev/null -w '%%{http_code} %%{redirect_url}' 'https://%s/hello?a=1'", gatedHost, gatedHost)))
	if !strings.HasPrefix(redirOut, "302 https://"+signinHost+"/oauth2/start?rd=") {
		s.die("unauthenticated request to %s did not redirect to %s/oauth2/start: %q", gatedHost, signinHost, redirOut)
	}
	startOut := strings.TrimSpace(s.must(fmt.Sprintf("curl -sk --resolve %s:443:127.0.0.1 -o /dev/null -w '%%{http_code} %%{redirect_url}' 'https://%s/oauth2/start?rd=https://%s/'", signinHost, signinHost, gatedHost)))
	if !strings.HasPrefix(startOut, "302 https://"+idpHost+"/authorize?") {
		s.die("signin start did not redirect to OIDC provider: %q", startOut)
	}

	// 2. Bypass path reaches the app directly.
	bypassResp := s.must(fmt.Sprintf("curl -sk --resolve %s:443:127.0.0.1 -w '\\n%%{http_code}' https://%s/bypass/ping", gatedHost, gatedHost))
	if !strings.Contains(bypassResp, "bypass-ok") || !strings.HasSuffix(strings.TrimSpace(bypassResp), "200") {
		s.die("bypass path failed: %q", bypassResp)
	}

	// 3. Forged X-Forwarded-User/Email/Groups from the client never reach the app.
	leader := s.out("machinectl show site -p Leader --value")
	if leader == "" {
		s.die("no leader PID for stack site")
	}
	s.must("systemctl -M site stop nginx.service")
	s.must(fmt.Sprintf(
		`systemd-run --unit=check-header-echo -- nsenter -t %s -n /usr/bin/caddy respond --listen 0.0.0.0:%d --body 'u={http.request.header.X-Forwarded-User};e={http.request.header.X-Forwarded-Email};g={http.request.header.X-Forwarded-Groups}'`,
		leader, port,
	))
	var echoBody string
	echoOK := s.until(10*time.Second, func() bool {
		r := s.sh(fmt.Sprintf(
			"curl -sk --resolve %s:443:127.0.0.1 -H 'X-Forwarded-User: forged-admin' -H 'X-Forwarded-Email: forged@example.com' -H 'X-Forwarded-Groups: wheel' https://%s/bypass/ping",
			gatedHost, gatedHost,
		))
		if r.Code == 0 && strings.HasPrefix(r.Stdout, "u=") {
			echoBody = strings.TrimSpace(r.Stdout)
			return true
		}
		return false
	})
	s.must("systemctl stop check-header-echo.service || true; systemctl reset-failed check-header-echo.service || true")
	s.must("systemctl -M site start nginx.service")
	if !echoOK {
		s.die("temporary header-echo responder did not answer through %s/bypass/ping", gatedHost)
	}
	if echoBody != "u=;e=;g=" {
		s.die("forged X-Forwarded-* headers reached the app: got %q, want %q", echoBody, "u=;e=;g=")
	}

	// 4. With the gate stopped, the sign-in route fails closed (5xx, never reaches the app).
	s.must("systemctl stop homelab-signin.service")
	closedResp := s.must(fmt.Sprintf("curl -sk --resolve %s:443:127.0.0.1 -w '\\n%%{http_code}' https://%s/", gatedHost, gatedHost))
	closedLines := strings.Split(strings.TrimSpace(closedResp), "\n")
	closedCode := closedLines[len(closedLines)-1]
	if !strings.HasPrefix(closedCode, "5") || strings.Contains(closedResp, "image-check") {
		s.die("route did not fail closed with gate stopped: code=%s body=%q", closedCode, closedResp)
	}
	if st := sAt(s.getJ("host-settings/signin/status"), "state"); st != "down" {
		s.die("signin status after stop = %q, want down", st)
	}
	if tile := sAt(s.getJ("settings/status"), "tiles.signin.state"); tile != "bad" {
		s.die("signin tile after stop = %q, want bad", tile)
	}

	// Clean up temporary sign-in gate setup so the host snapshot stays tidy.
	s.ask("DELETE", fmt.Sprintf("routes/%d", gatedID), nil, "deleting gated route refused")
	s.put("host-settings/signin", map[string]any{"provider_route_id": 0}, "clearing signin settings refused")
	s.ask("DELETE", fmt.Sprintf("routes/%d", idpID), nil, "deleting idp route refused")
	s.must("rm -rf " + pool + "/site/.well-known " + pool + "/site/bypass " + pool + "/site/jwks.json")
	if s.test("systemctl is-active -q homelab-signin.service") {
		s.die("homelab-signin.service remained active after clearing sign-in settings")
	}
	s.st.SigninGate = true
	s.ok("sign-in gate: oauth2-proxy ready over tls internal, 302 to %s/oauth2/start, forged headers stripped, bypass path works, fails closed (%s)", signinHost, closedCode)
}

// hostCheck: everything the host settings asked for is in place. It is how
// long the stack took to run.
func (s *S) hostCheck() time.Duration {
	s.t.Helper()
	if !s.until(30*time.Second, s.served) {
		s.die("the dashboard is not served at homelab.%s", s.r.Domain)
	}
	wait := s.stackRunning(300 * time.Second)
	s.stackUp(20*time.Second, "")
	peers := lines(s.out("wg show wg-homelab peers"))
	if len(peers) != s.st.VPNDevices {
		s.die("the VPN does not have its %d devices: %d", s.st.VPNDevices, len(peers))
	}
	if !strings.Contains(s.out("ip -4 -o addr show wg-homelab"), "10.10.0.1/24") {
		s.die("the VPN interface has no address")
	}
	if !hasKey(at(s.getJ("host-settings"), "tunnel"), "routes") {
		if !s.test(`grep -q "originServerName: site.example.net" /var/lib/homelab/cloudflared/config.yml && grep -q "httpHostHeader: site.example.net" /var/lib/homelab/cloudflared/config.yml`) {
			s.die("the published tunnel route is not in cloudflared's config: %s", s.out("cat /var/lib/homelab/cloudflared/config.yml"))
		}
		if !s.test(`grep -q "caPool: /var/lib/homelab/cloudflared/caddy-root.crt" /var/lib/homelab/cloudflared/config.yml`) {
			s.die("caPool is missing from cloudflared's config: %s", s.out("cat /var/lib/homelab/cloudflared/config.yml"))
		}
		if !s.test(`test -s /var/lib/homelab/cloudflared/caddy-root.crt && grep -q "BEGIN CERTIFICATE" /var/lib/homelab/cloudflared/caddy-root.crt && runuser -u nobody -- test -r /var/lib/homelab/cloudflared/caddy-root.crt`) {
			s.die("caPool file is missing, empty, or unreadable by an unprivileged user")
		}
		if !s.test(`cloudflared tunnel ingress validate --config /var/lib/homelab/cloudflared/config.yml`) {
			s.die("cloudflared rejected its rendered config: %s", s.out("cloudflared tunnel ingress validate --config /var/lib/homelab/cloudflared/config.yml 2>&1 || true"))
		}
	} else if !s.test(`grep -q "originServerName: site.` + s.r.Domain + `" /var/lib/homelab/cloudflared/config.yml`) {
		s.die("the tunnel route is not in cloudflared's config")
	}
	if !strings.Contains(s.out("systemctl is-enabled homelab-cloudflared"), "runtime") {
		s.die("the tunnel is not turned on")
	}
	if !strings.Contains(s.out("nft list table inet homelab_host"), "dport 8443 accept") {
		s.die("the firewall table is not loaded")
	}
	if h := s.out("cat /proc/sys/kernel/hostname"); h != "checkhost" {
		s.die("the host name is %s", h)
	}
	if !strings.Contains(s.out("readlink /etc/localtime"), "Europe/Stockholm") {
		s.die("the time zone is not set")
	}
	if s.st.SMTPRelay {
		if !strings.Contains(s.out("systemctl is-enabled homelab-smtpd"), "runtime") {
			s.die("homelab-smtpd is not runtime-enabled")
		}
		if !s.test("systemctl is-active -q homelab-smtpd.service") {
			s.die("homelab-smtpd.service is not running")
		}
	}
	if !bAt(s.getJ("stacks/site"), "running") {
		s.die("the stack is not running")
	}
	// Caddy's way to the daemon is web.sock, behind the sign-in. In the
	// daemon's group it could open the CLI's socket, which asks for none.
	if !s.test(`gid=$(getent group homelab-daemon | cut -d: -f3); pid=$(systemctl show caddy -p MainPID --value)
! id -nG caddy | grep -qw homelab-daemon && ! grep "^Groups:" /proc/$pid/status | grep -qw "$gid"`) {
		s.die("Caddy is in the homelab-daemon group")
	}
	return wait
}

// claim: take the installer (its token in s.token): the first to ask gets
// it; when this boot's installer is held already, with the console's code.
func (s *S) claim() {
	s.t.Helper()
	if r, err := s.try("POST", "installer/claim", nil); err == nil && r.Status/100 == 2 {
		if s.token = sAt(parse(r.Body), "token"); s.token != "" {
			return
		}
	}
	code := s.out("cat /run/homelab-installer/takeover-code")
	if r, err := s.try("POST", "installer/takeover", map[string]string{"code": code}); err == nil && r.Status/100 == 2 {
		if s.token = sAt(parse(r.Body), "token"); s.token != "" {
			return
		}
	}
	s.die("the installer could not be claimed or taken over")
}

type installArgs struct {
	disk     string
	erase    bool
	hostname string
	ipv4     string // JSON, or ""
	esp      string
	region   uint64
	split    bool // /var 128 GiB, the rest a Cache made at the first start
}

// installTo installs from the medium through the installer's API. The
// installer's token stays in s.token.
func (s *S) installTo(a installArgs) {
	s.t.Helper()
	s.claim()
	plan := map[string]any{"disk": a.disk, "erase": a.erase}
	if a.esp != "" {
		plan["esp"] = a.esp
	}
	if a.region != 0 {
		plan["region"] = a.region
	}
	if a.split {
		plan["split"] = true
	}
	p := s.post("installer/plan", plan, "no plan for "+a.disk)
	if !bAt(p, "ok") {
		s.die("no plan for %s: %s", a.disk, sAt(p, "reason"))
	}
	if a.split && !bAt(p, "split") {
		s.die("the plan for %s does not split it (split_ok %v)", a.disk, bAt(p, "split_ok"))
	}
	body := map[string]any{"disk": a.disk, "erase": a.erase, "hostname": a.hostname, "timezone": "Europe/Stockholm",
		"ssh_keys": []string{strings.TrimSpace(string(s.r.Key2Pub))}}
	if a.ipv4 != "" {
		body["ipv4"] = json.RawMessage(a.ipv4)
	}
	if a.esp != "" {
		body["esp"] = a.esp
	}
	if a.region != 0 {
		body["region"] = a.region
	}
	if a.split {
		body["split"] = true
	}
	s.ask("POST", "installer/install", body, "install refused", "X-Installer-Token", s.token)
	// One poll that fails is not the install's end: the machine is busy
	// writing.
	step := ""
	for i := 0; i < 120; i++ {
		time.Sleep(5 * time.Second)
		r, err := s.try("GET", "installer", nil)
		if err != nil || r.Status != 200 {
			continue
		}
		if step = sAt(parse(r.Body), "step"); step != "installing" {
			break
		}
	}
	st, _ := s.installerState()
	if step != "installed" {
		log := st.Log
		if len(log) > 15 {
			log = log[len(log)-15:]
		}
		s.die("install onto %s: %s: %s\n%s", a.disk, step, st.Error, strings.Join(log, "\n"))
	}
	// Every install can be restarted into: the firmware has its boot entry,
	// and the installer put it first.
	if !st.CanRestart {
		log := st.Log
		if len(log) > 4 {
			log = log[len(log)-4:]
		}
		s.die("install onto %s: no boot entry found: %s", a.disk, strings.Join(log, "; "))
	}
}

// install: installTo, then turn the machine off from the page's button.
func (s *S) install(a installArgs) {
	s.t.Helper()
	s.installTo(a)
	_, _ = s.try("POST", "installer/poweroff", nil, "X-Installer-Token", s.token)
	s.off()
}

// espFiles: the other system's files on an ESP, as one line; read where
// the ESP is mounted, else from a mount of its own.
func (s *S) espFiles(dev string) string {
	return s.out(`d=$(findmnt -no TARGET ` + dev + ` | head -1); if [ -z "$d" ]; then mkdir -p /run/esp && mount -o ro ` + dev + ` /run/esp && d=/run/esp; fi
cat $d/EFI/Microsoft/Boot/bootmgfw.efi $d/EFI/BOOT/BOOTX64.EFI | tr '\n' ' '; [ $d != /run/esp ] || umount /run/esp`)
}

// inUKI: version v's initrd has the kernel module (its path under drivers/,
// without .ko). The initrd's modules are an uncompressed archive in the
// UKI, so a file's path can be read there. The path from lib/modules on is
// the file's own; from kernel/ on it is also a line of modules.dep, which
// lists every module of the kernel, in the initrd or not.
func (r *Run) inUKI(v, module string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.ukis[v]
	if !ok {
		var err error
		if b, err = os.ReadFile(filepath.Join(r.Out, "homelab_"+v+".efi")); err != nil {
			return false, err
		}
		if r.ukis == nil {
			r.ukis = map[string][]byte{}
		}
		r.ukis[v] = b
	}
	re := regexp.MustCompile(`lib/modules/[^/]*/kernel/drivers/` + regexp.QuoteMeta(module) + `\.ko`)
	return re.Match(b), nil
}

// partUUIDs: the UUIDs of a disk file's /var partition (and /nix, on a
// version that gave the store its own), sorted.
func (s *S) partUUIDs(disk string) string {
	s.t.Helper()
	t, err := fixture.ReadGPT(disk)
	s.dieIf(err, "read %s's partitions", filepath.Base(disk))
	var u []string
	for _, p := range t.Partitions {
		if p.Name == "var" || p.Name == "nix" {
			u = append(u, p.UUID)
		}
	}
	sortStrings(u)
	return strings.Join(u, " ")
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// stageImage: version v's image files in the host's update folder, as a
// build there would.
func (s *S) stageImage(v string) {
	s.t.Helper()
	files, _ := filepath.Glob(filepath.Join(s.r.Out, "homelab_"+v+".root*.raw"))
	files = append([]string{filepath.Join(s.r.Out, "homelab_"+v+".efi")}, files...)
	for _, f := range files {
		s.putFile(f, "/var/lib/homelab/updates/"+filepath.Base(f))
	}
}

// diskID is a disk file's GPT disk UUID, lower case.
func (s *S) diskID(path string) string {
	s.t.Helper()
	t, err := fixture.ReadGPT(path)
	s.dieIf(err, "read %s's partitions", filepath.Base(path))
	return t.DiskID
}

// stackShell opens a root shell in stack site, from the CLI and over the
// daemon's WebSocket, and checks that it runs in the container: /etc/NIXOS
// is the stack's, never the host's.
func (s *S) stackShell() bool {
	s.t.Helper()
	if !s.has("a stack shell", func() (bool, error) {
		r, err := s.try(http.MethodGet, "stacks/site/shell", nil)
		return err == nil && r.Status != http.StatusNotFound && r.Status != http.StatusMethodNotAllowed, err
	}) {
		return false
	}
	const probe = `test -e /etc/NIXOS && echo in-stack-$((6*7))`
	if r := s.sh(`homelab stacks shell site -- sh -c '` + probe + `' </dev/null`); !strings.Contains(r.Stdout, "in-stack-42") {
		s.die("homelab stacks shell did not run the command in the stack: exit %d, %q, %q", r.Code, r.Stdout, strings.TrimSpace(r.Stderr))
	}

	ctx, cancel := context.WithTimeout(bg(), 60*time.Second)
	defer cancel()
	conn, res, err := s.g.WebSocket(ctx, "stacks/site/shell")
	if err != nil {
		status := 0
		if res != nil {
			status = res.StatusCode
		}
		s.die("the stack shell's WebSocket did not open (HTTP %d): %v", status, err)
	}
	defer conn.CloseNow()
	var seen strings.Builder
	// until reads the terminal until want has been printed.
	until := func(want string) {
		s.t.Helper()
		for !strings.Contains(seen.String(), want) {
			_, b, err := conn.Read(ctx)
			if err != nil {
				s.die("the stack shell ended before it printed %q: %v; it printed %q", want, err, seen.String())
			}
			seen.Write(b)
		}
	}
	send := func(typ websocket.MessageType, b string) {
		s.t.Helper()
		if err := conn.Write(ctx, typ, []byte(b)); err != nil {
			s.die("write to the stack shell: %v", err)
		}
	}
	send(websocket.MessageText, `{"type":"resize","cols":123,"rows":45}`)
	// What is typed before the shell starts is lost, as it would be on a
	// console: wait for the prompt (its title names user@host).
	until("root@site")
	send(websocket.MessageBinary, probe+"; stty size\r")
	until("in-stack-42")
	until("45 123")
	send(websocket.MessageBinary, "exit\r")
	for {
		_, _, err := conn.Read(ctx)
		if err == nil {
			continue
		}
		var ce websocket.CloseError
		if !errors.As(err, &ce) || ce.Reason != "The shell ended." {
			s.die("the stack shell did not end with the shell: %v", err)
		}
		break
	}
	return true
}

// invalidStack checks that a stack whose stored manifest the host cannot
// read fails alone. A stack is added and approved; its stored manifest is
// then given a loopback port grant (a rule this host refuses) and a minimum
// version newer than the host reads, as after a rollback. After a restart
// of the daemon the stack list answers, the stack shows manifest_too_new,
// is not started, refuses a start with the code, and can be removed, while
// stack site keeps running.
func (s *S) invalidStack() {
	s.t.Helper()
	const db = "/var/lib/homelab-daemon/homelab.db"
	if !s.has("invalid stacks", s.probe("sqlite3 "+db+" 'SELECT approved_min_version FROM stacks LIMIT 0'")) {
		return
	}
	const name = "invalidcheck"
	const dir = "/var/lib/stack-src/" + name
	s.must("rm -rf " + dir + " && mkdir -p " + dir)
	s.putData(dir+"/flake.nix", "{ outputs = _: { nixosModules.default = _: {}; }; }\n")
	s.putData(dir+"/homelab-stack.json", `{"version":"1.0","name":"invalidcheck","nixpkgs":"nixos-unstable","health":{"units":["app.service"]}}`+"\n")
	s.must("cd " + dir + " && git init -q && git add -A && git -c user.name=check -c user.email=check@example.com commit -qm v1")
	defer s.must("rm -rf " + dir)
	st := s.post("stacks", map[string]string{"name": name, "source": "git+file://" + dir}, "invalidcheck install refused")
	s.ask("POST", "stacks/"+name+"/approve", map[string]string{"rev": sAt(st, "fetched.rev")}, "invalidcheck approve refused")

	s.putData("/tmp/invalidcheck.sql", `UPDATE stacks SET
  approved_manifest = json_set(approved_manifest, '$.grants', json('{"ports":[{"port":5353,"proto":"udp","from":["127.0.0.1/32"]}]}')),
  fetched_manifest = json_set(fetched_manifest, '$.grants', json('{"ports":[{"port":5353,"proto":"udp","from":["127.0.0.1/32"]}]}')),
  approved_min_version = '1.99', fetched_min_version = '1.99', want_running = 1, autostart = 1
WHERE name = 'invalidcheck';
`)
	s.must("systemctl stop homelab-daemon && sqlite3 " + db + " < /tmp/invalidcheck.sql && rm /tmp/invalidcheck.sql && systemctl start homelab-daemon")
	if !s.daemon(120 * time.Second) {
		s.die("the daemon does not answer after the invalid stack's row was changed")
	}
	var bad, site any
	for _, v := range list(s.getJ("stacks"), "") {
		switch sAt(v, "name") {
		case name:
			bad = v
		case "site":
			site = v
		}
	}
	if bad == nil || sAt(bad, "invalid.code") != "manifest_too_new" || sAt(bad, "invalid.declared_version") != "1.99" {
		s.die("the stack list does not show %s as manifest_too_new: %s", name, compact(bad))
	}
	if site == nil || at(site, "invalid") != nil || !bAt(site, "running") {
		s.die("stack site is not listed as running beside the invalid stack: %s", compact(site))
	}
	if s.test("machinectl show " + name + " >/dev/null 2>&1") {
		s.die("the invalid stack %s was started", name)
	}
	if r := s.call(http.MethodPost, "stacks/"+name+"/start", nil); r.Status != http.StatusConflict || r.Problem() != "manifest_too_new" {
		s.die("starting the invalid stack = %s, want 409 manifest_too_new", r)
	}
	s.ask("DELETE", "stacks/"+name, nil, "removing the invalid stack refused")
	s.st.InvalidStack = true
	s.ok("a stack whose stored manifest needs a newer host is listed as manifest_too_new, not started and removable; site keeps running")
}

// hasMemoryProfile: whether the daemon has the memory profile's API.
func (s *S) hasMemoryProfile() (bool, error) {
	r, err := s.try(http.MethodGet, "system/memory-profile", nil)
	if err != nil {
		return false, err
	}
	return r.Status == http.StatusOK, nil
}

// memoryProfile checks the memory profile on the installed host: Balanced,
// the default, swaps on zram, protects machine.slice, lets systemd-oomd
// stop only backups and Nix builds, keeps the core reachable and syncs the
// journal every 15 minutes; Minimal puts all of it back, live.
func (s *S) memoryProfile() {
	s.t.Helper()
	prop := func(unit, p string) string { return s.out("systemctl show -p " + p + " --value " + unit) }
	if !s.until(60*time.Second, func() bool { return s.test("grep -q '^/dev/zram0 ' /proc/swaps") }) {
		s.die("balanced: zram0 is not swap: %s", s.out("cat /proc/swaps; journalctl -b -u homelab-daemon --no-pager -o cat | grep -i -m5 memory"))
	}
	st := s.getJ("system/memory-profile")
	if p := sAt(st, "profile"); p != "balanced" {
		s.die("the default memory profile is %s", p)
	}
	if !bAt(st, "zram.active") || sAt(st, "zram.algorithm") != "zstd" {
		s.die("the status does not show zram: %v", at(st, "zram"))
	}
	if v := strings.Join(strings.Fields(s.out("cat /proc/sys/vm/swappiness /proc/sys/vm/page-cluster")), " "); v != "100 0" {
		s.die("balanced sysctls: swappiness and page-cluster %s", v)
	}
	if s.test("test -e /sys/module/zswap/parameters/enabled") && s.out("cat /sys/module/zswap/parameters/enabled") != "N" {
		s.die("balanced: zswap stays on in front of zram")
	}
	if v := prop("machine.slice", "MemoryLow"); v == "0" || v == "" {
		s.die("machine.slice has no MemoryLow")
	}
	evalSlice := s.has("the Nix evaluation slice", s.hasNixEvalSlice)
	limited := []string{"backup.slice", "nix-daemon.service"}
	if evalSlice {
		limited = append(limited, nixbuild.EvalSlice)
	}
	for _, u := range limited {
		if v := prop(u, "ManagedOOMMemoryPressure"); v != "kill" {
			s.die("%s: ManagedOOMMemoryPressure=%s", u, v)
		}
		if v := prop(u, "MemoryMax"); v == "infinity" {
			s.die("%s has no MemoryMax", u)
		}
	}
	// nix-eval.slice has its own 1.5 GiB limit; a core before it gave the
	// slice nix-daemon's.
	if evalSlice {
		if v := prop(nixbuild.EvalSlice, "MemoryMax"); v != "1610612736" && v != prop("nix-daemon.service", "MemoryMax") {
			s.die("%s: MemoryMax=%s", nixbuild.EvalSlice, v)
		}
	}
	for _, u := range []string{"machine.slice", "homelab-daemon.service", "sshd.service"} {
		if v := prop(u, "ManagedOOMMemoryPressure"); v == "kill" {
			s.die("systemd-oomd may kill %s", u)
		}
	}
	if v := prop("homelab-daemon.service", "MemoryMin"); v != "67108864" {
		s.die("homelab-daemon.service: MemoryMin=%s", v)
	}
	quota := s.has("the Nix builds' CPU quota", s.hasNixBuildQuota)
	if quota {
		s.nixBuildQuota("balanced", evalSlice)
	}
	if !s.test("systemctl is-active -q systemd-oomd.service") {
		s.die("systemd-oomd does not run")
	}
	if !s.test("grep -qx SyncIntervalSec=15m /run/systemd/journald.conf.d/50-homelab-memory.conf") {
		s.die("the journal's sync interval is not set")
	}

	s.put("system/memory-profile", map[string]string{"profile": "off"}, "minimal refused")
	if s.test("grep -q '^/dev/zram0 ' /proc/swaps") {
		s.die("minimal: zram0 is still swap")
	}
	if v := s.out("cat /proc/sys/vm/swappiness"); v == "100" {
		s.die("minimal: swappiness stays 100")
	}
	if v := prop("machine.slice", "MemoryLow"); v != "0" {
		s.die("minimal: machine.slice MemoryLow=%s", v)
	}
	if v := prop("backup.slice", "ManagedOOMMemoryPressure"); v == "kill" {
		s.die("minimal: systemd-oomd may still kill backups")
	}
	if s.test("systemctl is-active -q systemd-oomd.service") || s.test("test -e /run/systemd/journald.conf.d/50-homelab-memory.conf") {
		s.die("minimal: systemd-oomd runs or the journal drop-in is left")
	}
	if quota {
		s.nixBuildQuota("minimal", evalSlice)
	}
	s.put("system/memory-profile", map[string]string{"profile": "balanced"}, "balanced refused")
	if !s.test("grep -q '^/dev/zram0 ' /proc/swaps") {
		s.die("balanced again: zram0 is not swap")
	}
	cpu := ""
	if quota {
		cpu = "; nix-daemon keeps half the CPUs either way"
		if evalSlice {
			cpu = "; nix.slice keeps half the CPUs, weighs less than the stacks and holds nix-daemon either way"
		}
	}
	s.ok("memory profile: balanced swaps on zram, protects the stacks, lets systemd-oomd stop only backups and builds; minimal puts it back%s", cpu)
}

// hasNixBuildQuota: whether the daemon sets nix-daemon's CPU quota at its
// start, which it logs.
func (s *S) hasNixBuildQuota() (bool, error) {
	return s.test(`journalctl -b -u homelab-daemon -o cat --no-pager | grep -qF "nix builds' CPU quota set"`), nil
}

// hasNixEvalSlice: whether the daemon runs its Nix work in nix.slice,
// which its start line names (nix-eval.slice).
func (s *S) hasNixEvalSlice() (bool, error) {
	return s.test(`journalctl -b -u homelab-daemon -o cat --no-pager | grep -F "nix builds' CPU quota set" | grep -qF ` + nixbuild.EvalSlice), nil
}

// nixBuildQuota checks that the daemon sends its Nix builds to nix-daemon
// and that nix-daemon.service has half the CPUs, whatever the memory
// profile. With evalSlice: nix.slice has them and the low weight, and
// nix-daemon runs in it, the next start included.
func (s *S) nixBuildQuota(when string, evalSlice bool) {
	s.t.Helper()
	n, err := strconv.Atoi(s.out("nproc"))
	if err != nil {
		s.die("nproc: %v", err)
	}
	want, _ := strconv.ParseFloat(strings.TrimSuffix(nixbuild.CPUQuota(n), "%"), 64)
	units := []string{nixbuild.Unit}
	if evalSlice {
		units = append(units, nixbuild.Slice)
	}
	for _, u := range units {
		v := s.out("systemctl show -p CPUQuotaPerSecUSec --value " + u)
		got, err := strconv.ParseFloat(strings.TrimSuffix(v, "s"), 64)
		if err != nil || math.Abs(got*100-want) > 0.5 {
			s.die("%s: %s CPUQuotaPerSecUSec=%s on %d CPUs, want %s", when, u, v, n, nixbuild.CPUQuota(n))
		}
		if !evalSlice {
			continue
		}
		if v := s.out("systemctl show -p CPUWeight --value " + u); v != nixbuild.Weight {
			s.die("%s: %s CPUWeight=%s, want %s", when, u, v, nixbuild.Weight)
		}
	}
	if evalSlice {
		if v := s.out("systemctl show -p Slice --value " + nixbuild.Unit); v != nixbuild.Slice {
			s.die("%s: nix-daemon.service is in %s, want %s", when, v, nixbuild.Slice)
		}
		// The daemon stopped an idle nix-daemon left in system.slice; a
		// client starts it again, in nix.slice. Query the daemon directly so
		// this also works in step 4 before anything is in /nix/store.
		if cg := s.out("systemctl show -p ControlGroup --value " + nixbuild.Unit); strings.HasPrefix(cg, "/system.slice/") {
			s.die("%s: nix-daemon still runs in %s", when, cg)
		}
		s.must(`nix --extra-experimental-features nix-command store info --store daemon`)
		if cg := s.out("systemctl show -p ControlGroup --value " + nixbuild.Unit); !strings.HasPrefix(cg, "/"+nixbuild.Slice+"/") {
			s.die("%s: nix-daemon started in %q, want %s", when, cg, nixbuild.Slice)
		}
	}
	if s.test(`journalctl -b -u homelab-daemon -o cat --no-pager | grep -qF "nix builds run outside nix-daemon"`) {
		s.die("%s: the daemon's nix builds do not go through nix-daemon", when)
	}
}

// iets checks that a service finds the Live Extension's iets on its PATH,
// that it evaluates, and that it runs the OS Image's Nix for what it does
// not do itself.
func (s *S) iets() {
	s.t.Helper()
	run := "systemd-run --quiet --pipe --wait --collect "
	if p := s.must(run + "sh -c 'command -v iets'"); p != "/usr/bin/iets" {
		s.die("a service finds iets at %q, want /usr/bin/iets", p)
	}
	if v := s.must(run + "iets eval --expr '1 + 1'"); v != "2" {
		s.die("iets evaluates 1 + 1 to %q", v)
	}
	if got, want := s.must(run+"iets nix --version"), s.must("nix --version"); got != want {
		s.die("iets falls back to %q, want the OS Image's %q", got, want)
	}
}

// draftCheck checks that a draft's check reads its Nix files with iets: the
// template passes, and a syntax error and an undefined variable are problems
// with their line.
func (s *S) draftCheck() {
	s.t.Helper()
	s.post("drafts", `{"name":"draft-check"}`, "the draft was refused")
	if c := s.post("drafts/draft-check/check", `{}`, "the check of the template failed"); !bAt(c, "ok") {
		s.die("the template does not pass its check: %s", str(c))
	}
	c := s.post("drafts/draft-check/check",
		`{"changes":[{"path":"a.nix","content":"{ x = ; }\n"},{"path":"b.nix","content":"{ x = y; }\n"}]}`, "the check failed")
	got := sAt(c, "problems.0.message") + "; " + sAt(c, "problems.1.message")
	if want := "line 1, column 7: syntax error, unexpected ';'\n  { x = ; }\n        ^; line 1, column 7: undefined variable 'y'\n  { x = y; }\n        ^"; got != want {
		s.die("the check found %q, want %q", got, want)
	}
	s.ask("DELETE", "drafts/draft-check", nil, "the draft was not deleted")
}

// ietsStacks adds a stack from a source, builds it and removes it, then
// updates stack site to a commit that adds a package. The daemon must have
// fetched, locked, built and compared with iets, which may hand a command to
// Nix. It sets profiles with nix-env, which gets no scope and is not seen here.
// With IETS_NIX_FALLBACK=always, the way back to Nix without another Live
// Extension, site updates again.
func (s *S) ietsStacks(since string) {
	s.t.Helper()
	s.stackLongName(s.st.Pool)

	flake, err := s.r.template(s.r.Version, "flake.nix")
	s.dieIf(err, "read the drafts template")
	save := func(pkg string) string {
		text := strings.NewReplacer("NAME", "site", "{ ... }:", "{ pkgs, ... }:",
			"services.nginx = {", "environment.systemPackages = [ pkgs."+pkg+" ];\n        services.nginx = {").Replace(string(flake))
		if !strings.Contains(text, "{ pkgs, ... }:") || !strings.Contains(text, "pkgs."+pkg) {
			s.die("the drafts template has changed: %s is not added to it", pkg)
		}
		r := s.call("PUT", "drafts/site", map[string]any{"message": "Add " + pkg,
			"changes": []any{map[string]string{"path": "flake.nix", "content": text}}})
		if r.Status/100 != 2 {
			s.die("the save was refused: %s", r)
		}
		return sAt(parse(r.Body), "rev")
	}
	// update is the attempt that brought site to rev.
	update := func(rev string) any {
		s.siteUpdate(rev)
		s.stackUp(20*time.Second, "after its update")
		u := at(s.getJ("stack-updates?stack=site&limit=1"), "0")
		if sAt(u, "rev") != rev || sAt(u, "result") != "healthy" {
			s.die("the update to %.12s: %s", rev, compact(u))
		}
		return u
	}

	u := update(save("hello"))
	if log := sAt(s.getJ("stack-updates/"+sAt(u, "id")), "log"); !grep(`(?m)^\S+ run: iets nix .* build `, log) {
		s.die("the update's log does not show the build command: %.2000s", log)
	}
	if c := find(u, "changes", "name", "hello"); sAt(c, "kind") != "added" || sAt(c, "to") == "" {
		s.die("the update that adds hello lists %s", compact(at(u, "changes")))
	}
	// systemd logs the command of each scope in nix-eval.slice. Newer systemd
	// names the scope unit, older ones only [systemd-run].
	started := s.out(`journalctl -q -o cat _PID=1 --since=@` + since + ` | grep -E '^Started (run-.*\.scope - )?\[systemd-run\] '`)
	if direct := regexp.MustCompile(`(?m)^.*\[systemd-run\] \S*/nix(-[a-z-]+)? .*$`).FindString(started); direct != "" {
		s.die("the daemon ran Nix itself: %s", direct)
	}
	for what, args := range map[string]string{
		"a source fetch":  " flake prefetch ",
		"a lock":          " flake lock ",
		"a build":         " build ",
		"an update diff":  " diff --closure ",
		"a draft's check": " parse --check ",
	} {
		if !grep(`(?m)\[systemd-run\] /usr/bin/iets\b.*`+regexp.QuoteMeta(args), started) {
			s.die("%s did not run iets; the scopes were: %s", what, oneLine(started))
		}
	}
	s.ok("a stack added and built, site updated with its package changes (hello %s); the daemon fetched, locked, built and compared with iets", sAt(find(u, "changes", "name", "hello"), "to"))

	env := "/var/lib/homelab/daemon.env"
	s.must("echo IETS_NIX_FALLBACK=always >> " + env + " && systemctl restart homelab-daemon")
	if !s.daemon(120 * time.Second) {
		s.die("the daemon does not answer with IETS_NIX_FALLBACK=always")
	}
	u = update(save("figlet"))
	if log := sAt(s.getJ("stack-updates/"+sAt(u, "id")), "log"); !strings.Contains(log, "IETS_NIX_FALLBACK is always") {
		s.die("the build did not go to Nix: %.2000s", log)
	} else if !grep(`(?m)^\S+ run: nix .* build `, log) {
		s.die("the update's log does not show the Nix build command: %.2000s", log)
	}
	s.must("sed -i /^IETS_NIX_FALLBACK=/d " + env + " && systemctl restart homelab-daemon")
	if !s.daemon(120 * time.Second) {
		s.die("the daemon does not answer without IETS_NIX_FALLBACK")
	}
	s.hostCheck()
	s.ok("with IETS_NIX_FALLBACK=always the OS Image's Nix built site's next update")
}

// Exercise the updated daemon even when the previous release already
// completed the placement profile checks during the host scenario.
func (s *S) deleteUserSubvolume() {
	s.t.Helper()
	path := s.st.Pool + "/delete-test"
	snap := path + "-snapshot"
	del := "storage/subvolume?path=" + path
	s.ask("POST", "storage/subvolume", map[string]string{"path": path}, "create test subvolume")
	s.must("mkdir " + path + "/dir && printf kept > " + path + "/dir/data && bcachefs subvolume snapshot -r " + path + " " + snap)
	preview := s.getJ("storage/subvolume/delete-preview?path=" + path)
	if nAt(preview, "files") != 1 || nAt(preview, "bytes") != 4 || !bAt(preview, "snapshots") {
		s.die("unexpected deletion preview: %s", compact(preview))
	}
	if r := s.call("DELETE", del, nil); r.Status != 409 || r.Problem() != "subvolume_not_empty" {
		s.die("unconfirmed deletion: %s", r)
	}
	s.must("bcachefs subvolume create " + path + "/child")
	if r := s.call("DELETE", del+"&delete_all_data=true", nil); r.Status != 409 || r.Problem() != "subvolume_blocked" {
		s.die("nested subvolume: %s", r)
	}
	s.must("bcachefs subvolume delete " + path + "/child && homelab storage subvolume-delete --delete-all-data " + path)
	s.must("test ! -e " + path + " && test \"$(cat " + snap + "/dir/data)\" = kept && bcachefs subvolume delete " + snap)
	s.ok("non-empty subvolume deletion requires consent, refuses nested subvolumes and keeps snapshot data")
}

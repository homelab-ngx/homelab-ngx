package sysupdates

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The image's core-at-boot, run with its paths in a temp root. A core
// file here is its extension-release, which the fake core-min-image reads
// as the real one reads it from the mounted extension.
type bootPick struct {
	t                         *testing.T
	root, dir, staged, link   string
	osRelease, minimum, sysup string
}

func newBootPick(t *testing.T, osRelease string) *bootPick {
	t.Helper()
	script := filepath.Join("..", "..", "..", "..", "image", "base", "mkosi.extra", "usr", "lib", "homelab", "core-at-boot")
	if _, err := os.Stat(script); errors.Is(err, os.ErrNotExist) {
		t.Skip("no image tree beside the daemon")
	}
	root := t.TempDir()
	b := &bootPick{t: t, root: root, dir: filepath.Join(root, "extensions.d"), staged: filepath.Join(root, "staged"),
		link: filepath.Join(root, "extensions", "homelab-core.raw"), osRelease: filepath.Join(root, "os-release"),
		minimum: filepath.Join(root, "core-min-image"), sysup: filepath.Join(root, "sysupdate")}
	for _, d := range []string{b.dir, b.staged, filepath.Dir(b.link)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, b.osRelease, osRelease, 0o644)
	write(t, b.minimum, `#!/bin/sh
key=HOMELAB_MIN_IMAGE
[ "$1" = --level ] && { key=HOMELAB_MIN_IMAGE_LEVEL; shift; }
sed -n "s/^$key=//p" "$1"
`, 0o755)
	// sysupdate installs the newest staged core and points the link at it.
	write(t, b.sysup, `#!/bin/sh
f=$(ls "`+b.staged+`" | sort -V | tail -n1)
cp "`+b.staged+`/$f" "`+b.dir+`/$f" && ln -sfn "../extensions.d/$f" "`+b.link+`"
`, 0o755)
	return b
}

func write(t *testing.T, path, s string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
}

// core puts core v in dir with its minimum image version and level ("" for
// none).
func (b *bootPick) core(dir, v, minImage, minLevel string) {
	s := "SYSEXT_ID=homelab-core\nHOMELAB_MIN_IMAGE=" + minImage + "\n"
	if minLevel != "" {
		s += "HOMELAB_MIN_IMAGE_LEVEL=" + minLevel + "\n"
	}
	write(b.t, filepath.Join(dir, "homelab-core_"+v+".raw"), s, 0o644)
}

func (b *bootPick) use(v string) {
	_ = os.Remove(b.link)
	if err := os.Symlink("../extensions.d/homelab-core_"+v+".raw", b.link); err != nil {
		b.t.Fatal(err)
	}
}

// run runs core-at-boot and returns the core the link names after it.
func (b *bootPick) run() string {
	b.t.Helper()
	script := filepath.Join("..", "..", "..", "..", "image", "base", "mkosi.extra", "usr", "lib", "homelab", "core-at-boot")
	cmd := exec.Command("sh", script)
	cmd.Env = append(os.Environ(), "HOMELAB_CORE_LINK="+b.link, "HOMELAB_CORE_DIR="+b.dir, "HOMELAB_CORE_STAGED="+b.staged,
		"HOMELAB_CORE_FAILED="+filepath.Join(b.root, "core-failed"), "HOMELAB_OS_RELEASE="+b.osRelease,
		"HOMELAB_CORE_MIN_IMAGE="+b.minimum, "HOMELAB_SYSUPDATE="+b.sysup)
	out, err := cmd.CombinedOutput()
	if err != nil {
		b.t.Fatalf("core-at-boot: %v\n%s", err, out)
	}
	b.t.Logf("core-at-boot: %s", strings.TrimSpace(string(out)))
	t, err := os.Readlink(b.link)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(filepath.Base(t), "homelab-core_"), ".raw")
}

// An image with a level takes the newest core whose level it meets, and
// reads no version minimum.
func TestCoreAtBootPicksByLevel(t *testing.T) {
	b := newBootPick(t, "IMAGE_VERSION=0.8.0\nHOMELAB_IMAGE_LEVEL=1\n")
	b.core(b.dir, "0.7.8", "", "")
	b.core(b.dir, "0.8.0", "9999", "1")
	b.core(b.dir, "0.8.1", "", "2")
	b.use("0.7.8")
	if got := b.run(); got != "0.8.0" {
		t.Fatalf("picked %q, want 0.8.0: level 1 meets it, and its version minimum is not read", got)
	}

	// A downloaded core of a higher level stays staged for its image.
	b.core(b.staged, "0.8.2", "", "2")
	if got := b.run(); got != "0.8.0" {
		t.Fatalf("picked %q with a staged core of level 2", got)
	}
	// One the image meets is installed.
	b.core(b.staged, "0.8.3", "", "1")
	if got := b.run(); got != "0.8.3" {
		t.Fatalf("picked %q, want the staged 0.8.3", got)
	}
}

// An image from before the level reads the version minimum, and a core
// without a level counts as level 0 on an image with one.
func TestCoreAtBootOnAnImageWithoutALevel(t *testing.T) {
	b := newBootPick(t, "IMAGE_VERSION=0.7.6\n")
	b.core(b.dir, "0.7.6", "", "")
	b.core(b.dir, "0.7.8", "", "0")
	b.core(b.dir, "0.8.1", "0.8.0", "1")
	b.use("0.7.6")
	if got := b.run(); got != "0.7.8" {
		t.Fatalf("picked %q, want 0.7.8: 0.8.1 needs image 0.8.0", got)
	}

	b = newBootPick(t, "IMAGE_VERSION=0.8.0\nHOMELAB_IMAGE_LEVEL=1\n")
	b.core(b.dir, "0.7.6", "", "")
	b.use("0.7.6")
	if got := b.run(); got != "0.7.6" {
		t.Fatalf("picked %q, want 0.7.6", got)
	}
}

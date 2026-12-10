package imagecheck

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFakeFull(t *testing.T, out, v string, withInstaller bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(out, "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := []string{
		"homelab_" + v + ".efi",
		"homelab_" + v + ".root.aaaa.raw",
		"homelab_" + v + ".root-verity.bbbb.raw",
		"core/homelab-core_" + v + ".raw",
	}
	if withInstaller {
		files = append(files, "homelab_"+v+".raw")
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(out, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func writeFakeCoreOnly(t *testing.T, out, v, image string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(out, "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "homelab_"+v+".image"), []byte(image+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "core", "homelab-core_"+v+".raw"), []byte("core "+v), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResolveVersionsCoreOnlyAuto(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	writeFakeFull(t, out, "0.7.9", true)
	writeFakeFull(t, out, "0.7.10", true)
	writeFakeCoreOnly(t, out, "0.7.11", "0.7.10")

	p, err := resolveVersions(out, "")
	if err != nil {
		t.Fatalf("resolveVersions: %v", err)
	}
	if !p.CoreOnly() {
		t.Fatalf("expected CoreOnly, got %+v", p)
	}
	if p.Version != "0.7.10" || p.Next != "0.7.11" || p.NextImage != "0.7.10" || p.Latest != "0.7.11" || p.Broken != "" || p.Under != "" {
		t.Fatalf("unexpected plan: %+v", p)
	}
	if !slices.Equal(p.Versions, []string{"0.7.10", "0.7.11"}) {
		t.Fatalf("versions = %v, want [0.7.10 0.7.11]", p.Versions)
	}
	if !slices.Equal(p.Skipped, []string{"0.7.9"}) {
		t.Fatalf("skipped = %v, want [0.7.9]", p.Skipped)
	}
	if p.ImageOf("0.7.11") != "0.7.10" || p.ImageOf("0.7.10") != "0.7.10" {
		t.Fatalf("ImageOf mismatch: %q %q", p.ImageOf("0.7.11"), p.ImageOf("0.7.10"))
	}
	if err := checkFiles(out, p); err != nil {
		t.Fatalf("checkFiles: %v", err)
	}
}

func TestResolveVersionsFullReleaseIgnoresOlderCoreOnly(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	writeFakeFull(t, out, "0.7.10", true)
	writeFakeCoreOnly(t, out, "0.7.11", "0.7.10")
	writeFakeFull(t, out, "0.7.12", true)
	// An image release may also carry homelab_<v>.image naming itself.
	if err := os.WriteFile(filepath.Join(out, "homelab_0.7.12.image"), []byte("0.7.12\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p, err := resolveVersions(out, "")
	if err != nil {
		t.Fatalf("resolveVersions: %v", err)
	}
	if p.CoreOnly() {
		t.Fatalf("expected full release, got %+v", p)
	}
	if p.Version != "0.7.10" || p.Next != "0.7.12" || p.NextImage != "0.7.12" || p.Under != "0.7.12" || p.Broken != "" {
		t.Fatalf("unexpected plan: %+v", p)
	}
	if !slices.Equal(p.Skipped, []string{"0.7.11"}) {
		t.Fatalf("skipped = %v, want [0.7.11]", p.Skipped)
	}
	if err := checkFiles(out, p); err != nil {
		t.Fatalf("checkFiles: %v", err)
	}
}

func TestResolveVersionsExplicit(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	writeFakeFull(t, out, "0.7.10", true)
	writeFakeCoreOnly(t, out, "0.7.11", "0.7.10")
	writeFakeFull(t, out, "0.7.12", true)

	p, err := resolveVersions(out, "0.7.10 0.7.11")
	if err != nil {
		t.Fatalf("explicit core-only: %v", err)
	}
	if !p.CoreOnly() || p.Version != "0.7.10" || p.Next != "0.7.11" || p.NextImage != "0.7.10" {
		t.Fatalf("unexpected plan: %+v", p)
	}

	// Core-only as first version is refused.
	if _, err := resolveVersions(out, "0.7.11"); err == nil || !strings.Contains(err.Error(), "no installer") {
		t.Fatalf("expected no installer error, got %v", err)
	}
	// Core-only with a mismatched first version is refused.
	writeFakeFull(t, out, "0.7.9", true)
	if _, err := resolveVersions(out, "0.7.9 0.7.11"); err == nil || !strings.Contains(err.Error(), "reuses image 0.7.10, not 0.7.9") {
		t.Fatalf("expected image mismatch error, got %v", err)
	}
	// Core-only with a third version is refused.
	if _, err := resolveVersions(out, "0.7.10 0.7.11 0.7.12"); err == nil || !strings.Contains(err.Error(), "no third version") {
		t.Fatalf("expected no third version error, got %v", err)
	}
	// Core-only as third version is refused.
	if _, err := resolveVersions(out, "0.7.9 0.7.10 0.7.11"); err == nil || !strings.Contains(err.Error(), "broken variant") {
		t.Fatalf("expected broken variant error, got %v", err)
	}
}

func TestResolveVersionsErrorsAndCheckFiles(t *testing.T) {
	t.Parallel()

	t.Run("missing reused image", func(t *testing.T) {
		out := t.TempDir()
		writeFakeCoreOnly(t, out, "0.7.11", "0.7.10")
		if _, err := resolveVersions(out, ""); err == nil || !strings.Contains(err.Error(), "not in") {
			t.Fatalf("expected missing image error, got %v", err)
		}
	})

	t.Run("pointer not older than version", func(t *testing.T) {
		out := t.TempDir()
		writeFakeFull(t, out, "0.7.10", true)
		writeFakeCoreOnly(t, out, "0.7.11", "0.7.12")
		if _, err := resolveVersions(out, ""); err == nil || !strings.Contains(err.Error(), "not older") {
			t.Fatalf("expected not older error, got %v", err)
		}
	})

	t.Run("chained core-only pointer refused", func(t *testing.T) {
		out := t.TempDir()
		writeFakeFull(t, out, "0.7.10", true)
		writeFakeCoreOnly(t, out, "0.7.11", "0.7.10")
		writeFakeCoreOnly(t, out, "0.7.12", "0.7.11")
		if _, err := resolveVersions(out, ""); err == nil || !strings.Contains(err.Error(), "itself reuses") {
			t.Fatalf("expected chained pointer error, got %v", err)
		}
	})

	t.Run("core-only requires reused image root files for release server", func(t *testing.T) {
		out := t.TempDir()
		writeFakeFull(t, out, "0.7.10", true)
		writeFakeCoreOnly(t, out, "0.7.11", "0.7.10")
		_ = os.Remove(filepath.Join(out, "homelab_0.7.10.root.aaaa.raw"))
		_ = os.Remove(filepath.Join(out, "homelab_0.7.10.root-verity.bbbb.raw"))
		p, err := resolveVersions(out, "")
		if err != nil {
			t.Fatalf("resolveVersions: %v", err)
		}
		if err := checkFiles(out, p); err == nil || !strings.Contains(err.Error(), "root*.raw") {
			t.Fatalf("expected missing root error, got %v", err)
		}
	})
}

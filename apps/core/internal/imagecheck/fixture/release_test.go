package fixture

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// An image release names itself in its image file; a core-only release
// holds its core and names the image release before it.
func TestPublishACoreOnlyRelease(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("no gpg")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	_ = os.MkdirAll(filepath.Join(out, "core"), 0o755)
	for _, f := range []string{"homelab_1.0.0.efi", "homelab_1.0.0.root.ab.raw", "homelab_1.0.0.root-verity.cd.raw",
		"core/homelab-core_1.0.0.raw", "core/homelab-core_1.0.1.raw"} {
		if err := os.WriteFile(filepath.Join(out, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := NewRelease(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(r.Dir, p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if err := r.PublishCore(out, "1.0.1", "1.0.0", ""); err == nil {
		t.Fatal("a core-only release of an image that is not served")
	}
	if err := r.Publish(out, "1.0.0", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.PublishCore(out, "1.0.1", "1.0.0", strings.Repeat("0", 64)+"  core/homelab-core_1.0.1.raw"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read("1.0.1/SHA256SUMS"), strings.Repeat("0", 64)) {
		t.Fatal("tamper line missing from core-only SHA256SUMS")
	}
	if err := r.PublishCore(out, "1.0.1", "1.0.0", ""); err != nil {
		t.Fatal(err)
	}
	if read("latest") != "1.0.1\n" || read("1.0.1/image") != "1.0.0\n" || read("1.0.0/image") != "1.0.0\n" {
		t.Fatalf("latest %q, images %q %q", read("latest"), read("1.0.1/image"), read("1.0.0/image"))
	}
	sums := read("1.0.1/SHA256SUMS")
	if strings.Count(sums, "\n") != 2 || !strings.Contains(sums, "  core/homelab-core_1.0.1.raw\n") || !strings.Contains(sums, "  image\n") {
		t.Fatalf("sums of the core-only release:\n%s", sums)
	}
	sig, err := os.ReadFile(filepath.Join(r.Dir, "1.0.1", "SHA256SUMS.gpg"))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(r.Public))
	if err != nil {
		t.Fatal(err)
	}
	// Verify with a guest clock 30s behind the host so minor VM clock skew
	// never rejects freshly published signatures as created in the future.
	skewed := &packet.Config{Time: func() time.Time { return time.Now().Add(-30 * time.Second) }}
	if _, err := openpgp.CheckDetachedSignature(keys, strings.NewReader(sums), bytes.NewReader(sig), skewed); err != nil {
		t.Fatalf("signature rejected with 30s clock skew: %v", err)
	}
	if !strings.Contains(read("1.0.0/SHA256SUMS"), "  homelab_1.0.0.efi\n") {
		t.Fatal("the image release lost its image")
	}
}

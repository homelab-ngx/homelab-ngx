package stacks

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestReadSafeFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()

	if err := os.WriteFile(filepath.Join(root, "ok.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "exact.bin"), bytes.Repeat([]byte("a"), 16), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "big.bin"), bytes.Repeat([]byte("b"), 17), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "ok.json"), filepath.Join(root, "link-in.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link-out.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "dirlink")); err != nil {
		t.Fatal(err)
	}

	got, err := readSafeFile(root, "ok.json", 64)
	if err != nil || string(got) != `{"ok":true}` {
		t.Fatalf("ok.json: got %q, %v", got, err)
	}
	got, err = readSafeFile(root, "exact.bin", 16)
	if err != nil || len(got) != 16 {
		t.Fatalf("exact.bin: got len=%d, %v", len(got), err)
	}

	if _, err := readSafeFile(root, "missing.json", 64); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing.json: err = %v, want fs.ErrNotExist", err)
	}

	for _, tc := range []struct {
		name string
		rel  string
		max  int64
	}{
		{"oversized", "big.bin", 16},
		{"symlink inside", "link-in.json", 64},
		{"symlink outside", "link-out.json", 64},
		{"symlink dir", "dirlink/secret.txt", 64},
		{"directory", "subdir", 64},
		{"empty path", "", 64},
		{"absolute path", "/etc/hosts", 64},
		{"parent traversal", "../outside/secret.txt", 64},
		{"unclean path", "subdir/../ok.json", 64},
	} {
		if _, err := readSafeFile(root, tc.rel, tc.max); !errors.Is(err, ErrFileInvalid) {
			t.Errorf("%s (%q): err = %v, want ErrFileInvalid", tc.name, tc.rel, err)
		}
	}
}

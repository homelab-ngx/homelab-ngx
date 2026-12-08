package stacks

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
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

func TestNixSourceFetchFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "homelab-marketplace.json"), []byte(`{"version":"1.0","stacks":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "homelab-marketplace.json"), filepath.Join(dir, "link.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "huge.json"), bytes.Repeat([]byte("x"), 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	tokFile := filepath.Join(t.TempDir(), "gh.token")
	if err := os.WriteFile(tokFile, []byte("ghp_mkttoken\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	f := cmdrunnertest.NewFake()
	f.On("nix").Reply(`{"hash":"sha256-x","locked":{"owner":"homelab-ngx","repo":"marketplace","rev":"abc123","type":"github"},"storePath":"/nix/store/mkt-source"}`)
	n := NewNixSource(f, tokFile)
	n.readFile = func(root, rel string, maxBytes int64) ([]byte, error) {
		if root != "/nix/store/mkt-source" {
			t.Errorf("root = %q, want /nix/store/mkt-source", root)
		}
		return readSafeFile(dir, rel, maxBytes)
	}

	ctx := context.Background()
	data, err := n.FetchFile(ctx, "github:homelab-ngx/marketplace", "homelab-marketplace.json", 2<<20)
	if err != nil {
		t.Fatalf("FetchFile: %v", err)
	}
	if string(data) != `{"version":"1.0","stacks":[]}` {
		t.Errorf("data = %q", data)
	}
	call := f.Calls()[0]
	if !slices.Contains(call.Env, "NIX_CONFIG=access-tokens = github.com=ghp_mkttoken") {
		t.Errorf("expected GitHub token in env: %v", call.Env)
	}

	if _, err := n.FetchFile(ctx, "github:homelab-ngx/marketplace", "missing.json", 2<<20); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: err = %v, want fs.ErrNotExist", err)
	}
	if _, err := n.FetchFile(ctx, "github:homelab-ngx/marketplace", "link.json", 2<<20); !errors.Is(err, ErrFileInvalid) {
		t.Errorf("symlink: err = %v, want ErrFileInvalid", err)
	}
	if _, err := n.FetchFile(ctx, "github:homelab-ngx/marketplace", "huge.json", 512); !errors.Is(err, ErrFileInvalid) {
		t.Errorf("oversized: err = %v, want ErrFileInvalid", err)
	}

	unlocked := cmdrunnertest.NewFake()
	unlocked.On("nix").Reply(`{"locked":{"type":"path","path":"/tmp/x"},"storePath":"/nix/store/zzz-source"}`)
	if _, err := NewNixSource(unlocked).FetchFile(ctx, "github:homelab-ngx/marketplace", "homelab-marketplace.json", 2<<20); err == nil {
		t.Error("unlocked source was accepted")
	}
}

func TestNixSourceFetchFileWithoutFlake(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("nix"); err != nil {
		t.Skip("no nix")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	if os.Getenv("NIX_BUILD_TOP") != "" {
		t.Skip("nix build sandbox has no nix daemon")
	}

	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q")
	body := `{"version":"1.0","stacks":[]}` + "\n"
	if err := os.WriteFile(filepath.Join(repo, "homelab-marketplace.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("homelab-marketplace.json", filepath.Join(repo, "link.json")); err != nil {
		t.Fatal(err)
	}
	runGit("add", "homelab-marketplace.json", "link.json")
	runGit("commit", "-q", "-m", "init without flake.nix")

	// The test runs as the checkout's owner; impersonating it needs root.
	n := NewNixSource(cmdrunner.OS{})
	n.ownerOf = func(string) string { return "" }

	source := "git+file://" + repo
	ctx := context.Background()
	got, err := n.FetchFile(ctx, source, "homelab-marketplace.json", 2<<20)
	if err != nil {
		t.Fatalf("FetchFile on repo without flake.nix: %v", err)
	}
	if string(got) != body {
		t.Errorf("got %q, want %q", got, body)
	}
	if _, err := n.FetchFile(ctx, source, "link.json", 2<<20); !errors.Is(err, ErrFileInvalid) {
		t.Errorf("symlink in fetched repo: err = %v, want ErrFileInvalid", err)
	}
	if _, err := n.FetchFile(ctx, source, "homelab-marketplace.json", 4); !errors.Is(err, ErrFileInvalid) {
		t.Errorf("oversized file in fetched repo: err = %v, want ErrFileInvalid", err)
	}
	if _, err := n.FetchFile(ctx, source, "missing.json", 2<<20); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file in fetched repo: err = %v, want fs.ErrNotExist", err)
	}
}

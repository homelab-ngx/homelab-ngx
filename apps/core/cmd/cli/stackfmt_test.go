package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/stacks"
)

const unformattedManifest = `{
  "health": {
    "units": ["app.service"]
  },
  "grants": {
    "routes": [
      {
        "host": "app",
        "port": 8080
      }
    ]
  },
  "variables": [
    {
      "name": "OPT",
      "kind": "env",
      "description": "Optional.",
      "required": false
    }
  ],
  "nixpkgs": "nixos-unstable",
  "name": "app",
  "version": "1.0"
}`

func TestStacksFmtRewritesAndChecks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stacks.ManifestFile)
	if err := os.WriteFile(path, []byte(unformattedManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	// --check fails without modifying the file.
	err := runApp(t, "stacks", "fmt", "--check", dir)
	if err == nil || !strings.Contains(err.Error(), "needs formatting") {
		t.Fatalf("--check on unformatted: err = %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != unformattedManifest {
		t.Fatal("--check modified the file")
	}

	// fmt rewrites the file and prints its path.
	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "fmt", dir) })
	if err != nil {
		t.Fatalf("fmt: %v", err)
	}
	if strings.TrimSpace(out) != path {
		t.Fatalf("stdout = %q, want %q", out, path)
	}
	want, err := stacks.FormatManifest([]byte(unformattedManifest))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(want) {
		t.Fatalf("rewritten file:\n%s\nwant:\n%s", got, want)
	}

	// Running fmt again is a no-op and prints nothing.
	out, err = captureStdout(t, func() error { return runApp(t, "stacks", "fmt", dir) })
	if err != nil {
		t.Fatalf("second fmt: %v", err)
	}
	if out != "" {
		t.Fatalf("expected empty stdout on no-op, got %q", out)
	}

	// --check now passes.
	if err := runApp(t, "stacks", "fmt", "--check", dir); err != nil {
		t.Fatalf("--check on formatted: %v", err)
	}
}

func TestStacksFmtDefaultsToWorkingDirectoryAndAcceptsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stacks.ManifestFile)
	if err := os.WriteFile(path, []byte(unformattedManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)
	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "fmt") })
	if err != nil {
		t.Fatalf("fmt (cwd): %v", err)
	}
	if strings.TrimSpace(out) != stacks.ManifestFile {
		t.Fatalf("stdout = %q, want %q", out, stacks.ManifestFile)
	}

	// Explicit file path works too.
	if err := runApp(t, "stacks", "fmt", "--check", path); err != nil {
		t.Fatalf("fmt --check <file>: %v", err)
	}
}

func TestStacksFmtJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stacks.ManifestFile)
	if err := os.WriteFile(path, []byte(unformattedManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error { return runApp(t, "--json", "stacks", "fmt", dir) })
	if err != nil {
		t.Fatalf("--json fmt: %v", err)
	}
	var res struct {
		Path    string `json:"path"`
		Changed bool   `json:"changed"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if res.Path != path || !res.Changed {
		t.Fatalf("got %+v, want path=%q changed=true", res, path)
	}

	out, err = captureStdout(t, func() error { return runApp(t, "--json", "stacks", "fmt", "--check", dir) })
	if err != nil {
		t.Fatalf("--json fmt --check: %v", err)
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if res.Path != path || res.Changed {
		t.Fatalf("got %+v, want path=%q changed=false", res, path)
	}
}

func TestStacksFmtRefusesInvalidManifestAndExtraArgs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stacks.ManifestFile)
	bad := `{"version": "2.0", "name": "app", "nixpkgs": "nixos-unstable"}`
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runApp(t, "stacks", "fmt", dir); err == nil {
		t.Fatal("expected error for invalid manifest")
	}
	if got, _ := os.ReadFile(path); string(got) != bad {
		t.Fatal("invalid manifest was modified")
	}
	if err := runApp(t, "stacks", "fmt", dir, dir); err == nil {
		t.Fatal("expected usage error for extra args")
	}
}

func TestStacksFmtWarnsOnUnknownFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stacks.ManifestFile)
	raw := `{"version": "1.1", "name": "app", "nixpkgs": "nixos-unstable", "bogus": 1}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	_, stderr, err := captureOutput(t, func() error { return runApp(t, "stacks", "fmt", dir) })
	if err != nil {
		t.Fatalf("fmt with unknown field: %v", err)
	}
	if !strings.Contains(stderr, "Warning:") || !strings.Contains(stderr, `"bogus"`) {
		t.Fatalf("stderr = %q, want warning naming bogus", stderr)
	}
	if got, _ := os.ReadFile(path); string(got) != raw {
		t.Fatal("manifest with unknown field was modified")
	}

	stdout, stderr, err := captureOutput(t, func() error { return runApp(t, "--json", "stacks", "fmt", dir) })
	if err != nil {
		t.Fatalf("--json fmt with unknown field: %v", err)
	}
	if stderr != "" {
		t.Fatalf("expected empty stderr in --json mode, got %q", stderr)
	}
	var res struct {
		Path     string   `json:"path"`
		Changed  bool     `json:"changed"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if res.Path != path || res.Changed || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], `"bogus"`) {
		t.Fatalf("got %+v, want warning naming bogus", res)
	}
}

func TestStacksFmtWarnsOnFullRouteHostname(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stacks.ManifestFile)
	raw := `{
  "version": "1.0",
  "name": "app",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "routes": [{"host": "photos.example.net", "port": 2283}]
  }
}
`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	_, stderr, err := captureOutput(t, func() error { return runApp(t, "stacks", "fmt", dir) })
	if err != nil {
		t.Fatalf("fmt with full route hostname: %v", err)
	}
	if !strings.Contains(stderr, "Warning:") || !strings.Contains(stderr, "photos.example.net") || !strings.Contains(stderr, `"photos"`) {
		t.Fatalf("stderr = %q, want warning suggesting label photos", stderr)
	}

	// File is still formatted and keeps the full hostname so grant keys stay stable.
	formatted, _ := os.ReadFile(path)
	if !strings.Contains(string(formatted), "photos.example.net") {
		t.Fatalf("formatted manifest dropped full hostname:\n%s", formatted)
	}

	// --json reports the warning in warnings.
	stdout, stderr, err := captureOutput(t, func() error { return runApp(t, "--json", "stacks", "fmt", "--check", dir) })
	if err != nil {
		t.Fatalf("--json fmt --check: %v", err)
	}
	if stderr != "" {
		t.Fatalf("expected empty stderr in --json mode, got %q", stderr)
	}
	var res struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "photos.example.net") {
		t.Fatalf("warnings = %+v", res.Warnings)
	}
}

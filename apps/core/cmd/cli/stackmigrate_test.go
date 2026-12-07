package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrateManifestTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "homelab-stack.json")
	v15 := `{
  "version": 15,
  "name": "samba",
  "nixpkgs": "nixos-unstable",
  "ports": [{ "port": 445, "to": 1445, "from": ["lan"] }],
  "services": [{ "unit": "samba-smbd.service" }],
  "health": { "units": ["samba-smbd.service"] }
}
`
	if err := os.WriteFile(path, []byte(v15), 0o644); err != nil {
		t.Fatal(err)
	}

	// --check reports migration needed without rewriting.
	gotPath, changed, err := migrateManifestTarget(dir, true)
	if err == nil || !changed || gotPath != path {
		t.Fatalf("check = (%q, %v, %v), want error + changed", gotPath, changed, err)
	}
	afterCheck, _ := os.ReadFile(path)
	if string(afterCheck) != v15 {
		t.Fatal("--check modified the file")
	}

	// Migrate rewrites to v16.
	gotPath, changed, err = migrateManifestTarget(dir, false)
	if err != nil || !changed || gotPath != path {
		t.Fatalf("migrate = (%q, %v, %v)", gotPath, changed, err)
	}
	migrated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(migrated)
	for _, want := range []string{`"$schema": "https://homelab-ngx.com/schema/stack-1.json"`, `"version": "1.0"`, `"grants"`, `"stack_port": 1445`} {
		if !strings.Contains(text, want) {
			t.Errorf("migrated missing %s:\n%s", want, text)
		}
	}

	// Second check passes with changed=false.
	if _, changed, err := migrateManifestTarget(dir, true); err != nil || changed {
		t.Fatalf("second check = (%v, %v), want (false, nil)", changed, err)
	}
}

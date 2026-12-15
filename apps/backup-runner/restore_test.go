package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func setupRestoreFakeRestic(t *testing.T, metaJSON string) (binPath, logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "argv.log")
	metaFile := filepath.Join(dir, "meta.json")
	if err := os.WriteFile(metaFile, []byte(metaJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
echo "$@" >> "` + logPath + `"
cmd="$1"
shift
if [ "$cmd" = "cat" ] && [ "$1" = "config" ]; then
  echo '{"version":2,"id":"repo-v2"}'
  exit 0
fi
if [ "$cmd" = "dump" ]; then
  cat "` + metaFile + `"
  exit 0
fi
exit 1
`
	binPath = filepath.Join(dir, "restic")
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binPath, logPath
}

func TestRestoreMetaAndCleanup(t *testing.T) {
	meta := `{"format":1,"server_id":"s1"}`
	fakeRestic, logPath := setupRestoreFakeRestic(t, meta)
	t.Setenv("RESTIC_BIN", fakeRestic)

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.json")
	statePath := filepath.Join(dir, "state.json")
	metaOut := filepath.Join(dir, "out-server.json")
	spec := &runfile.Spec{
		Version: runfile.Version,
		Backup:  "restore-meta",
		Mode:    runfile.ModeRestoreMeta,
		WorkDir: dir,
		Restore: &runfile.RestoreSpec{Snapshot: "abcdef12", MetaPath: metaOut, MetaFile: runfile.MetaServerFile},
		Destinations: []runfile.Destination{
			{ID: 1, Name: "repo", Kind: runfile.KindRestic, Remote: "/tmp/repo", Password: "secret"},
		},
	}
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := realMain([]string{"--spec", specPath, "--state", statePath, "--mode", runfile.ModeRestoreMeta}, &stderr); code != exitOK {
		t.Fatalf("code = %d; stderr=%s", code, stderr.String())
	}
	if got, err := os.ReadFile(metaOut); err != nil || string(got) != meta {
		t.Fatalf("meta = %q (err %v)", got, err)
	}
	logged, _ := os.ReadFile(logPath)
	if !strings.Contains(string(logged), "dump --no-lock abcdef12 /homelab/server.json") {
		t.Fatalf("unexpected restic argv:\n%s", logged)
	}
	// The temporary password file must be cleaned up on exit.
	if _, err := os.Stat(filepath.Join(dir, "dest-1.restic.key")); !os.IsNotExist(err) {
		t.Fatalf("expected restic password file to be removed, err = %v", err)
	}

	// Any other file is refused before restic runs.
	spec.Restore.MetaFile = "/etc/shadow"
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		t.Fatal(err)
	}
	if code := realMain([]string{"--spec", specPath, "--state", statePath, "--mode", runfile.ModeRestoreMeta}, &stderr); code == exitOK {
		t.Fatal("an unknown meta file was read")
	}

	// Missing MetaPath is refused.
	spec.Restore.MetaFile = runfile.MetaStackFile
	spec.Restore.MetaPath = ""
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		t.Fatal(err)
	}
	if code := realMain([]string{"--spec", specPath, "--state", statePath, "--mode", runfile.ModeRestoreMeta}, &stderr); code == exitOK {
		t.Fatal("empty meta_path was accepted")
	}
}

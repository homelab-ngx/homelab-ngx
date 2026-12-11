package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func setupRestoreFakeRestic(t *testing.T, metaJSON string, failRestore bool) (binPath, logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "argv.log")
	metaFile := filepath.Join(dir, "stack.json")
	if err := os.WriteFile(metaFile, []byte(metaJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	failFlag := "0"
	if failRestore {
		failFlag = "1"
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
if [ "$cmd" = "restore" ]; then
  if [ "` + failFlag + `" = "1" ]; then
    echo '{"message_type":"exit_error","message":"disk full"}' >&2
    exit 1
  fi
  target=""
  while [ "$#" -gt 0 ]; do
    if [ "$1" = "--target" ]; then
      shift
      target="$1"
    fi
    shift
  done
  mkdir -p "$target"
  printf 'restored-file' > "$target/restored.txt"
  echo '{"message_type":"summary","files_restored":1,"bytes_restored":13}'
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

func TestRestoreMetaAndFolders(t *testing.T) {
	meta := `{"format":1,"stack":"app","commit":"1111111"}`
	fakeRestic, logPath := setupRestoreFakeRestic(t, meta, false)
	t.Setenv("RESTIC_BIN", fakeRestic)

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.json")
	statePath := filepath.Join(dir, "state.json")
	metaOut := filepath.Join(dir, "out-stack.json")
	targetDir := filepath.Join(dir, "target", "var", "lib", "app")

	spec := &runfile.Spec{
		Version: runfile.Version,
		Backup:  "restore",
		WorkDir: dir,
		Restore: &runfile.RestoreSpec{
			Snapshot: "abcdef12",
			MetaPath: metaOut,
			Folders: []runfile.RestoreFolder{
				{Key: "/var/lib/app", SnapshotPath: "/stack/var/lib/app", TargetPath: targetDir},
			},
		},
		Destinations: []runfile.Destination{
			{ID: 1, Name: "repo", Kind: runfile.KindRestic, Remote: "/tmp/repo", Password: "secret"},
		},
	}
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	code := realMain([]string{"--spec", specPath, "--state", statePath, "--restore"}, &stderr)
	if code != exitOK {
		t.Fatalf("code = %d, want %d; stderr=%s", code, exitOK, stderr.String())
	}

	gotMeta, err := os.ReadFile(metaOut)
	if err != nil || string(gotMeta) != meta {
		t.Fatalf("meta = %q (err %v), want %q", string(gotMeta), err, meta)
	}
	gotData, err := os.ReadFile(filepath.Join(targetDir, "restored.txt"))
	if err != nil || string(gotData) != "restored-file" {
		t.Fatalf("restored file = %q (err %v), want restored-file", string(gotData), err)
	}
	st, err := runfile.ReadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Restore == nil || st.Restore.Status != runfile.RestoreStatusOK || len(st.Restore.Folders) != 1 || st.Restore.Folders[0].Files != 1 || st.Restore.Folders[0].Bytes != 13 {
		t.Fatalf("state.Restore = %+v", st.Restore)
	}
	logged, _ := os.ReadFile(logPath)
	if !strings.Contains(string(logged), "restore --no-lock --json abcdef12:/stack/var/lib/app --target "+targetDir) {
		t.Fatalf("unexpected restic argv:\n%s", string(logged))
	}
}

func TestRestoreFailureReportedInState(t *testing.T) {
	fakeRestic, _ := setupRestoreFakeRestic(t, `{"format":1}`, true)
	t.Setenv("RESTIC_BIN", fakeRestic)

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.json")
	statePath := filepath.Join(dir, "state.json")

	spec := &runfile.Spec{
		Version: runfile.Version,
		Backup:  "restore",
		WorkDir: dir,
		Restore: &runfile.RestoreSpec{
			Snapshot: "abcdef12",
			Folders: []runfile.RestoreFolder{
				{Key: "/var/lib/app", SnapshotPath: "/stack/var/lib/app", TargetPath: filepath.Join(dir, "out")},
			},
		},
		Destinations: []runfile.Destination{
			{ID: 1, Name: "repo", Kind: runfile.KindRestic, Remote: "/tmp/repo", Password: "secret"},
		},
	}
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	code := realMain([]string{"--spec", specPath, "--state", statePath, "--restore"}, &stderr)
	if code != exitFailed {
		t.Fatalf("code = %d, want %d", code, exitFailed)
	}
	st, err := runfile.ReadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Restore == nil || st.Restore.Status != runfile.RestoreStatusError || !strings.Contains(st.Restore.Error, "disk full") {
		t.Fatalf("state.Restore = %+v", st.Restore)
	}
}

func TestRestoreMetaServerFile(t *testing.T) {
	meta := `{"format":1,"server_id":"s1"}`
	fakeRestic, logPath := setupRestoreFakeRestic(t, meta, false)
	t.Setenv("RESTIC_BIN", fakeRestic)

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.json")
	statePath := filepath.Join(dir, "state.json")
	metaOut := filepath.Join(dir, "out-server.json")
	spec := &runfile.Spec{
		Version: runfile.Version,
		Backup:  "restore-meta",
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
	if code := realMain([]string{"--spec", specPath, "--state", statePath, "--restore"}, &stderr); code != exitOK {
		t.Fatalf("code = %d; stderr=%s", code, stderr.String())
	}
	if got, err := os.ReadFile(metaOut); err != nil || string(got) != meta {
		t.Fatalf("meta = %q (err %v)", got, err)
	}
	logged, _ := os.ReadFile(logPath)
	if !strings.Contains(string(logged), "dump --no-lock abcdef12 /homelab/server.json") {
		t.Fatalf("unexpected restic argv:\n%s", logged)
	}

	// Any other file is refused before restic runs.
	spec.Restore.MetaFile = "/etc/shadow"
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		t.Fatal(err)
	}
	if code := realMain([]string{"--spec", specPath, "--state", statePath, "--restore"}, &stderr); code == exitOK {
		t.Fatal("an unknown meta file was read")
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

type browseFixture struct {
	ConfigCode int
	ConfigJSON string
	Snapshots  []map[string]any
	Dumps      map[string]string // "<snapID>|<filePath>" -> JSON body
	LS         map[string]string // "<snapID>" -> JSONL output
}

func setupBrowseFakeRestic(t *testing.T, fx browseFixture) (binPath, logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "argv.log")

	if fx.ConfigJSON == "" {
		fx.ConfigJSON = `{"version":2,"id":"repo-v2"}`
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(fx.ConfigJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	snapsJSON, err := json.Marshal(fx.Snapshots)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "snapshots.json"), snapsJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	dumpDir := filepath.Join(dir, "dumps")
	lsDir := filepath.Join(dir, "ls")
	_ = os.MkdirAll(dumpDir, 0o700)
	_ = os.MkdirAll(lsDir, 0o700)
	for k, v := range fx.Dumps {
		safe := strings.NewReplacer("|", "__", "/", "_").Replace(k)
		if err := os.WriteFile(filepath.Join(dumpDir, safe), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range fx.LS {
		if err := os.WriteFile(filepath.Join(lsDir, k), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	script := `#!/bin/sh
echo "$@" >> "` + logPath + `"
cmd="$1"
case "$cmd" in
  cat)
    code="` + itoa(fx.ConfigCode) + `"
    if [ "$code" != "0" ]; then
      if [ "$code" = "10" ]; then
        echo '{"message_type":"exit_error","code":10,"message":"Fatal: repository does not exist"}'
      elif [ "$code" = "12" ]; then
        echo '{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}'
      else
        echo '{"message_type":"exit_error","code":1,"message":"Fatal: backend unreachable"}'
      fi
      exit "$code"
    fi
    cat "` + filepath.Join(dir, "config.json") + `"
    exit 0
    ;;
  snapshots)
    cat "` + filepath.Join(dir, "snapshots.json") + `"
    exit 0
    ;;
  dump)
    # dump --no-lock <snapID> <filePath>
    snap="$3"
    fp="$4"
    echo "repository opened (version 2)" >&2
    safe=$(printf '%s__%s' "$snap" "$fp" | tr '/' '_')
    if [ -f "` + dumpDir + `/$safe" ]; then
      cat "` + dumpDir + `/$safe"
      exit 0
    fi
    echo "file not found" >&2
    exit 1
    ;;
  ls)
    # ls --no-lock --json --recursive <snapID> [/stack]
    snap="$5"
    if [ -f "` + lsDir + `/$snap" ]; then
      cat "` + lsDir + `/$snap"
      exit 0
    fi
    exit 0
    ;;
esac
echo "unexpected command: $*" >&2
exit 2
`
	binPath = filepath.Join(dir, "restic")
	if err := os.WriteFile(binPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESTIC_BIN", binPath)
	return binPath, logPath
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func runBrowseSpec(t *testing.T, bs runfile.BrowseSpec) (*runfile.State, int) {
	t.Helper()
	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.json")
	statePath := filepath.Join(dir, "state.json")
	spec := &runfile.Spec{
		Version:  runfile.Version,
		Backup:   "browse",
		WorkDir:  dir,
		CacheDir: filepath.Join(dir, "cache"),
		Browse:   &bs,
		Destinations: []runfile.Destination{{
			ID:         1,
			Name:       "offsite",
			Kind:       runfile.KindRestic,
			Repository: filepath.Join(dir, "repo"),
			Password:   "secret-pass",
		}},
	}
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := realMain([]string{"--spec", specPath, "--state", statePath, "--browse"}, &stderr)
	st, err := runfile.ReadState(statePath)
	if err != nil {
		t.Fatalf("read state (exit %d, stderr=%s): %v", code, stderr.String(), err)
	}
	return st, code
}

func sampleBrowseFixture() browseFixture {
	t1 := "2026-12-08T04:00:00Z"
	t2 := "2026-12-09T04:00:00Z"
	t3 := "2026-12-10T04:00:00Z"
	return browseFixture{
		Snapshots: []map[string]any{
			{
				"id":       "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111",
				"short_id": "aaaa1111",
				"time":     t2,
				"hostname": "srv-live-uuid",
				"tags":     []string{"homelab-ngx", "stack=immich", "backup=nightly"},
				"paths":    []string{"/homelab", "/stack/state", "/stack/photos"},
				"summary":  map[string]any{"total_bytes_processed": 50000, "total_files_processed": 12},
			},
			{
				"id":       "bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222",
				"short_id": "bbbb2222",
				"time":     t3,
				"hostname": "srv-live-uuid",
				"tags":     []string{"homelab-ngx", "stack=immich", "backup=nightly"},
				"paths":    []string{"/homelab", "/stack/state", "/stack/photos"},
				"summary":  map[string]any{"total_bytes_processed": 64000, "total_files_processed": 15},
			},
			{
				"id":       "cccc3333cccc3333cccc3333cccc3333cccc3333cccc3333cccc3333cccc3333",
				"short_id": "cccc3333",
				"time":     t3,
				"hostname": "srv-live-uuid",
				"tags":     []string{"homelab-ngx", "server", "backup=nightly"},
				"paths":    []string{"/homelab"},
				"summary":  map[string]any{"total_bytes_processed": 4096, "total_files_processed": 1},
			},
			{
				"id":       "dddd4444dddd4444dddd4444dddd4444dddd4444dddd4444dddd4444dddd4444",
				"short_id": "dddd4444",
				"time":     t3,
				"hostname": "srv-live-uuid",
				"tags":     []string{"homelab-ngx", "path=/pool/documents", "backup=docs"},
				"paths":    []string{"/pool/documents"},
				"summary":  map[string]any{"total_bytes_processed": 123456, "total_files_processed": 40},
			},
			{
				"id":       "eeee5555eeee5555eeee5555eeee5555eeee5555eeee5555eeee5555eeee5555",
				"short_id": "eeee5555",
				"time":     t1,
				"hostname": "srv-old-uuid",
				"tags":     []string{"homelab-ngx", "stack=mealie", "backup=daily"},
				"paths":    []string{"/homelab", "/stack/state"},
				"summary":  map[string]any{"total_bytes_processed": 9000, "total_files_processed": 3},
			},
			// Legacy snapshot WITHOUT homelab-ngx tag: MUST be completely ignored (D20).
			{
				"id":       "ffff6666ffff6666ffff6666ffff6666ffff6666ffff6666ffff6666ffff6666",
				"short_id": "ffff6666",
				"time":     t3,
				"hostname": "legacy-box",
				"tags":     []string{"backup=old"},
				"paths":    []string{"/pool/immich"},
				"summary":  map[string]any{"total_bytes_processed": 999999, "total_files_processed": 99},
			},
		},
		Dumps: map[string]string{
			"bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222|/homelab/stack.json": `{
				"format": 1,
				"stack": "immich",
				"label": "Photos",
				"source": "github:homelab-ngx/stack-immich",
				"commit": "1234567890abcdef1234567890abcdef12345678",
				"nixpkgs": "nixos-26.05",
				"nixpkgs_rev": "abcdef1234567890",
				"min_version": "1.4",
				"core_version": "0.7.10",
				"server_id": "srv-live-uuid",
				"server_name": "homelab-main",
				"variables": [{"name":"DB_PASSWORD","value":"SUPER-SECRET-SHOULD-NOT-LEAK","secret":true}],
				"skipped_folders": ["thumbs"],
				"folders": [
					{"key":"state","label":"App data","kind":"state","host_path":"/cache/immich","snapshot_path":"/stack/state"},
					{"key":"photos","label":"Library","kind":"path_variable","host_path":"/pool/photos","variable":"UPLOAD_DIR","snapshot_path":"/stack/photos"}
				]
			}`,
			"cccc3333cccc3333cccc3333cccc3333cccc3333cccc3333cccc3333cccc3333|/homelab/server.json": `{
				"format": 1,
				"core_version": "0.7.10",
				"server_id": "srv-live-uuid",
				"server_name": "homelab-main",
				"backups": {"destinations":[{"name":"offsite","restic":{"password":"SECRET-REPO-PW"}}],"jobs":[{"name":"nightly"},{"name":"docs"}]},
				"notifications": [{"name":"ntfy","token":"SECRET-TOKEN"}],
				"host_settings": [{"section":"domain","secret":"SECRET-DNS"}],
				"arrays": [{"uuid":"u1"},{"uuid":"u2"}],
				"ssh_keys": {"keys":[{"name":"deploy","private_key":"SECRET-SSH-KEY"}]}
			}`,
			"eeee5555eeee5555eeee5555eeee5555eeee5555eeee5555eeee5555eeee5555|/homelab/stack.json": `{
				"format": 2,
				"stack": "mealie",
				"label": "Mealie",
				"commit": "deadbeef00001111",
				"core_version": "0.9.0",
				"server_id": "srv-old-uuid",
				"server_name": "old-box",
				"folders": [
					{"key":"state","label":"State","kind":"state","host_path":"/cache/mealie","snapshot_path":"/stack/state"}
				]
			}`,
		},
		LS: map[string]string{
			"bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222": strings.Join([]string{
				`{"struct_type":"snapshot","id":"bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222"}`,
				`{"struct_type":"node","type":"dir","path":"/stack"}`,
				`{"struct_type":"node","type":"dir","path":"/stack/state"}`,
				`{"struct_type":"node","type":"file","path":"/stack/state/pg.sql","size":4000}`,
				`{"struct_type":"node","type":"file","path":"/stack/state/sub/cfg.yml","size":1000}`,
				`{"struct_type":"node","type":"dir","path":"/stack/photos"}`,
				`{"struct_type":"node","type":"file","path":"/stack/photos/2026/a.jpg","size":40000}`,
				`{"struct_type":"node","type":"file","path":"/stack/photos/2026/b.jpg","size":19000}`,
			}, "\n") + "\n",
			"eeee5555eeee5555eeee5555eeee5555eeee5555eeee5555eeee5555eeee5555": strings.Join([]string{
				`{"struct_type":"node","type":"dir","path":"/stack/state"}`,
				`{"struct_type":"node","type":"file","path":"/stack/state/data.db","size":9000}`,
			}, "\n") + "\n",
		},
	}
}

func TestBrowseFlagMismatch(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.json")
	statePath := filepath.Join(dir, "state.json")
	spec := &runfile.Spec{
		Version:      runfile.Version,
		Backup:       "browse",
		WorkDir:      dir,
		Browse:       &runfile.BrowseSpec{Mode: runfile.BrowseModeServers},
		Destinations: []runfile.Destination{{ID: 1, Name: "d", Kind: runfile.KindRestic, Repository: dir}},
	}
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := realMain([]string{"--spec", specPath, "--state", statePath}, &stderr); code != exitUsage {
		t.Fatalf("expected exitUsage (%d), got %d (%s)", exitUsage, code, stderr.String())
	}
}

func TestBrowseServersIgnoresNonHomelabTags(t *testing.T) {
	_, logPath := setupBrowseFakeRestic(t, sampleBrowseFixture())
	st, code := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeServers})
	if code != exitOK || st.Browse == nil || st.Browse.Status != runfile.BrowseStatusOK {
		t.Fatalf("browse servers failed: code=%d browse=%+v", code, st.Browse)
	}
	if len(st.Browse.Servers) != 2 {
		t.Fatalf("expected 2 servers (ignoring untagged legacy-box), got %+v", st.Browse.Servers)
	}
	live := st.Browse.Servers[0]
	if live.ServerID != "srv-live-uuid" || live.ServerName != "homelab-main" || live.CoreVersion != "0.7.10" {
		t.Fatalf("unexpected live server: %+v", live)
	}
	if live.StackCount != 1 || live.PathCount != 1 || live.ServerSnapshots != 1 || live.TotalSnapshots != 4 {
		t.Fatalf("unexpected live counts: %+v", live)
	}
	old := st.Browse.Servers[1]
	if old.ServerID != "srv-old-uuid" || old.ServerName != "old-box" || old.CoreVersion != "0.9.0" || old.StackCount != 1 {
		t.Fatalf("unexpected old server: %+v", old)
	}
	logBytes, _ := os.ReadFile(logPath)
	if !strings.Contains(string(logBytes), "--no-lock") {
		t.Fatalf("expected --no-lock in restic invocations:\n%s", string(logBytes))
	}
}

func TestBrowseServerStacksPathsAndServerSnapshots(t *testing.T) {
	setupBrowseFakeRestic(t, sampleBrowseFixture())
	st, code := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeServer, ServerID: "srv-live-uuid"})
	if code != exitOK || st.Browse == nil || st.Browse.Server == nil {
		t.Fatalf("browse server failed: code=%d browse=%+v", code, st.Browse)
	}
	srv := st.Browse.Server
	if srv.ServerName != "homelab-main" || srv.CoreVersion != "0.7.10" {
		t.Fatalf("unexpected server header: %+v", srv)
	}
	if len(srv.Stacks) != 1 {
		t.Fatalf("expected 1 stack, got %+v", srv.Stacks)
	}
	sk := srv.Stacks[0]
	if sk.Stack != "immich" || sk.Label != "Photos" || sk.Commit != "1234567890abcdef1234567890abcdef12345678" ||
		sk.Size != 64000 || sk.SnapshotCount != 2 || sk.LatestSnapshotID != "bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222" {
		t.Fatalf("unexpected stack summary: %+v", sk)
	}
	if len(srv.ServerSnapshots) != 1 || srv.ServerSnapshots[0].ShortID != "cccc3333" {
		t.Fatalf("unexpected server snapshots: %+v", srv.ServerSnapshots)
	}
	if len(srv.Paths) != 1 || srv.Paths[0].Path != "/pool/documents" || srv.Paths[0].Size != 123456 {
		t.Fatalf("unexpected custom paths: %+v", srv.Paths)
	}

	// Unknown or legacy-only server must return not_found.
	stMissing, codeMissing := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeServer, ServerID: "legacy-box"})
	if codeMissing == exitOK || stMissing.Browse == nil || stMissing.Browse.Status != runfile.BrowseStatusNotFound {
		t.Fatalf("expected not_found for legacy-box, got code=%d browse=%+v", codeMissing, stMissing.Browse)
	}
}

func TestBrowseStackSnapshotsSortedNewestFirst(t *testing.T) {
	setupBrowseFakeRestic(t, sampleBrowseFixture())
	st, code := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeStack, ServerID: "srv-live-uuid", Stack: "immich"})
	if code != exitOK || st.Browse == nil || st.Browse.Stack == nil {
		t.Fatalf("browse stack failed: code=%d browse=%+v", code, st.Browse)
	}
	sk := st.Browse.Stack
	if sk.Label != "Photos" || sk.ServerName != "homelab-main" || len(sk.Snapshots) != 2 {
		t.Fatalf("unexpected stack detail: %+v", sk)
	}
	if sk.Snapshots[0].ShortID != "bbbb2222" || sk.Snapshots[1].ShortID != "aaaa1111" {
		t.Fatalf("snapshots not sorted newest first: %+v", sk.Snapshots)
	}
}

func TestBrowseSnapshotStackServerPathAndSecretsRedacted(t *testing.T) {
	setupBrowseFakeRestic(t, sampleBrowseFixture())

	// 1. Stack snapshot by short ID: verifies folder size aggregation and no secrets leaked.
	st, code := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeSnapshot, Snapshot: "bbbb2222"})
	if code != exitOK || st.Browse == nil || st.Browse.Snapshot == nil {
		t.Fatalf("browse stack snapshot failed: code=%d browse=%+v", code, st.Browse)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), "SUPER-SECRET-SHOULD-NOT-LEAK") {
		t.Fatalf("secret variable leaked into browse state!")
	}
	snap := st.Browse.Snapshot
	if snap.Kind != runfile.BrowseKindStack || snap.Stack != "immich" || snap.Label != "Photos" || snap.NewerFormat {
		t.Fatalf("unexpected stack snapshot: %+v", snap)
	}
	if len(snap.Folders) != 2 {
		t.Fatalf("expected 2 folders, got %+v", snap.Folders)
	}
	if snap.Folders[0].Key != "state" || snap.Folders[0].Size != 5000 || snap.Folders[0].Files != 2 {
		t.Fatalf("unexpected state folder: %+v", snap.Folders[0])
	}
	if snap.Folders[1].Key != "photos" || snap.Folders[1].Size != 59000 || snap.Folders[1].Files != 2 || snap.Folders[1].Variable != "UPLOAD_DIR" {
		t.Fatalf("unexpected photos folder: %+v", snap.Folders[1])
	}

	// 2. Newer format stack snapshot flags NewerFormat = true without failing browse.
	stNewer, codeNewer := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeSnapshot, Snapshot: "eeee5555"})
	if codeNewer != exitOK || stNewer.Browse == nil || stNewer.Browse.Snapshot == nil || !stNewer.Browse.Snapshot.NewerFormat {
		t.Fatalf("expected newer_format=true for format 2 snapshot, got code=%d browse=%+v", codeNewer, stNewer.Browse)
	}

	// 3. Server snapshot: verifies section counts and no secrets leaked.
	stSrv, codeSrv := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeSnapshot, Snapshot: "cccc3333"})
	if codeSrv != exitOK || stSrv.Browse == nil || stSrv.Browse.Snapshot == nil {
		t.Fatalf("browse server snapshot failed: code=%d browse=%+v", codeSrv, stSrv.Browse)
	}
	rawSrv, _ := json.Marshal(stSrv)
	for _, secret := range []string{"SECRET-REPO-PW", "SECRET-TOKEN", "SECRET-DNS", "SECRET-SSH-KEY"} {
		if strings.Contains(string(rawSrv), secret) {
			t.Fatalf("server secret %q leaked into browse state!", secret)
		}
	}
	if stSrv.Browse.Snapshot.Kind != runfile.BrowseKindServer || len(stSrv.Browse.Snapshot.Sections) != 5 {
		t.Fatalf("unexpected server snapshot: %+v", stSrv.Browse.Snapshot)
	}
	if stSrv.Browse.Snapshot.Sections[0].Kind != "backups" || stSrv.Browse.Snapshot.Sections[0].Count != 2 {
		t.Fatalf("unexpected backups section: %+v", stSrv.Browse.Snapshot.Sections[0])
	}

	// 4. Custom path snapshot.
	stPath, codePath := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeSnapshot, Snapshot: "dddd4444"})
	if codePath != exitOK || stPath.Browse == nil || stPath.Browse.Snapshot == nil {
		t.Fatalf("browse path snapshot failed: code=%d browse=%+v", codePath, stPath.Browse)
	}
	if stPath.Browse.Snapshot.Kind != runfile.BrowseKindPath || stPath.Browse.Snapshot.Path != "/pool/documents" || stPath.Browse.Snapshot.Size != 123456 {
		t.Fatalf("unexpected path snapshot: %+v", stPath.Browse.Snapshot)
	}

	// 5. Legacy snapshot WITHOUT homelab-ngx tag must be rejected as not_found (D20).
	stLegacy, codeLegacy := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeSnapshot, Snapshot: "ffff6666"})
	if codeLegacy == exitOK || stLegacy.Browse == nil || stLegacy.Browse.Status != runfile.BrowseStatusNotFound {
		t.Fatalf("expected not_found for untagged snapshot ffff6666, got code=%d browse=%+v", codeLegacy, stLegacy.Browse)
	}
}

func TestBrowseRepoErrors(t *testing.T) {
	t.Run("old format v1", func(t *testing.T) {
		setupBrowseFakeRestic(t, browseFixture{ConfigJSON: `{"version":1,"id":"old"}`})
		st, code := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeServers})
		if code == exitOK || st.Browse == nil || st.Browse.Status != runfile.BrowseStatusOldFormat {
			t.Fatalf("expected old_format, got code=%d browse=%+v", code, st.Browse)
		}
		if !strings.Contains(st.Browse.Error, "restic migrate upgrade_repo_v2") {
			t.Fatalf("expected upgrade_repo_v2 guidance, got %q", st.Browse.Error)
		}
	})
	t.Run("wrong password", func(t *testing.T) {
		setupBrowseFakeRestic(t, browseFixture{ConfigCode: 12})
		st, code := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeServers})
		if code == exitOK || st.Browse == nil || st.Browse.Status != runfile.BrowseStatusWrongPass {
			t.Fatalf("expected wrong_password, got code=%d browse=%+v", code, st.Browse)
		}
	})
	t.Run("not found", func(t *testing.T) {
		setupBrowseFakeRestic(t, browseFixture{ConfigCode: 10})
		st, code := runBrowseSpec(t, runfile.BrowseSpec{Mode: runfile.BrowseModeServers})
		if code == exitOK || st.Browse == nil || st.Browse.Status != runfile.BrowseStatusRepoNotFound {
			t.Fatalf("expected repo_not_found, got code=%d browse=%+v", code, st.Browse)
		}
	})
}

func TestBrowseRealRestic(t *testing.T) {
	resticPath, err := exec.LookPath("restic")
	if err != nil {
		t.Skip("restic not in PATH")
	}
	t.Setenv("RESTIC_BIN", resticPath)

	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	env := append(os.Environ(), "RESTIC_REPOSITORY="+repo, "RESTIC_PASSWORD=test-pw", "RESTIC_CACHE_DIR="+filepath.Join(dir, "cache"))
	run := func(cwd string, args ...string) {
		t.Helper()
		cmd := exec.Command(resticPath, args...)
		cmd.Dir = cwd
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restic %v: %v\n%s", args, err, string(out))
		}
	}
	run("", "init", "--repository-version", "2")

	// Create a real stack snapshot with /homelab/stack.json and /stack/{state,media}.
	stage := filepath.Join(dir, "stage")
	_ = os.MkdirAll(filepath.Join(stage, "homelab"), 0o700)
	_ = os.MkdirAll(filepath.Join(stage, "stack", "state"), 0o700)
	_ = os.MkdirAll(filepath.Join(stage, "stack", "media", "nested"), 0o700)
	stackJSON := `{"format":1,"stack":"photos","label":"Photos","commit":"1122334455667788","core_version":"0.7.10","server_id":"srv-real-1","server_name":"box-real","taken_at":"` + time.Now().UTC().Format(time.RFC3339) + `","folders":[{"key":"state","label":"App data","kind":"state","host_path":"/cache/photos","snapshot_path":"/stack/state"},{"key":"media","label":"Library","kind":"path_variable","host_path":"/pool/photos","variable":"PHOTOS_DIR","snapshot_path":"/stack/media"}]}`
	_ = os.WriteFile(filepath.Join(stage, "homelab", "stack.json"), []byte(stackJSON), 0o600)
	_ = os.WriteFile(filepath.Join(stage, "stack", "state", "db.bin"), bytes.Repeat([]byte("a"), 3000), 0o600)
	_ = os.WriteFile(filepath.Join(stage, "stack", "media", "nested", "pic.jpg"), bytes.Repeat([]byte("b"), 7000), 0o600)
	run(stage, "backup", "--host", "srv-real-1", "--tag", "homelab-ngx", "--tag", "stack=photos", "--tag", "backup=nightly", "homelab", "stack/state", "stack/media")

	// Also add an untagged legacy snapshot that must NOT appear in browse.
	legacy := filepath.Join(dir, "legacy")
	_ = os.MkdirAll(legacy, 0o700)
	_ = os.WriteFile(filepath.Join(legacy, "old.txt"), []byte("legacy"), 0o600)
	run("", "backup", "--host", "legacy-host", legacy)

	runSpec := func(bs runfile.BrowseSpec) *runfile.BrowseResult {
		t.Helper()
		wd := t.TempDir()
		sp := filepath.Join(wd, "spec.json")
		stp := filepath.Join(wd, "state.json")
		spec := &runfile.Spec{
			Version:      runfile.Version,
			Backup:       "browse",
			WorkDir:      wd,
			CacheDir:     filepath.Join(dir, "cache"),
			Browse:       &bs,
			Destinations: []runfile.Destination{{ID: 1, Name: "local", Kind: runfile.KindRestic, Repository: repo, Password: "test-pw"}},
		}
		if err := runfile.WriteSpec(sp, spec); err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		code := realMain([]string{"--spec", sp, "--state", stp, "--browse"}, &stderr)
		st, err := runfile.ReadState(stp)
		if err != nil {
			t.Fatalf("read state (exit %d, stderr=%s): %v", code, stderr.String(), err)
		}
		if code != exitOK || st.Browse == nil || st.Browse.Status != runfile.BrowseStatusOK {
			t.Fatalf("real restic browse %s failed: code=%d browse=%+v stderr=%s", bs.Mode, code, st.Browse, stderr.String())
		}
		return st.Browse
	}

	resServers := runSpec(runfile.BrowseSpec{Mode: runfile.BrowseModeServers})
	if len(resServers.Servers) != 1 || resServers.Servers[0].ServerID != "srv-real-1" || resServers.Servers[0].ServerName != "box-real" {
		t.Fatalf("unexpected real servers: %+v", resServers.Servers)
	}

	resServer := runSpec(runfile.BrowseSpec{Mode: runfile.BrowseModeServer, ServerID: "srv-real-1"})
	if len(resServer.Server.Stacks) != 1 || resServer.Server.Stacks[0].Stack != "photos" || resServer.Server.Stacks[0].Commit != "1122334455667788" {
		t.Fatalf("unexpected real server detail: %+v", resServer.Server)
	}

	resStack := runSpec(runfile.BrowseSpec{Mode: runfile.BrowseModeStack, ServerID: "srv-real-1", Stack: "photos"})
	if len(resStack.Stack.Snapshots) != 1 {
		t.Fatalf("unexpected real stack snapshots: %+v", resStack.Stack)
	}
	snapID := resStack.Stack.Snapshots[0].ShortID

	resSnap := runSpec(runfile.BrowseSpec{Mode: runfile.BrowseModeSnapshot, Snapshot: snapID})
	if len(resSnap.Snapshot.Folders) != 2 {
		t.Fatalf("unexpected real folders: %+v", resSnap.Snapshot.Folders)
	}
	if resSnap.Snapshot.Folders[0].Size != 3000 || resSnap.Snapshot.Folders[1].Size != 7000 {
		t.Fatalf("unexpected real folder sizes: %+v", resSnap.Snapshot.Folders)
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func (e *env) runRestorePlan(spec *runfile.Spec) (int, *runfile.State, string) {
	e.t.Helper()
	p := filepath.Join(e.dir, "restore-plan-spec.json")
	if err := runfile.WriteSpec(p, spec); err != nil {
		e.t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := realMain([]string{"--spec", p, "--state", e.state, "--restore-plan"}, &stderr)
	st, err := runfile.ReadState(e.state)
	if err != nil {
		e.t.Fatalf("read restore-plan state (exit %d): %v\nstderr:\n%s", code, err, stderr.String())
	}
	return code, st, stderr.String()
}

func (e *env) runRestoreStacks(spec *runfile.Spec) (int, *runfile.State, string) {
	e.t.Helper()
	p := filepath.Join(e.dir, "restore-spec.json")
	if err := runfile.WriteSpec(p, spec); err != nil {
		e.t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := realMain([]string{"--spec", p, "--state", e.state, "--restore-stacks"}, &stderr)
	st, err := runfile.ReadState(e.state)
	if err != nil {
		e.t.Fatalf("read restore state (exit %d): %v\nstderr:\n%s", code, err, stderr.String())
	}
	return code, st, stderr.String()
}

func TestRestorePlanResolvesLatestAndFolderSizes(t *testing.T) {
	e := newEnv(t)
	d := e.restic(1, "repo", false)
	os.MkdirAll(d.Repository, 0o700)
	os.WriteFile(filepath.Join(d.Repository, "config"), nil, 0o600)

	tOld := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	tNew := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	snaps, _ := json.Marshal([]resticSnapshot{
		{ID: "aaa111110000", ShortID: "aaa11111", Time: tOld, Hostname: "srv-1", Tags: []string{"homelab-ngx", "stack=pgcheck"}},
		{ID: "bbb222220000", ShortID: "bbb22222", Time: tNew, Hostname: "srv-1", Tags: []string{"homelab-ngx", "stack=pgcheck"}},
		{ID: "ccc333330000", ShortID: "ccc33333", Time: tNew, Hostname: "srv-1", Tags: []string{"homelab-ngx", "stack=immich"}},
	})
	t.Setenv("FAKE_RESTIC_SNAPSHOTS", string(snaps))

	pgMeta := `{"format":1,"stack":"pgcheck","core_version":"0.7.10","folders":[{"key":"PGDATA","snapshot_path":"/stack/PGDATA"},{"key":"/var/backup/pgcheck","snapshot_path":"/stack/var/backup/pgcheck"}]}`
	imMeta := `{"format":1,"stack":"immich","core_version":"0.7.10","folders":[{"key":"IMMICH_DATA","snapshot_path":"/stack/IMMICH_DATA"}]}`
	meta, _ := json.Marshal(map[string]string{
		"bbb222220000:/homelab/stack.json": pgMeta,
		"ccc333330000:/homelab/stack.json": imMeta,
	})
	t.Setenv("FAKE_RESTIC_META", string(meta))

	pgLS := strings.Join([]string{
		`{"message_type":"node","type":"dir","path":"/stack/PGDATA","uid":2000,"gid":2000,"mode":2147484096}`,
		`{"message_type":"node","type":"file","path":"/stack/PGDATA/base.dat","size":4096}`,
		`{"message_type":"node","type":"file","path":"/stack/PGDATA/wal.dat","size":1024}`,
		`{"message_type":"node","type":"file","path":"/stack/var/backup/pgcheck/dump.sql","size":512}`,
	}, "\n")
	imLS := `{"message_type":"node","type":"file","path":"/stack/IMMICH_DATA/a.jpg","size":8192}`
	lsMap, _ := json.Marshal(map[string]string{
		"bbb222220000:/stack": pgLS,
		"ccc333330000:/stack": imLS,
	})
	t.Setenv("FAKE_RESTIC_LS", string(lsMap))

	e.spec.RestorePlan = &runfile.RestorePlanSpec{ServerID: "srv-1", AllStacks: true}
	e.spec.Destinations = []runfile.Destination{d}

	code, st, stderr := e.runRestorePlan(e.spec)
	if code != exitOK || st.RestorePlan == nil {
		t.Fatalf("restore-plan exit=%d plan=%+v stderr=%s", code, st.RestorePlan, stderr)
	}
	if len(st.RestorePlan.Stacks) != 2 {
		t.Fatalf("stacks = %d, want 2: %+v", len(st.RestorePlan.Stacks), st.RestorePlan.Stacks)
	}
	// Sorted alphabetically: immich then pgcheck.
	im := st.RestorePlan.Stacks[0]
	pg := st.RestorePlan.Stacks[1]
	if im.Stack != "immich" || im.SnapshotID != "ccc333330000" || im.FolderSizes["/stack/IMMICH_DATA"] != 8192 {
		t.Errorf("immich plan = %+v", im)
	}
	if pg.Stack != "pgcheck" || pg.SnapshotID != "bbb222220000" {
		t.Errorf("pgcheck plan = %+v, want newest bbb222220000", pg)
	}
	if pg.FolderSizes["/stack/PGDATA"] != 5120 || pg.FolderSizes["/stack/var/backup/pgcheck"] != 512 {
		t.Errorf("pgcheck folder sizes = %+v, want 5120 and 512", pg.FolderSizes)
	}
}

func TestRestoreFolderExtractsAndAppliesRootMode(t *testing.T) {
	e := newEnv(t)
	d := e.restic(1, "repo", false)
	os.MkdirAll(d.Repository, 0o700)
	os.WriteFile(filepath.Join(d.Repository, "config"), nil, 0o600)

	target := filepath.Join(e.dir, "restored-pgdata")
	uid, gid := os.Getuid(), os.Getgid()
	lsLine := fmt.Sprintf(`{"message_type":"node","type":"dir","path":"/stack/PGDATA","uid":%d,"gid":%d,"mode":%d}`, uid, gid, uint32(os.ModeDir|0o700))
	lsMap, _ := json.Marshal(map[string]string{
		"bbb222220000:/stack/PGDATA": lsLine,
	})
	t.Setenv("FAKE_RESTIC_LS", string(lsMap))

	e.spec.RestoreStacks = &runfile.RestoreStacksSpec{
		Stack:      "pgcheck",
		SnapshotID: "bbb222220000",
		Folders: []runfile.RestoreStackFolderSpec{
			{Key: "PGDATA", Label: "PostgreSQL", SnapshotPath: "/stack/PGDATA", TargetPath: target},
		},
	}
	e.spec.Destinations = []runfile.Destination{d}

	code, st, stderr := e.runRestoreStacks(e.spec)
	if code != exitOK || st.Result != runfile.ResultSuccess {
		t.Fatalf("restore exit=%d result=%s err=%s stderr=%s", code, st.Result, st.Error, stderr)
	}
	b, err := os.ReadFile(filepath.Join(target, "restored.txt"))
	if err != nil || string(b) != "restored-data\n" {
		t.Fatalf("restored file = %q, err=%v", string(b), err)
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat target: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		t.Errorf("target mode = %o, want 0700", perm)
	}
	if len(st.Items) != 2 || st.Items[1].Files != 2 || st.Items[1].Bytes != 2048 {
		t.Errorf("items = %+v, want 2 files / 2048 bytes on folder item", st.Items)
	}
}

func TestRestoreStacksFlagMismatchRefused(t *testing.T) {
	e := newEnv(t)
	e.spec.RestoreStacks = &runfile.RestoreStacksSpec{Stack: "pgcheck", SnapshotID: "abc"}
	e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
	p := filepath.Join(e.dir, "mismatch.json")
	if err := runfile.WriteSpec(p, e.spec); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := realMain([]string{"--spec", p, "--state", e.state}, &stderr); code != exitUsage {
		t.Fatalf("missing --restore-stacks exit = %d, want %d", code, exitUsage)
	}
}

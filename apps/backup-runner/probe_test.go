package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func (e *env) runProbe(spec *runfile.Spec) (int, *runfile.State, string) {
	e.t.Helper()
	p := filepath.Join(e.dir, "probe-spec.json")
	if err := runfile.WriteSpec(p, spec); err != nil {
		e.t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := realMain([]string{"--spec", p, "--state", e.state, "--probe"}, &stderr)
	st, err := runfile.ReadState(e.state)
	if err != nil {
		e.t.Fatalf("read probe state (exit %d): %v\nstderr:\n%s", code, err, stderr.String())
	}
	return code, st, stderr.String()
}

func TestProbeNewRepository(t *testing.T) {
	t.Run("empty without init", func(t *testing.T) {
		e := newEnv(t)
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeNew, Init: false}
		e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
		code, st, _ := e.runProbe(e.spec)
		if code != exitOK || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusOK || st.Probe.Initialized {
			t.Fatalf("probe empty = exit %d probe %+v", code, st.Probe)
		}
		if got := strings.Join(e.verbs("restic"), " "); got != "cat" {
			t.Errorf("restic calls = %q, want cat", got)
		}
	})

	t.Run("empty with init creates format 2", func(t *testing.T) {
		e := newEnv(t)
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeNew, Init: true}
		e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
		code, st, _ := e.runProbe(e.spec)
		if code != exitOK || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusOK || !st.Probe.Initialized || st.Probe.RepoVersion != 2 {
			t.Fatalf("probe init = exit %d probe %+v", code, st.Probe)
		}
		calls := e.calls()
		if len(calls) != 2 || calls[1].Args[0] != "init" || !slices.Contains(calls[1].Args, "--repository-version") || !slices.Contains(calls[1].Args, "2") {
			t.Fatalf("init args = %+v, want --repository-version 2", calls)
		}
	})

	t.Run("already exists with different password", func(t *testing.T) {
		e := newEnv(t)
		dest := e.restic(1, "repo", false)
		os.MkdirAll(dest.Repository, 0o700)
		os.WriteFile(filepath.Join(dest.Repository, "config"), nil, 0o600)
		dest.Password = "freshly-generated-password"
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeNew, Init: true}
		e.spec.Destinations = []runfile.Destination{dest}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusAlreadyExists {
			t.Fatalf("probe existing as new = exit %d probe %+v", code, st.Probe)
		}
		if st.Probe.Error != errAlreadyExists {
			t.Errorf("error = %q, want %q", st.Probe.Error, errAlreadyExists)
		}
		if got := strings.Join(e.verbs("restic"), " "); got != "cat" {
			t.Errorf("restic calls = %q (must not init)", got)
		}
	})

	t.Run("unreachable names backend error", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv("FAKE_RESTIC", "unreachable")
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeNew, Init: true}
		e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusUnreachable {
			t.Fatalf("probe unreachable = exit %d probe %+v", code, st.Probe)
		}
		if !strings.Contains(st.Probe.Error, "AccessDenied") {
			t.Errorf("error = %q, want backend error AccessDenied", st.Probe.Error)
		}
	})
}

// restic retries a request the storage refuses for minutes. The probe stops
// it after a few retries and reports restic's error, so the form does not
// wait out the time limit with nothing to show.
func TestProbeStopsRetriedRequests(t *testing.T) {
	for _, mode := range []string{runfile.ProbeNew, runfile.ProbeExisting} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t)
			t.Setenv("FAKE_RESTIC", "retrying")
			e.spec.Probe = &runfile.ProbeSpec{Mode: mode, Init: mode == runfile.ProbeNew}
			e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
			start := time.Now()
			code, st, _ := e.runProbe(e.spec)
			if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusUnreachable {
				t.Fatalf("probe = exit %d probe %+v", code, st.Probe)
			}
			if want := "The key '0000000000000000000000000' is not valid"; !strings.Contains(st.Probe.Error, want) {
				t.Errorf("error = %q, want restic's %q", st.Probe.Error, want)
			}
			if d := time.Since(start); d > 30*time.Second {
				t.Errorf("probe took %s, want it to stop after %d retries", d, probeRetries)
			}
		})
	}
}

func TestProbeExistingRepository(t *testing.T) {
	mkRepo := func(e *env) runfile.Destination {
		d := e.restic(1, "repo", false)
		os.MkdirAll(d.Repository, 0o700)
		os.WriteFile(filepath.Join(d.Repository, "config"), nil, 0o600)
		return d
	}

	t.Run("empty location fails not_found", func(t *testing.T) {
		e := newEnv(t)
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeExisting}
		e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusNotFound {
			t.Fatalf("not found = exit %d probe %+v", code, st.Probe)
		}
	})

	t.Run("wrong password fails wrong_password", func(t *testing.T) {
		e := newEnv(t)
		d := mkRepo(e)
		d.Password = "wrong"
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeExisting}
		e.spec.Destinations = []runfile.Destination{d}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusWrongPassword {
			t.Fatalf("wrong password = exit %d probe %+v", code, st.Probe)
		}
	})

	t.Run("format 1 fails and names restic migrate upgrade_repo_v2", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv("FAKE_RESTIC_VERSION", "1")
		d := mkRepo(e)
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeExisting}
		e.spec.Destinations = []runfile.Destination{d}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusOldFormat || st.Probe.RepoVersion != 1 {
			t.Fatalf("old format = exit %d probe %+v", code, st.Probe)
		}
		if !strings.Contains(st.Probe.Error, "restic migrate upgrade_repo_v2") {
			t.Errorf("error = %q, want restic migrate upgrade_repo_v2", st.Probe.Error)
		}
	})

	t.Run("no homelab-ngx snapshots fails no_snapshots", func(t *testing.T) {
		e := newEnv(t)
		d := mkRepo(e)
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeExisting}
		e.spec.Destinations = []runfile.Destination{d}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusNoSnapshots {
			t.Fatalf("no snapshots = exit %d probe %+v", code, st.Probe)
		}
	})

	t.Run("summary mode allows empty repository", func(t *testing.T) {
		e := newEnv(t)
		d := mkRepo(e)
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeSummary}
		e.spec.Destinations = []runfile.Destination{d}
		code, st, _ := e.runProbe(e.spec)
		if code != exitOK || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusOK || len(st.Probe.Servers) != 0 {
			t.Fatalf("empty summary = exit %d probe %+v", code, st.Probe)
		}
	})

	t.Run("existing repository aggregates servers, stacks, last backup and core version", func(t *testing.T) {
		e := newEnv(t)
		d := mkRepo(e)
		t1 := time.Date(2026, 11, 10, 4, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
		t3 := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
		snaps := []resticSnapshot{
			{ID: "snap1", Time: t1, Hostname: "srv-old", Tags: []string{"homelab-ngx", "stack=immich", "backup=Daily"}},
			{ID: "snap2", Time: t3, Hostname: "srv-new", Tags: []string{"homelab-ngx", "stack=immich", "backup=Daily"}},
			{ID: "snap3", Time: t2, Hostname: "srv-new", Tags: []string{"homelab-ngx", "stack=paperless", "backup=Daily"}},
			{ID: "snap4", Time: t2, Hostname: "srv-new", Tags: []string{"homelab-ngx", "server", "backup=Daily"}},
			// Duplicate stack snapshot from earlier day must not double-count.
			{ID: "snap5", Time: t1, Hostname: "srv-new", Tags: []string{"homelab-ngx", "stack=immich", "backup=Daily"}},
			// Non-homelab snapshot ignored even if returned.
			{ID: "snap6", Time: t2, Hostname: "other", Tags: []string{"manual"}},
		}
		snapsJSON, _ := json.Marshal(snaps)
		meta := map[string]string{
			"snap1:/homelab/stack.json":  `{"format":1,"server_id":"srv-old","server_name":"box-old","core_version":"0.7.1"}`,
			"snap4:/homelab/server.json": `{"format":1,"server_id":"srv-new","server_name":"homelab","core_version":"0.7.3"}`,
		}
		metaJSON, _ := json.Marshal(meta)
		t.Setenv("FAKE_RESTIC_SNAPSHOTS", string(snapsJSON))
		t.Setenv("FAKE_RESTIC_META", string(metaJSON))

		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeExisting}
		e.spec.Destinations = []runfile.Destination{d}
		code, st, _ := e.runProbe(e.spec)
		if code != exitOK || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusOK || st.Probe.RepoVersion != 2 {
			t.Fatalf("existing probe = exit %d probe %+v", code, st.Probe)
		}
		if len(st.Probe.Servers) != 2 {
			t.Fatalf("servers = %+v, want 2", st.Probe.Servers)
		}
		// Newest backup first.
		s0, s1 := st.Probe.Servers[0], st.Probe.Servers[1]
		if s0.ServerID != "srv-new" || s0.ServerName != "homelab" || s0.Stacks != 2 || s0.CoreVersion != "0.7.3" || !s0.LastBackup.Equal(t2) {
			t.Errorf("server[0] = %+v", s0)
		}
		if s1.ServerID != "srv-old" || s1.ServerName != "box-old" || s1.Stacks != 1 || s1.CoreVersion != "0.7.1" || !s1.LastBackup.Equal(t1) {
			t.Errorf("server[1] = %+v", s1)
		}
	})
}

func TestReadSummaryAfterBackupRun(t *testing.T) {
	e := newEnv(t)
	d := e.restic(1, "repo", true)
	e.spec.ReadSummary = true
	e.spec.Destinations = []runfile.Destination{d}
	t1 := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	snapsJSON, _ := json.Marshal([]resticSnapshot{
		{ID: "s1", Time: t1, Hostname: "srv-1", Tags: []string{"homelab-ngx", "stack=immich", "backup=Homelab"}},
	})
	metaJSON, _ := json.Marshal(map[string]string{
		"s1:/homelab/stack.json": `{"format":1,"server_id":"srv-1","server_name":"homelab","core_version":"0.7.10"}`,
	})
	t.Setenv("FAKE_RESTIC_SNAPSHOTS", string(snapsJSON))
	t.Setenv("FAKE_RESTIC_META", string(metaJSON))

	code, st := e.run()
	if code != exitOK || st.Result != runfile.ResultSuccess {
		t.Fatalf("run = exit %d result %q err %q", code, st.Result, st.Error)
	}
	if st.Items[0].Summary == nil || len(*st.Items[0].Summary) != 1 {
		t.Fatalf("destination summary = %+v, want 1 server", st.Items[0].Summary)
	}
	got := (*st.Items[0].Summary)[0]
	if got.ServerName != "homelab" || got.Stacks != 1 || got.CoreVersion != "0.7.10" {
		t.Errorf("summary[0] = %+v", got)
	}
}

func TestProbeFlagMismatchRefused(t *testing.T) {
	e := newEnv(t)
	e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
	p := filepath.Join(e.dir, "spec.json")
	if err := runfile.WriteSpec(p, e.spec); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := realMain([]string{"--spec", p, "--state", e.state, "--probe"}, &stderr); code != exitUsage {
		t.Fatalf("mismatched --probe = %d, want %d (%s)", code, exitUsage, stderr.String())
	}
}

func TestProbeAddKey(t *testing.T) {
	newRepo := func(e *env) runfile.Destination {
		dest := e.restic(1, "repo", false)
		os.MkdirAll(dest.Repository, 0o700)
		os.WriteFile(filepath.Join(dest.Repository, "config"), nil, 0o600)
		return dest
	}

	t.Run("adds a key, keeps the old one and checks the new one", func(t *testing.T) {
		e := newEnv(t)
		dest := newRepo(e)
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeAddKey, NewPassword: "a-new-password-1", KeyHost: "srv-1", KeyUser: "homelab-ngx"}
		e.spec.Destinations = []runfile.Destination{dest}
		code, st, stderr := e.runProbe(e.spec)
		if code != exitOK || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusOK || st.Probe.KeyID != "558aa63d53441e29bd1e6484e102de03" {
			t.Fatalf("add key = exit %d probe %+v\n%s", code, st.Probe, stderr)
		}
		calls := e.calls()
		if got := strings.Join(e.verbs("restic"), " "); got != "cat key cat" {
			t.Fatalf("restic calls = %q, want cat key cat", got)
		}
		add := calls[1].Args
		if add[1] != "add" || !slices.Contains(add, "--new-password-file") || !slices.Contains(add, "srv-1") || !slices.Contains(add, "homelab-ngx") {
			t.Errorf("key add args = %q", add)
		}
		for _, a := range add {
			if strings.Contains(a, "a-new-password-1") {
				t.Errorf("the new password is in argv: %q", add)
			}
		}
		if !fakeKeyOK(dest.Repository, "a-new-password-1") || !fakeKeyOK(dest.Repository, "restic-secret") {
			t.Errorf("both keys should open the repository")
		}
		if left, _ := filepath.Glob(filepath.Join(e.spec.WorkDir, "*.newkey")); len(left) != 0 {
			t.Errorf("new password file left behind: %v", left)
		}
	})

	t.Run("wrong current password adds nothing", func(t *testing.T) {
		e := newEnv(t)
		dest := newRepo(e)
		dest.Password = "not-the-password"
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeAddKey, NewPassword: "a-new-password-1"}
		e.spec.Destinations = []runfile.Destination{dest}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusWrongPassword {
			t.Fatalf("add key wrong password = exit %d probe %+v", code, st.Probe)
		}
		if got := strings.Join(e.verbs("restic"), " "); got != "cat" {
			t.Errorf("restic calls = %q, want cat only", got)
		}
	})

	t.Run("missing repository", func(t *testing.T) {
		e := newEnv(t)
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeAddKey, NewPassword: "a-new-password-1"}
		e.spec.Destinations = []runfile.Destination{e.restic(1, "none", false)}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusNotFound {
			t.Fatalf("add key no repo = exit %d probe %+v", code, st.Probe)
		}
	})

	t.Run("key add fails", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv("FAKE_RESTIC", "keyfail")
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeAddKey, NewPassword: "a-new-password-1"}
		e.spec.Destinations = []runfile.Destination{newRepo(e)}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status != runfile.ProbeStatusUnreachable || !strings.Contains(st.Probe.Error, "AccessDenied") {
			t.Fatalf("add key fail = exit %d probe %+v", code, st.Probe)
		}
	})

	t.Run("new key that does not open the repository", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv("FAKE_RESTIC", "keybroken")
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeAddKey, NewPassword: "a-new-password-1"}
		e.spec.Destinations = []runfile.Destination{newRepo(e)}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status == runfile.ProbeStatusOK || !strings.Contains(st.Probe.Error, "does not open") {
			t.Fatalf("add key unverified = exit %d probe %+v", code, st.Probe)
		}
	})

	t.Run("no new password", func(t *testing.T) {
		e := newEnv(t)
		e.spec.Probe = &runfile.ProbeSpec{Mode: runfile.ProbeAddKey}
		e.spec.Destinations = []runfile.Destination{newRepo(e)}
		code, st, _ := e.runProbe(e.spec)
		if code != exitFailed || st.Probe == nil || st.Probe.Status == runfile.ProbeStatusOK {
			t.Fatalf("add key without password = exit %d probe %+v", code, st.Probe)
		}
		if len(e.verbs("restic")) != 0 {
			t.Errorf("restic ran without a new password")
		}
	})
}

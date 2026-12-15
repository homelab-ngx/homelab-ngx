package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func TestModeDispatchValidation(t *testing.T) {
	cases := []struct {
		name    string
		spec    runfile.Spec
		cliMode string
		wantErr bool
	}{
		{name: "default backup", spec: runfile.Spec{}, cliMode: runfile.ModeBackup},
		{name: "explicit preview", spec: runfile.Spec{Mode: runfile.ModePreview}, cliMode: runfile.ModePreview},
		{name: "probe with payload", spec: runfile.Spec{Mode: runfile.ModeProbe, Probe: &runfile.ProbeSpec{Mode: runfile.ProbeNew}}, cliMode: runfile.ModeProbe},
		{name: "unknown mode", spec: runfile.Spec{Mode: "future-mode"}, cliMode: "future-mode", wantErr: true},
		{name: "spec and cli disagree", spec: runfile.Spec{Mode: runfile.ModePreview}, cliMode: runfile.ModeBackup, wantErr: true},
		{name: "missing payload for probe", spec: runfile.Spec{Mode: runfile.ModeProbe}, cliMode: runfile.ModeProbe, wantErr: true},
		{name: "stray payload on backup", spec: runfile.Spec{Mode: runfile.ModeBackup, Browse: &runfile.BrowseSpec{Mode: runfile.BrowseModeServers}}, cliMode: runfile.ModeBackup, wantErr: true},
		{name: "two payloads set", spec: runfile.Spec{Mode: runfile.ModeProbe, Probe: &runfile.ProbeSpec{Mode: runfile.ProbeNew}, RestorePlan: &runfile.RestorePlanSpec{}}, cliMode: runfile.ModeProbe, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.spec.ValidateMode(tc.cliMode)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateMode(%q) = %v, wantErr=%v", tc.cliMode, err, tc.wantErr)
			}
		})
	}

	// Verify realMain refuses mismatched --mode without invoking any tool.
	e := newEnv(t)
	e.spec.Mode = runfile.ModePreview
	e.spec.Destinations = []runfile.Destination{e.rclone(1, "bucket", "r:bucket")}
	var stderr bytes.Buffer
	if code := realMain([]string{"--spec", e.writeSpec(), "--state", e.state, "--mode", runfile.ModeBackup}, &stderr); code != exitUsage {
		t.Fatalf("mismatched --mode exit = %d, want %d", code, exitUsage)
	}
	if len(e.calls()) != 0 {
		t.Fatalf("mismatched --mode invoked tools: %+v", e.calls())
	}
}

func TestRetryWatchCoversBrowseRestoreAndPrepare(t *testing.T) {
	wantMsg := "The key '0000000000000000000000000' is not valid"

	t.Run("browse stops retrying", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv("FAKE_RESTIC", "retrying")
		e.spec.Mode = runfile.ModeBrowse
		e.spec.Browse = &runfile.BrowseSpec{Mode: runfile.BrowseModeServers}
		e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
		start := time.Now()
		code, st := e.run()
		if code != exitFailed || st.Browse == nil || st.Browse.Status != runfile.StatusUnreachable {
			t.Fatalf("browse retrying = exit %d browse %+v", code, st.Browse)
		}
		if !strings.Contains(st.Browse.Error, wantMsg) {
			t.Errorf("error = %q, want %q", st.Browse.Error, wantMsg)
		}
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("browse took %s, expected fast-fail", d)
		}
	})

	t.Run("restore-plan stops retrying", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv("FAKE_RESTIC", "retrying")
		e.spec.RestorePlan = &runfile.RestorePlanSpec{AllStacks: true}
		e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
		start := time.Now()
		code, st, _ := e.runRestorePlan(e.spec)
		if code != exitFailed || st.RestorePlan == nil || st.RestorePlan.Status != runfile.StatusUnreachable {
			t.Fatalf("restore-plan retrying = exit %d plan %+v", code, st.RestorePlan)
		}
		if !strings.Contains(st.RestorePlan.Error, wantMsg) {
			t.Errorf("error = %q, want %q", st.RestorePlan.Error, wantMsg)
		}
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("restore-plan took %s, expected fast-fail", d)
		}
	})

	t.Run("restore-meta stops retrying", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv("FAKE_RESTIC", "retrying")
		e.spec.Mode = runfile.ModeRestoreMeta
		e.spec.Restore = &runfile.RestoreSpec{
			Snapshot: "abcdef12",
			MetaPath: filepath.Join(e.dir, "meta.json"),
		}
		e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
		start := time.Now()
		code, st := e.run()
		if code != exitFailed || st.Restore == nil || st.Restore.Status != runfile.StatusUnreachable {
			t.Fatalf("restore-meta retrying = exit %d restore %+v", code, st.Restore)
		}
		if !strings.Contains(st.Restore.Error, wantMsg) {
			t.Errorf("error = %q, want %q", st.Restore.Error, wantMsg)
		}
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("restore-meta took %s, expected fast-fail", d)
		}
	})

	t.Run("check-only prepare stops retrying", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv("FAKE_RESTIC", "retrying")
		e.spec.Mode = runfile.ModeCheckOnly
		e.spec.Destinations = []runfile.Destination{e.restic(1, "repo", false)}
		start := time.Now()
		code, st := e.run()
		if code != exitFailed || len(st.Items) == 0 || !strings.Contains(st.Items[0].Error, wantMsg) {
			t.Fatalf("prepare retrying = exit %d items %+v", code, st.Items)
		}
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("prepare took %s, expected fast-fail", d)
		}
	})
}

func TestRestorePlanRepoStatusClassification(t *testing.T) {
	t.Run("repository not found", func(t *testing.T) {
		e := newEnv(t)
		e.spec.RestorePlan = &runfile.RestorePlanSpec{AllStacks: true}
		e.spec.Destinations = []runfile.Destination{e.restic(1, "missing", false)}
		code, st, _ := e.runRestorePlan(e.spec)
		if code != exitFailed || st.RestorePlan == nil || st.RestorePlan.Status != runfile.StatusRepoNotFound {
			t.Fatalf("missing repo = exit %d plan %+v", code, st.RestorePlan)
		}
	})

	t.Run("wrong password", func(t *testing.T) {
		e := newEnv(t)
		d := e.restic(1, "repo", false)
		os.MkdirAll(d.Repository, 0o700)
		os.WriteFile(filepath.Join(d.Repository, "config"), nil, 0o600)
		d.Password = "wrong-pw"
		e.spec.RestorePlan = &runfile.RestorePlanSpec{AllStacks: true}
		e.spec.Destinations = []runfile.Destination{d}
		code, st, _ := e.runRestorePlan(e.spec)
		if code != exitFailed || st.RestorePlan == nil || st.RestorePlan.Status != runfile.StatusWrongPassword {
			t.Fatalf("wrong password = exit %d plan %+v", code, st.RestorePlan)
		}
	})

	t.Run("old format", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv("FAKE_RESTIC_VERSION", "1")
		d := e.restic(1, "repo", false)
		os.MkdirAll(d.Repository, 0o700)
		os.WriteFile(filepath.Join(d.Repository, "config"), nil, 0o600)
		e.spec.RestorePlan = &runfile.RestorePlanSpec{AllStacks: true}
		e.spec.Destinations = []runfile.Destination{d}
		code, st, _ := e.runRestorePlan(e.spec)
		if code != exitFailed || st.RestorePlan == nil || st.RestorePlan.Status != runfile.StatusOldFormat {
			t.Fatalf("old format = exit %d plan %+v", code, st.RestorePlan)
		}
	})
}

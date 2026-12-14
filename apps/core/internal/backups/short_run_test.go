package backups

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/stackbackup"
)

func TestShortRunnerProbeDeadlineStopsUnitAndCleansDir(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	var stoppedUnit string
	h.fake.On("systemctl", "stop").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		if len(c.Args) >= 2 {
			stoppedUnit = c.Args[1]
		}
		return cmdrunner.Result{}, nil
	})

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	got, err := h.svc.runProbe(ctx, "Offsite", "/mnt/disk/repo", "pw", nil, runfile.ProbeSpec{Mode: runfile.ProbeExisting})
	if err != nil {
		t.Fatalf("runProbe err = %v", err)
	}
	if got.Ok || got.Status != ProbeUnreachable || !strings.Contains(got.Detail, "within 6 minutes") {
		t.Fatalf("probe deadline result = %+v, want unreachable timeout message", got)
	}
	if !strings.HasPrefix(stoppedUnit, "homelab-backup-probe-") || !strings.HasSuffix(stoppedUnit, ".service") {
		t.Fatalf("stoppedUnit = %q, want homelab-backup-probe-*.service", stoppedUnit)
	}
	if ents, err := os.ReadDir(h.svc.cfg.RunDir); err == nil && len(ents) != 0 {
		t.Fatalf("RunDir not cleaned after probe deadline: %v", ents)
	}
}

func TestShortRunnerStatePrecedenceOverRunErr(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()

	d := h.dest(resticInput("Offsite", "/mnt/disk/repo", resticPass))
	now := h.clock()
	fake := cmdrunnertest.NewFake()
	fake.On("systemctl", "set-property").Reply("")
	fake.On("systemd-run").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		statePath := argAfter(c.Args, "--state")
		st := &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: runfile.ResultFailure,
			Browse: &runfile.BrowseResult{Status: runfile.BrowseStatusWrongPass, Error: "wrong repo password"},
		}
		if err := runfile.WriteState(statePath, st); err != nil {
			return cmdrunner.Result{}, err
		}
		return cmdrunner.Result{}, errors.New("exit status 1")
	})
	h.svc.r = fake

	_, err := h.svc.BrowseDestination(ctx, d.Id)
	if invalidCode(err) != "wrong_password" {
		t.Fatalf("BrowseDestination err = %v, want wrong_password from state over runErr", err)
	}
	if ents, err := os.ReadDir(h.svc.cfg.RunDir); err == nil && len(ents) != 0 {
		t.Fatalf("RunDir not cleaned after browse: %v", ents)
	}
}

func TestShortRunnerMetaLifetimeAndRestoreFoldersCancel(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()

	d := h.dest(resticInput("Offsite", "/mnt/disk/repo", resticPass))
	row, err := h.svc.destination(ctx, d.Id)
	if err != nil {
		t.Fatal(err)
	}
	destSpec, _, err := h.svc.destinationSpec(row)
	if err != nil {
		t.Fatal(err)
	}

	// Metadata file written into WorkDir must be readable before cleanup removes WorkDir.
	wantMeta := []byte(`{"format":1,"stack":"photos"}`)
	var metaWorkDir string
	h.setState(func(spec *runfile.Spec) *runfile.State {
		metaWorkDir = spec.WorkDir
		if spec.Restore != nil && spec.Restore.MetaPath != "" {
			_ = os.WriteFile(spec.Restore.MetaPath, wantMeta, 0o600)
		}
		now := h.clock()
		return &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: runfile.ResultSuccess, Restore: &runfile.RestoreResult{Status: runfile.RestoreStatusOK},
		}
	})

	gotMeta, err := h.svc.readSnapshotMetaFile(ctx, row, destSpec, "aaaa1111", runfile.MetaStackFile)
	if err != nil {
		t.Fatalf("readSnapshotMetaFile: %v", err)
	}
	if string(gotMeta) != string(wantMeta) {
		t.Fatalf("gotMeta = %q, want %q", gotMeta, wantMeta)
	}
	if _, err := os.Stat(metaWorkDir); !os.IsNotExist(err) {
		t.Fatalf("meta WorkDir %s still exists after return: err=%v", metaWorkDir, err)
	}

	// Mid-flight cancel during runRestoreFolders with no state file returns
	// ctx.Err() over runErr, passes restore caps + rwPaths, and cleans WorkDir.
	cctx, cancel := context.WithCancel(ctx)
	var folderArgs []string
	fake := cmdrunnertest.NewFake()
	fake.On("systemctl", "set-property").Reply("")
	fake.On("systemd-run").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		folderArgs = append([]string(nil), c.Args...)
		cancel()
		return cmdrunner.Result{}, errors.New("exit status 1")
	})
	h.svc.r = fake

	rw := []string{filepath.Join(t.TempDir(), "staging")}
	rerr := h.svc.runRestoreFolders(cctx, row, destSpec, "aaaa1111", nil, rw)
	if !errors.Is(rerr, context.Canceled) {
		t.Fatalf("runRestoreFolders cancelled err = %v, want context.Canceled", rerr)
	}
	if !slices.Contains(folderArgs, "CapabilityBoundingSet="+restoreRunnerCaps) || !slices.Contains(folderArgs, "ReadWritePaths=-"+rw[0]) {
		t.Fatalf("restore folders launch args missing caps or rwPath: %v", folderArgs)
	}
	if ents, err := os.ReadDir(h.svc.cfg.RunDir); err == nil && len(ents) != 0 {
		t.Fatalf("RunDir not cleaned after restore folders cancel: %v", ents)
	}
}

func TestRestoreInputFromSnapshotClonesVariables(t *testing.T) {
	t.Parallel()
	snap := StackSnapshot{
		Format:      StackSnapshotFormat,
		Stack:       "pgcheck",
		Source:      "github:example/pgcheck",
		URL:         "https://github.com/example/pgcheck",
		Commit:      "0123456789abcdef0123456789abcdef01234567",
		Manifest:    json.RawMessage(`{"version":"1.4","name":"pgcheck"}`),
		CoreVersion: "0.7.16",
		Label:       "Postgres",
		Variables: []stackbackup.Var{
			{Name: "PGDATA", Value: "/old/pg"},
			{Name: "APP_MODE", Value: "prod"},
		},
	}
	folders := []preparedRestoreFolder{{
		spec:       StackSnapshotFolder{Key: "PGDATA", Kind: FolderKindPathVariable, Variable: "PGDATA"},
		targetPath: "/new/pg",
		overridden: true,
	}}

	in := restoreInputFromSnapshot(snap, folders)
	if in.Name != "pgcheck" || in.Label != "Postgres" || in.CoreVersion != "0.7.16" {
		t.Fatalf("restore input metadata = %+v", in)
	}
	if in.Variables[0].Value != "/new/pg" || snap.Variables[0].Value != "/old/pg" {
		t.Fatalf("variable override mutated original snapshot: in=%+v snap=%+v", in.Variables, snap.Variables)
	}
}

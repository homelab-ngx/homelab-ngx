package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func runRestore(ctx context.Context, spec *runfile.Spec, statePath string, stderr io.Writer) int {
	started := time.Now().UTC()
	var res runfile.RestoreResult
	defer func() {
		if v := recover(); v != nil {
			res = runfile.RestoreResult{
				Status: runfile.RestoreStatusError,
				Error:  fmt.Sprintf("internal error: %v", v),
			}
			fmt.Fprintf(stderr, "panic in restore: %v\n%s\n", v, debug.Stack())
		}
		now := time.Now().UTC()
		result := runfile.ResultSuccess
		if res.Status == runfile.RestoreStatusCancelled {
			result = runfile.ResultCancelled
		} else if res.Status != runfile.RestoreStatusOK {
			result = runfile.ResultFailure
		}
		st := &runfile.State{
			Version:    runfile.Version,
			RunID:      spec.RunID,
			StartedAt:  started,
			UpdatedAt:  now,
			FinishedAt: &now,
			Result:     result,
			Error:      res.Error,
			Restore:    &res,
			Items:      []runfile.Item{},
		}
		if err := runfile.WriteState(statePath, st); err != nil {
			fmt.Fprintf(stderr, "write restore state: %v\n", err)
		}
	}()

	if spec.Restore == nil {
		res = runfile.RestoreResult{Status: runfile.RestoreStatusError, Error: "restore spec is missing"}
		return exitFailed
	}
	if len(spec.Destinations) != 1 || spec.Destinations[0].Kind != runfile.KindRestic {
		res = runfile.RestoreResult{Status: runfile.RestoreStatusError, Error: "restore requires one restic destination"}
		return exitFailed
	}
	rs := *spec.Restore
	if strings.TrimSpace(rs.Snapshot) == "" {
		res = runfile.RestoreResult{Status: runfile.RestoreStatusError, Error: "snapshot id is required"}
		return exitFailed
	}
	if strings.TrimSpace(rs.MetaPath) == "" {
		res = runfile.RestoreResult{Status: runfile.RestoreStatusError, Error: "meta_path is required"}
		return exitFailed
	}

	r := &runner{spec: spec, log: &lineLog{w: stderr}, now: time.Now}
	t := &resticTool{r: r, dest: spec.Destinations[0]}
	if err := t.setup(); err != nil {
		res = runfile.RestoreResult{Status: runfile.RestoreStatusUnreachable, Error: err.Error()}
		return exitFailed
	}
	defer t.cleanup()
	if fail := t.browseCheckRepo(ctx); fail != nil {
		res = runfile.RestoreResult{Status: mapBrowseToRestoreStatus(fail.Status), Error: fail.Error}
		return exitFailed
	}

	if err := t.restoreMeta(ctx, rs.Snapshot, rs.MetaFile, rs.MetaPath); err != nil {
		if ctx.Err() != nil {
			res = runfile.RestoreResult{Status: runfile.RestoreStatusCancelled, Error: "restore cancelled"}
			return exitFailed
		}
		res = runfile.RestoreResult{Status: runfile.RestoreStatusError, Error: err.Error()}
		return exitFailed
	}

	res = runfile.RestoreResult{Status: runfile.RestoreStatusOK}
	return exitOK
}

func mapBrowseToRestoreStatus(s string) string {
	switch s {
	case runfile.BrowseStatusNotFound:
		return runfile.RestoreStatusNotFound
	case runfile.BrowseStatusRepoNotFound:
		return runfile.RestoreStatusRepoNotFound
	case runfile.BrowseStatusWrongPass:
		return runfile.RestoreStatusWrongPass
	case runfile.BrowseStatusOldFormat:
		return runfile.RestoreStatusOldFormat
	default:
		return runfile.RestoreStatusUnreachable
	}
}

func (t *resticTool) restoreMeta(ctx context.Context, snapshot, file, metaPath string) error {
	switch file {
	case "":
		file = runfile.MetaStackFile
	case runfile.MetaStackFile, runfile.MetaServerFile:
	default:
		return fmt.Errorf("meta file %q is not %s or %s", file, runfile.MetaStackFile, runfile.MetaServerFile)
	}
	cctx, cancel := context.WithTimeout(ctx, browseDumpTimeout)
	defer cancel()
	stdout, stderr, code, err := runCapture(cctx, t.bin,
		[]string{"dump", "--no-lock", snapshot, file},
		t.env, maxMetaStdout)
	if err != nil {
		return err
	}
	if code != 0 {
		msg := resticErrorFromOutput(stdout, stderr)
		if msg == "" {
			msg = fmt.Sprintf("restic dump exited with code %d", code)
		}
		return fmt.Errorf("read %s from snapshot %s: %s", file, snapshot, msg)
	}
	if err := os.MkdirAll(filepath.Dir(metaPath), 0o700); err != nil {
		return err
	}
	return os.WriteFile(metaPath, stdout, 0o600)
}

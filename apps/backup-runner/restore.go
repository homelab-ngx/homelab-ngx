package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func (t *resticTool) restoreMeta(ctx context.Context, rs runfile.RestoreSpec) runfile.RestoreResult {
	if strings.TrimSpace(rs.Snapshot) == "" {
		return runfile.RestoreResult{Status: runfile.StatusError, Error: "snapshot id is required"}
	}
	if strings.TrimSpace(rs.MetaPath) == "" {
		return runfile.RestoreResult{Status: runfile.StatusError, Error: "meta_path is required"}
	}
	file := rs.MetaFile
	switch file {
	case "":
		file = runfile.MetaStackFile
	case runfile.MetaStackFile, runfile.MetaServerFile:
	default:
		return runfile.RestoreResult{
			Status: runfile.StatusError,
			Error:  fmt.Sprintf("meta file %q is not %s or %s", file, runfile.MetaStackFile, runfile.MetaServerFile),
		}
	}

	if err := t.setup(); err != nil {
		return runfile.RestoreResult{Status: runfile.StatusUnreachable, Error: err.Error()}
	}
	if _, rerr := t.requireFormat2(ctx); rerr != nil {
		return runfile.RestoreResult{Status: rerr.status, Error: rerr.msg}
	}

	stdout, rerr := t.dump(ctx, rs.Snapshot, file)
	if rerr != nil {
		if rerr.status == runfile.StatusCancelled {
			return runfile.RestoreResult{Status: runfile.StatusCancelled, Error: "restore cancelled"}
		}
		return runfile.RestoreResult{
			Status: runfile.StatusError,
			Error:  fmt.Sprintf("read %s from snapshot %s: %s", file, rs.Snapshot, rerr.msg),
		}
	}
	if err := os.MkdirAll(filepath.Dir(rs.MetaPath), 0o700); err != nil {
		return runfile.RestoreResult{Status: runfile.StatusError, Error: err.Error()}
	}
	if err := os.WriteFile(rs.MetaPath, stdout, 0o600); err != nil {
		return runfile.RestoreResult{Status: runfile.StatusError, Error: err.Error()}
	}
	return runfile.RestoreResult{Status: runfile.StatusOK}
}

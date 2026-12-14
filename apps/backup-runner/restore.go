package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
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

	r := &runner{spec: spec, log: &lineLog{w: stderr}, now: time.Now}
	t := &resticTool{r: r, dest: spec.Destinations[0]}
	if err := t.setup(); err != nil {
		res = runfile.RestoreResult{Status: runfile.RestoreStatusUnreachable, Error: err.Error()}
		return exitFailed
	}
	if fail := t.browseCheckRepo(ctx); fail != nil {
		res = runfile.RestoreResult{Status: mapBrowseToRestoreStatus(fail.Status), Error: fail.Error}
		return exitFailed
	}

	if rs.MetaPath != "" {
		if err := t.restoreMeta(ctx, rs.Snapshot, rs.MetaFile, rs.MetaPath); err != nil {
			if ctx.Err() != nil {
				res = runfile.RestoreResult{Status: runfile.RestoreStatusCancelled, Error: "restore cancelled"}
				return exitFailed
			}
			res = runfile.RestoreResult{Status: runfile.RestoreStatusError, Error: err.Error()}
			return exitFailed
		}
	}

	folderResults := make([]runfile.RestoreFolderResult, 0, len(rs.Folders))
	for _, f := range rs.Folders {
		if ctx.Err() != nil {
			res = runfile.RestoreResult{
				Status:  runfile.RestoreStatusCancelled,
				Error:   "restore cancelled",
				Folders: folderResults,
			}
			return exitFailed
		}
		fr := t.restoreFolder(ctx, rs.Snapshot, f)
		folderResults = append(folderResults, fr)
		if fr.Status != runfile.RestoreStatusOK {
			status := runfile.RestoreStatusError
			if ctx.Err() != nil {
				status = runfile.RestoreStatusCancelled
			}
			res = runfile.RestoreResult{
				Status:  status,
				Error:   fr.Error,
				Folders: folderResults,
			}
			return exitFailed
		}
	}

	res = runfile.RestoreResult{
		Status:  runfile.RestoreStatusOK,
		Folders: folderResults,
	}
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

type resticRestoreSummary struct {
	MessageType   string `json:"message_type"`
	FilesRestored int64  `json:"files_restored"`
	BytesRestored int64  `json:"bytes_restored"`
	TotalFiles    int64  `json:"total_files"`
	TotalBytes    int64  `json:"total_bytes"`
}

func (t *resticTool) restoreFolder(ctx context.Context, snapshot string, f runfile.RestoreFolder) runfile.RestoreFolderResult {
	out := runfile.RestoreFolderResult{
		Key:        f.Key,
		TargetPath: f.TargetPath,
	}
	sub := "/" + strings.TrimPrefix(path.Clean(f.SnapshotPath), "/")
	if sub == "/" || strings.Contains(sub, "..") {
		out.Status = runfile.RestoreStatusError
		out.Error = fmt.Sprintf("invalid snapshot path %q", f.SnapshotPath)
		return out
	}
	if !filepath.IsAbs(f.TargetPath) {
		out.Status = runfile.RestoreStatusError
		out.Error = fmt.Sprintf("target path %q must be absolute", f.TargetPath)
		return out
	}
	if err := os.MkdirAll(f.TargetPath, 0o755); err != nil {
		out.Status = runfile.RestoreStatusError
		out.Error = fmt.Sprintf("create target directory %s: %v", f.TargetPath, err)
		return out
	}

	var filesRestored, bytesRestored int64
	var lastMsg string
	stderr, code, err := runBrowseStream(ctx, t.bin,
		[]string{"restore", "--no-lock", "--json", snapshot + ":" + sub, "--target", f.TargetPath},
		t.env,
		func(line []byte) {
			var m resticRestoreSummary
			if json.Unmarshal(line, &m) == nil {
				switch m.MessageType {
				case "summary":
					filesRestored = m.FilesRestored
					bytesRestored = m.BytesRestored
				case "status":
					if m.FilesRestored > filesRestored {
						filesRestored = m.FilesRestored
					}
					if m.BytesRestored > bytesRestored {
						bytesRestored = m.BytesRestored
					}
				case "error", "exit_error":
					if msg := resticErrorFromOutput(line, nil); msg != "" {
						lastMsg = msg
					}
				}
			}
		})
	if err != nil {
		out.Status = runfile.RestoreStatusError
		out.Error = err.Error()
		return out
	}
	if code != 0 {
		msg := lastMsg
		if msg == "" {
			msg = resticErrorFromOutput(nil, stderr)
		}
		if msg == "" {
			msg = exitError("restic", code, "")
		}
		out.Status = runfile.RestoreStatusError
		out.Error = msg
		return out
	}
	out.Status = runfile.RestoreStatusOK
	out.Files = filesRestored
	out.Bytes = bytesRestored
	return out
}

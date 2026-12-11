package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

const restorePlanTimeout = 5 * time.Minute

type resticLSNode struct {
	MessageType string `json:"message_type"`
	StructType  string `json:"struct_type"`
	Type        string `json:"type"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	UID         int    `json:"uid"`
	GID         int    `json:"gid"`
	Mode        uint32 `json:"mode"`
}

func (n resticLSNode) isNode() bool {
	return n.MessageType == "node" || n.StructType == "node"
}

type stackJSONFolderPaths struct {
	Folders []struct {
		SnapshotPath string `json:"snapshot_path"`
	} `json:"folders"`
}

func (t *resticTool) restorePlan(ctx context.Context, req runfile.RestorePlanSpec) runfile.RestorePlanResult {
	res := runfile.RestorePlanResult{
		ServerID: req.ServerID,
		Stacks:   []runfile.RestorePlanStack{},
	}
	if err := t.setup(); err != nil {
		res.Error = err.Error()
		return res
	}

	snaps, err := t.listStackSnapshots(ctx, req.ServerID)
	if err != nil {
		res.Error = err.Error()
		return res
	}

	type snapRec struct {
		snap  resticSnapshot
		stack string
		id    string
	}
	var all []snapRec
	servers := map[string]struct{}{}
	latestByServerStack := map[string]map[string]snapRec{}
	byID := map[string]snapRec{}
	for _, sn := range snaps {
		if !hasTag(sn.Tags, resticTagHomelab) {
			continue
		}
		stackName := stackTag(sn.Tags)
		if stackName == "" {
			continue
		}
		id := sn.ID
		if id == "" {
			id = sn.ShortID
		}
		if id == "" {
			continue
		}
		sid := strings.TrimSpace(sn.Hostname)
		if sid == "" {
			sid = "unknown"
		}
		rec := snapRec{snap: sn, stack: stackName, id: id}
		all = append(all, rec)
		servers[sid] = struct{}{}
		byID[id] = rec
		if sn.ShortID != "" {
			if _, exists := byID[sn.ShortID]; !exists {
				byID[sn.ShortID] = rec
			}
		}
		if latestByServerStack[sid] == nil {
			latestByServerStack[sid] = map[string]snapRec{}
		}
		prev, ok := latestByServerStack[sid][stackName]
		if !ok || sn.Time.After(prev.snap.Time) {
			latestByServerStack[sid][stackName] = rec
		}
	}

	serverID := strings.TrimSpace(req.ServerID)
	if serverID == "" && len(servers) == 1 {
		for sid := range servers {
			serverID = sid
		}
	}
	res.ServerID = serverID

	if req.AllStacks {
		if len(all) == 0 {
			res.Error = "no stack snapshots found in this repository"
			return res
		}
		if serverID == "" {
			res.Error = "multiple servers found in this repository; pick a server"
			return res
		}
		byStack := latestByServerStack[serverID]
		if len(byStack) == 0 {
			res.Error = fmt.Sprintf("no stack snapshots found for server %q", serverID)
			return res
		}
		override := map[string]string{}
		for _, s := range req.Stacks {
			if s.Stack != "" && s.SnapshotID != "" && s.SnapshotID != "latest" {
				override[s.Stack] = s.SnapshotID
			}
		}
		names := make([]string, 0, len(byStack))
		for name := range byStack {
			names = append(names, name)
		}
		sort.Strings(names)
		req.Stacks = make([]runfile.RestorePlanStackReq, 0, len(names))
		for _, name := range names {
			req.Stacks = append(req.Stacks, runfile.RestorePlanStackReq{
				Stack:      name,
				SnapshotID: override[name],
			})
		}
	}

	if len(req.Stacks) == 0 {
		res.Error = "no stacks selected for restore"
		return res
	}

	findByID := func(wanted string) (snapRec, bool, error) {
		if rec, ok := byID[wanted]; ok {
			return rec, true, nil
		}
		var matches []snapRec
		for _, rec := range all {
			if strings.HasPrefix(rec.id, wanted) {
				matches = append(matches, rec)
			}
		}
		switch len(matches) {
		case 0:
			return snapRec{}, false, nil
		case 1:
			return matches[0], true, nil
		default:
			return snapRec{}, false, fmt.Errorf("snapshot id %q matches multiple snapshots", wanted)
		}
	}

	for _, item := range req.Stacks {
		if ctx.Err() != nil {
			res.Error = "cancelled"
			return res
		}
		out := runfile.RestorePlanStack{Stack: item.Stack}
		snapWant := strings.TrimSpace(item.SnapshotID)
		var rec snapRec
		if snapWant == "" || snapWant == "latest" {
			if item.Stack == "" {
				out.Error = "stack name is required"
				res.Stacks = append(res.Stacks, out)
				continue
			}
			if serverID != "" {
				var ok bool
				rec, ok = latestByServerStack[serverID][item.Stack]
				if !ok {
					out.Error = fmt.Sprintf("no snapshot found for stack %q", item.Stack)
					res.Stacks = append(res.Stacks, out)
					continue
				}
			} else {
				var found []snapRec
				for _, m := range latestByServerStack {
					if r, ok := m[item.Stack]; ok {
						found = append(found, r)
					}
				}
				switch len(found) {
				case 0:
					out.Error = fmt.Sprintf("no snapshot found for stack %q", item.Stack)
					res.Stacks = append(res.Stacks, out)
					continue
				case 1:
					rec = found[0]
				default:
					out.Error = fmt.Sprintf("stack %q exists on multiple servers; pick a server", item.Stack)
					res.Stacks = append(res.Stacks, out)
					continue
				}
			}
		} else {
			r, ok, err := findByID(snapWant)
			if err != nil {
				out.Error = err.Error()
				res.Stacks = append(res.Stacks, out)
				continue
			}
			if !ok {
				out.Error = fmt.Sprintf("snapshot %q not found", snapWant)
				res.Stacks = append(res.Stacks, out)
				continue
			}
			if item.Stack != "" && r.stack != item.Stack {
				out.Error = fmt.Sprintf("snapshot %q belongs to stack %q, not %q", snapWant, r.stack, item.Stack)
				res.Stacks = append(res.Stacks, out)
				continue
			}
			rec = r
		}

		out.Stack = rec.stack
		out.SnapshotID = rec.id
		out.ShortID = rec.snap.ShortID
		if out.ShortID == "" && len(rec.id) >= 8 {
			out.ShortID = rec.id[:8]
		}
		out.ServerID = strings.TrimSpace(rec.snap.Hostname)
		out.TakenAt = rec.snap.Time.UTC()

		rawMeta, err := t.dumpFile(ctx, rec.id, "/homelab/stack.json")
		if err != nil {
			out.Error = fmt.Sprintf("read /homelab/stack.json: %v", err)
			res.Stacks = append(res.Stacks, out)
			continue
		}
		out.StackJSON = json.RawMessage(bytes.TrimSpace(rawMeta))

		var fp stackJSONFolderPaths
		_ = json.Unmarshal(rawMeta, &fp)
		paths := make([]string, 0, len(fp.Folders))
		for _, f := range fp.Folders {
			sp := cleanSnapshotPath(f.SnapshotPath)
			if sp != "" {
				paths = append(paths, sp)
			}
		}
		if len(paths) > 0 {
			sizes, err := t.folderSizes(ctx, rec.id, paths)
			if err != nil {
				t.r.log.printf("restic: measure folder sizes for %s (%s): %v", rec.stack, out.ShortID, err)
			} else {
				out.FolderSizes = sizes
			}
		}
		res.Stacks = append(res.Stacks, out)
	}
	return res
}

func stackTag(tags []string) string {
	for _, tag := range tags {
		if name, ok := strings.CutPrefix(tag, "stack="); ok && name != "" {
			return name
		}
	}
	return ""
}

func cleanSnapshotPath(p string) string {
	if p == "" {
		return ""
	}
	c := path.Clean("/" + strings.TrimPrefix(p, "/"))
	if !strings.HasPrefix(c, "/stack/") {
		return ""
	}
	return c
}

func (t *resticTool) listStackSnapshots(ctx context.Context, serverID string) ([]resticSnapshot, error) {
	sctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	args := []string{"snapshots", "--no-lock", "--json", "--tag", resticTagHomelab}
	if strings.TrimSpace(serverID) != "" {
		args = append(args, "--host", strings.TrimSpace(serverID))
	}
	stdout, stderr, code, err := runCapture(sctx, t.bin, args, t.env, maxProbeStdout)
	switch {
	case err != nil:
		return nil, err
	case sctx.Err() != nil && ctx.Err() == nil:
		return nil, fmt.Errorf("no answer from the repository within %s", checkTimeout)
	case code == resticWrongPassword:
		return nil, errors.New(errWrongPassword)
	case code == resticNoRepository:
		return nil, errors.New(errNotFound)
	case code != 0:
		return nil, errors.New(exitError("restic", code, resticErrorFromOutput(stdout, stderr)))
	}
	raw := bytes.TrimSpace(stdout)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var snaps []resticSnapshot
	if err := json.Unmarshal(raw, &snaps); err != nil {
		return nil, fmt.Errorf("parse restic snapshots: %w", err)
	}
	return snaps, nil
}

func (t *resticTool) dumpFile(ctx context.Context, snapID, filePath string) ([]byte, error) {
	dctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	stdout, stderr, code, err := runCapture(dctx, t.bin, []string{"dump", "--no-lock", snapID, filePath}, t.env, maxMetaStdout)
	switch {
	case err != nil:
		return nil, err
	case dctx.Err() != nil && ctx.Err() == nil:
		return nil, fmt.Errorf("timed out reading %s", filePath)
	case code != 0:
		return nil, errors.New(exitError("restic", code, resticErrorFromOutput(stdout, stderr)))
	}
	return stdout, nil
}

// folderSizes streams `restic ls --no-lock --json <snapID> /stack` line by line
// so large snapshots never exceed memory limits, and sums file sizes per
// snapshotPath.
func (t *resticTool) folderSizes(ctx context.Context, snapID string, snapshotPaths []string) (map[string]int64, error) {
	lctx, cancel := context.WithTimeout(ctx, restorePlanTimeout)
	defer cancel()
	sizes := make(map[string]int64, len(snapshotPaths))
	for _, p := range snapshotPaths {
		sizes[p] = 0
	}
	// Match deepest path first when one folder sits under another.
	sorted := append([]string(nil), snapshotPaths...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })

	err := t.streamLS(lctx, snapID, "/stack", func(n resticLSNode) bool {
		if n.Type != "file" {
			return true
		}
		for _, sp := range sorted {
			if n.Path == sp || strings.HasPrefix(n.Path, sp+"/") {
				sizes[sp] += n.Size
				break
			}
		}
		return true
	})
	return sizes, err
}

func (t *resticTool) readDirMeta(ctx context.Context, snapID, snapPath string) (resticLSNode, bool, error) {
	lctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var found resticLSNode
	var ok bool
	err := t.streamLS(lctx, snapID, snapPath, func(n resticLSNode) bool {
		if n.Path == snapPath && n.Type == "dir" {
			found = n
			ok = true
			return false
		}
		return true
	})
	return found, ok, err
}

// streamLS runs `restic ls --no-lock --json <snapID> <targetPath>` and invokes
// fn for each node line. Returning false from fn stops reading early.
func (t *resticTool) streamLS(ctx context.Context, snapID, targetPath string, fn func(resticLSNode) bool) error {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(sctx, t.bin, "ls", "--no-lock", "--json", snapID, targetPath)
	cmd.Env = append(os.Environ(), t.env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = killAfter
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	errBuf := &limitedBuffer{max: maxProbeStderr}
	cmd.Stderr = errBuf
	if err := cmd.Start(); err != nil {
		return errors.Join(errNotStarted, err)
	}
	stoppedEarly := false
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var n resticLSNode
		if json.Unmarshal(line, &n) != nil || !n.isNode() {
			continue
		}
		if !fn(n) {
			stoppedEarly = true
			cancel()
			break
		}
	}
	scanErr := sc.Err()
	_, _ = io.Copy(io.Discard, stdout)
	werr := cmd.Wait()
	if stoppedEarly {
		return nil
	}
	if scanErr != nil {
		return scanErr
	}
	if werr != nil {
		var ee *exec.ExitError
		if errors.As(werr, &ee) {
			return errors.New(exitError("restic", ee.ExitCode(), resticErrorFromOutput(nil, errBuf.buf.Bytes())))
		}
		return werr
	}
	return nil
}

func (t *resticTool) restoreStackFolder(ctx context.Context, snapID string, rf runfile.RestoreStackFolderSpec) outcome {
	if strings.TrimSpace(snapID) == "" {
		return failed("snapshot id is required")
	}
	snapPath := cleanSnapshotPath(rf.SnapshotPath)
	if snapPath == "" {
		return failed("invalid snapshot folder path %q", rf.SnapshotPath)
	}
	targetPath := filepath.Clean(rf.TargetPath)
	if !filepath.IsAbs(targetPath) || targetPath == "/" {
		return failed("invalid restore target path %q", rf.TargetPath)
	}
	if err := os.MkdirAll(targetPath, 0o755); err != nil {
		return failed("create restore target %s: %v", targetPath, err)
	}

	var (
		mu       sync.Mutex
		out      = outcome{result: runfile.ResultSuccess}
		lastAt   time.Time
		lastDone int64
		speed    float64
	)
	dest := t.dest.Name
	label := firstNonEmpty(rf.Label, rf.Key)
	args := []string{"restore", "--no-lock", "--json", snapID + ":" + snapPath, "--target", targetPath}
	code, last, err := t.run(ctx, "", args, func(m resticLine) {
		filesDone := m.FilesRestored
		if filesDone == 0 {
			filesDone = m.FilesDone
		}
		bytesDone := m.BytesRestored
		if bytesDone == 0 {
			bytesDone = m.BytesDone
		}
		if m.MessageType == "summary" {
			mu.Lock()
			out.files, out.bytes = filesDone, bytesDone
			mu.Unlock()
			return
		}
		now := time.Now()
		if !lastAt.IsZero() {
			if dt := now.Sub(lastAt).Seconds(); dt >= 1 {
				speed = float64(bytesDone-lastDone) / dt
				lastAt, lastDone = now, bytesDone
			}
		} else {
			lastAt, lastDone = now, bytesDone
		}
		sp := speed
		t.r.track.progress(func(st *runfile.State) {
			st.Progress = &runfile.Progress{
				Destination: dest, Folder: label,
				BytesDone: bytesDone, BytesTotal: m.TotalBytes,
				FilesDone: filesDone, FilesTotal: m.TotalFiles, Speed: sp,
			}
		})
	}, false)

	mu.Lock()
	defer mu.Unlock()
	switch {
	case err != nil:
		out.result, out.err = runfile.ResultFailure, err.Error()
		return out
	case code == resticWrongPassword:
		out.result, out.err = runfile.ResultFailure, errWrongPassword
		return out
	case code == resticNoRepository:
		out.result, out.err = runfile.ResultFailure, errNotFound
		return out
	case code != 0:
		out.result, out.err = runfile.ResultFailure, exitError("restic", code, last)
		return out
	}

	// `restic restore <snap>:<subpath> --target <dir>` restores children into
	// <dir> without applying <subpath>'s own ownership and mode onto <dir>.
	// Apply the directory node's uid, gid and mode so services like PostgreSQL
	// (0700 postgres:postgres) and stack host-id detection see the original owner.
	if node, ok, merr := t.readDirMeta(ctx, snapID, snapPath); merr == nil && ok {
		if err := os.Chown(targetPath, node.UID, node.GID); err != nil {
			if os.Geteuid() == 0 || !errors.Is(err, os.ErrPermission) {
				out.result, out.err = runfile.ResultFailure, fmt.Sprintf("set owner of %s: %v", targetPath, err)
				return out
			}
			t.r.log.printf("restic: skipping chown on %s (non-root): %v", targetPath, err)
		}
		if mode := os.FileMode(node.Mode) & 0o7777; mode != 0 {
			if err := os.Chmod(targetPath, mode); err != nil {
				out.result, out.err = runfile.ResultFailure, fmt.Sprintf("set permissions of %s: %v", targetPath, err)
				return out
			}
		}
	} else if merr != nil && ctx.Err() == nil {
		t.r.log.printf("restic: read root metadata for %s: %v", snapPath, merr)
	}
	return out
}

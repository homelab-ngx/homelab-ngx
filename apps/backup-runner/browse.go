package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

const (
	browseMaxSnapshotsOut = 32 << 20 // 32 MiB for `restic snapshots --json`
	browseMaxMetaOut      = 4 << 20  // 4 MiB for `/homelab/stack.json` or `/homelab/server.json`
	browseMaxStderr       = 64 << 10 // 64 KiB for stderr diagnostics
	browseDumpTimeout     = 30 * time.Second
	browseLsTimeout       = 2 * time.Minute
	browseMaxWorkers      = 4
	browseStackMaxFormat  = 1
	browseServerMaxFormat = 1
)

type browseLimitedBuf struct {
	buf bytes.Buffer
	max int
}

func (l *browseLimitedBuf) Write(p []byte) (int, error) {
	n := len(p)
	if rem := l.max - l.buf.Len(); rem > 0 {
		if len(p) > rem {
			p = p[:rem]
		}
		_, _ = l.buf.Write(p)
	}
	return n, nil
}

// runBrowseCapture runs bin with separate bounded stdout and stderr buffers so
// JSON output on stdout is never mixed with progress/diagnostic lines on stderr.
func runBrowseCapture(ctx context.Context, bin string, args, env []string, maxOut int) (stdout, stderr []byte, code int, err error) {
	out := &browseLimitedBuf{max: maxOut}
	errBuf := &browseLimitedBuf{max: browseMaxStderr}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = out
	cmd.Stderr = errBuf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = killAfter
	if err := cmd.Start(); err != nil {
		return nil, nil, -1, errors.Join(errNotStarted, err)
	}
	werr := cmd.Wait()
	var ee *exec.ExitError
	switch {
	case werr == nil:
		return out.buf.Bytes(), errBuf.buf.Bytes(), 0, nil
	case errors.As(werr, &ee):
		return out.buf.Bytes(), errBuf.buf.Bytes(), ee.ExitCode(), nil
	default:
		return out.buf.Bytes(), errBuf.buf.Bytes(), -1, werr
	}
}

// runBrowseStream streams stdout line by line to onLine while capturing bounded
// stderr separately. Used for `restic ls --json --recursive` so arbitrarily
// large snapshots never buffer all file nodes in memory.
func runBrowseStream(ctx context.Context, bin string, args, env []string, onLine func([]byte)) (stderr []byte, code int, err error) {
	rd, wr, err := os.Pipe()
	if err != nil {
		return nil, -1, err
	}
	errBuf := &browseLimitedBuf{max: browseMaxStderr}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = wr
	cmd.Stderr = errBuf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = killAfter
	if err := cmd.Start(); err != nil {
		rd.Close()
		wr.Close()
		return nil, -1, errors.Join(errNotStarted, err)
	}
	wr.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		readLines(rd, maxLine, onLine)
	}()
	werr := cmd.Wait()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	rd.Close()
	<-done

	var ee *exec.ExitError
	switch {
	case werr == nil:
		return errBuf.buf.Bytes(), 0, nil
	case errors.As(werr, &ee):
		return errBuf.buf.Bytes(), ee.ExitCode(), nil
	default:
		return errBuf.buf.Bytes(), -1, werr
	}
}

func browseResticError(stdout, stderr []byte) string {
	var lastErr, exitErr, plain string
	scan := func(b []byte) {
		for _, raw := range strings.Split(string(b), "\n") {
			line := strings.TrimSpace(raw)
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "{") {
				var m resticLine
				if json.Unmarshal([]byte(line), &m) == nil {
					switch m.MessageType {
					case "error":
						msg := m.Error.Message
						if m.Item != "" {
							msg = m.Item + ": " + msg
						}
						if msg != "" {
							lastErr = msg
						}
						continue
					case "exit_error":
						if m.Message != "" {
							exitErr = m.Message
						}
						continue
					}
				}
			}
			if strings.HasPrefix(line, "Fatal:") {
				exitErr = line
			} else if !strings.HasPrefix(line, "{") {
				plain = line
			}
		}
	}
	scan(stderr)
	scan(stdout)
	msg := lastErr
	if msg == "" {
		msg = exitErr
	}
	if msg == "" {
		msg = plain
	}
	if len(msg) > 1000 {
		msg = msg[:1000] + "…"
	}
	return msg
}

func browseHasTag(tags []string, want string) bool {
	for _, tag := range tags {
		if tag == want {
			return true
		}
	}
	return false
}

func validSnapshotID(id string) bool {
	if len(id) < 6 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// runBrowse executes --browse mode for one restic destination and writes the
// structured BrowseResult into statePath.
func runBrowse(ctx context.Context, spec *runfile.Spec, statePath string, stderr io.Writer) int {
	log := &lineLog{w: stderr}
	now := time.Now()
	st := &runfile.State{
		Version:   runfile.Version,
		RunID:     spec.RunID,
		StartedAt: now,
		UpdatedAt: now,
		Items:     []runfile.Item{},
	}
	writeResult := func(res runfile.BrowseResult) int {
		fin := time.Now()
		st.Browse = &res
		st.UpdatedAt = fin
		st.FinishedAt = &fin
		if res.Status == runfile.BrowseStatusOK {
			st.Result = runfile.ResultSuccess
		} else {
			st.Result = runfile.ResultFailure
			st.Error = res.Error
		}
		if err := runfile.WriteState(statePath, st); err != nil {
			log.printf("write browse state: %v", err)
			return exitFailed
		}
		if res.Status == runfile.BrowseStatusOK {
			return exitOK
		}
		return exitFailed
	}

	var exitCode int
	func() {
		defer func() {
			if p := recover(); p != nil {
				log.printf("panic: %v\n%s", p, debug.Stack())
				exitCode = writeResult(runfile.BrowseResult{
					Status: runfile.BrowseStatusUnreachable,
					Error:  fmt.Sprintf("runner panic: %v", p),
				})
			}
		}()
		if len(spec.Destinations) != 1 || spec.Destinations[0].Kind != runfile.KindRestic {
			exitCode = writeResult(runfile.BrowseResult{
				Status: runfile.BrowseStatusUnreachable,
				Error:  "browse requires one restic destination",
			})
			return
		}
		r := &runner{spec: spec, log: log, now: time.Now}
		rt := &resticTool{r: r, dest: spec.Destinations[0]}
		defer rt.cleanup()
		exitCode = writeResult(rt.browse(ctx, *spec.Browse))
	}()
	return exitCode
}

type browseRepoConfig struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
}

type browseResticSummary struct {
	TotalFilesProcessed int64 `json:"total_files_processed"`
	TotalBytesProcessed int64 `json:"total_bytes_processed"`
}

type browseResticSnap struct {
	ID       string               `json:"id"`
	ShortID  string               `json:"short_id"`
	Time     time.Time            `json:"time"`
	Hostname string               `json:"hostname"`
	Tags     []string             `json:"tags"`
	Paths    []string             `json:"paths"`
	Summary  *browseResticSummary `json:"summary"`
}

func (s browseResticSnap) fullID() string {
	if s.ID != "" {
		return s.ID
	}
	return s.ShortID
}

func (s browseResticSnap) shortID() string {
	if s.ShortID != "" {
		return s.ShortID
	}
	if len(s.ID) >= 8 {
		return s.ID[:8]
	}
	return s.ID
}

func (s browseResticSnap) sizeAndFiles() (int64, int64) {
	if s.Summary == nil {
		return 0, 0
	}
	return s.Summary.TotalBytesProcessed, s.Summary.TotalFilesProcessed
}

type browseMetaHeader struct {
	Format      int    `json:"format"`
	CoreVersion string `json:"core_version"`
	ServerID    string `json:"server_id"`
	ServerName  string `json:"server_name"`
}

// browseStackMeta holds ONLY non-secret fields from /homelab/stack.json.
// Secrets (variables) are never read or returned during browse.
type browseStackMeta struct {
	Format         int                     `json:"format"`
	Stack          string                  `json:"stack"`
	Label          string                  `json:"label"`
	Source         string                  `json:"source"`
	Commit         string                  `json:"commit"`
	Nixpkgs        string                  `json:"nixpkgs"`
	NixpkgsRev     string                  `json:"nixpkgs_rev"`
	MinVersion     string                  `json:"min_version"`
	CoreVersion    string                  `json:"core_version"`
	ServerID       string                  `json:"server_id"`
	ServerName     string                  `json:"server_name"`
	SkippedFolders []string                `json:"skipped_folders"`
	Folders        []browseStackMetaFolder `json:"folders"`
}

type browseStackMetaFolder struct {
	Key           string `json:"key"`
	Label         string `json:"label"`
	HostPath      string `json:"host_path"`
	Kind          string `json:"kind"`
	Variable      string `json:"variable"`
	ContainerPath string `json:"container_path"`
	SnapshotPath  string `json:"snapshot_path"`
}

// browseServerMeta holds ONLY non-secret structure and counts from
// /homelab/server.json. Credentials, tokens and private keys are never read.
type browseServerMeta struct {
	Format      int    `json:"format"`
	CoreVersion string `json:"core_version"`
	ServerID    string `json:"server_id"`
	ServerName  string `json:"server_name"`
	Backups     struct {
		Destinations []json.RawMessage `json:"destinations"`
		Jobs         []json.RawMessage `json:"jobs"`
	} `json:"backups"`
	Notifications []json.RawMessage `json:"notifications"`
	HostSettings  []json.RawMessage `json:"host_settings"`
	Arrays        []json.RawMessage `json:"arrays"`
	SSHKeys       struct {
		Keys []json.RawMessage `json:"keys"`
	} `json:"ssh_keys"`
}

type browseLSNode struct {
	MessageType string `json:"message_type"`
	StructType  string `json:"struct_type"`
	Type        string `json:"type"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
}

func (t *resticTool) browse(ctx context.Context, bs runfile.BrowseSpec) runfile.BrowseResult {
	switch bs.Mode {
	case runfile.BrowseModeServers, runfile.BrowseModeServer, runfile.BrowseModeStack, runfile.BrowseModeSnapshot:
	default:
		return runfile.BrowseResult{
			Status: runfile.BrowseStatusUnreachable,
			Error:  fmt.Sprintf("unknown browse mode %q", bs.Mode),
		}
	}
	if err := t.setup(); err != nil {
		return runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: err.Error()}
	}
	if fail := t.browseCheckRepo(ctx); fail != nil {
		return *fail
	}

	switch bs.Mode {
	case runfile.BrowseModeServers:
		return t.browseServers(ctx)
	case runfile.BrowseModeServer:
		return t.browseServer(ctx, bs.ServerID)
	case runfile.BrowseModeStack:
		return t.browseStack(ctx, bs.ServerID, bs.Stack)
	case runfile.BrowseModeSnapshot:
		return t.browseSnapshot(ctx, bs.Snapshot)
	default:
		return runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: "unsupported browse mode"}
	}
}

func (t *resticTool) browseCheckRepo(ctx context.Context) *runfile.BrowseResult {
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	stdout, stderr, code, err := runBrowseCapture(cctx, t.bin, []string{"cat", "config", "--no-lock", "--json"}, t.env, browseMaxMetaOut)
	switch {
	case err != nil:
		return &runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: err.Error()}
	case cctx.Err() != nil && ctx.Err() == nil:
		return &runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: fmt.Sprintf("no answer from the repository within %s", checkTimeout)}
	case code == resticNoRepository:
		return &runfile.BrowseResult{Status: runfile.BrowseStatusRepoNotFound, Error: "No backup repository was found at this location."}
	case code == resticWrongPassword:
		return &runfile.BrowseResult{Status: runfile.BrowseStatusWrongPass, Error: "Wrong password for this repository."}
	case code != 0:
		return &runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: exitError("restic", code, browseResticError(stdout, stderr))}
	}
	var cfg browseRepoConfig
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &cfg); err != nil {
		return &runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: fmt.Sprintf("parse repository config: %v", err)}
	}
	if cfg.Version < 2 {
		return &runfile.BrowseResult{
			Status: runfile.BrowseStatusOldFormat,
			Error:  fmt.Sprintf("This repository uses restic format %d, which is not supported. Upgrade it with `restic migrate upgrade_repo_v2` first.", cfg.Version),
		}
	}
	return nil
}

func (t *resticTool) listHomelabSnapshots(ctx context.Context, host string) ([]browseResticSnap, *runfile.BrowseResult) {
	args := []string{"snapshots", "--no-lock", "--json", "--tag", resticTagHomelab}
	if host != "" {
		args = append(args, "--host", host)
	}
	sctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	stdout, stderr, code, err := runBrowseCapture(sctx, t.bin, args, t.env, browseMaxSnapshotsOut)
	switch {
	case err != nil:
		return nil, &runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: err.Error()}
	case sctx.Err() != nil && ctx.Err() == nil:
		return nil, &runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: fmt.Sprintf("no answer from the repository within %s", checkTimeout)}
	case code == resticNoRepository:
		return nil, &runfile.BrowseResult{Status: runfile.BrowseStatusRepoNotFound, Error: "No backup repository was found at this location."}
	case code == resticWrongPassword:
		return nil, &runfile.BrowseResult{Status: runfile.BrowseStatusWrongPass, Error: "Wrong password for this repository."}
	case code != 0:
		return nil, &runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: exitError("restic", code, browseResticError(stdout, stderr))}
	}
	raw := bytes.TrimSpace(stdout)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var all []browseResticSnap
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, &runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: fmt.Sprintf("parse restic snapshots: %v", err)}
	}
	out := make([]browseResticSnap, 0, len(all))
	for _, snap := range all {
		// D20: snapshots without the homelab-ngx tag get no handling.
		if !browseHasTag(snap.Tags, resticTagHomelab) {
			continue
		}
		if host != "" && snap.Hostname != host {
			continue
		}
		out = append(out, snap)
	}
	return out, nil
}

func classifyTags(snap browseResticSnap) (kind, stackName, customPath, backupName string) {
	for _, tag := range snap.Tags {
		switch {
		case tag == "server":
			kind = runfile.BrowseKindServer
		case strings.HasPrefix(tag, "stack="):
			if name := strings.TrimPrefix(tag, "stack="); name != "" {
				kind = runfile.BrowseKindStack
				stackName = name
			}
		case strings.HasPrefix(tag, "path="):
			if p := strings.TrimPrefix(tag, "path="); p != "" {
				kind = runfile.BrowseKindPath
				customPath = p
			}
		case strings.HasPrefix(tag, "backup="):
			backupName = strings.TrimPrefix(tag, "backup=")
		}
	}
	if kind == runfile.BrowseKindPath && len(snap.Paths) > 0 && strings.HasPrefix(snap.Paths[0], "/") {
		customPath = snap.Paths[0]
	}
	return kind, stackName, customPath, backupName
}

func toBrowseSnapshot(snap browseResticSnap, backupName string) runfile.BrowseSnapshot {
	sz, files := snap.sizeAndFiles()
	return runfile.BrowseSnapshot{
		ID:      snap.fullID(),
		ShortID: snap.shortID(),
		Time:    snap.Time.UTC(),
		Backup:  backupName,
		Size:    sz,
		Files:   files,
	}
}

func sortSnapshotsNewest(list []runfile.BrowseSnapshot) {
	sort.Slice(list, func(i, j int) bool {
		if !list[i].Time.Equal(list[j].Time) {
			return list[i].Time.After(list[j].Time)
		}
		return list[i].ID > list[j].ID
	})
}

func (t *resticTool) dumpJSON(ctx context.Context, snapID, filePath string, dst any) bool {
	dctx, cancel := context.WithTimeout(ctx, browseDumpTimeout)
	defer cancel()
	stdout, _, code, err := runBrowseCapture(dctx, t.bin, []string{"dump", "--no-lock", snapID, filePath}, t.env, browseMaxMetaOut)
	if err != nil || code != 0 {
		return false
	}
	return json.NewDecoder(io.LimitReader(bytes.NewReader(stdout), browseMaxMetaOut)).Decode(dst) == nil
}

func (t *resticTool) browseServers(ctx context.Context) runfile.BrowseResult {
	snaps, fail := t.listHomelabSnapshots(ctx, "")
	if fail != nil {
		return *fail
	}
	type metaCand struct {
		snapID string
		path   string
		at     time.Time
	}
	type acc struct {
		serverID        string
		stacks          map[string]struct{}
		paths           map[string]struct{}
		serverSnapshots int
		totalSnapshots  int
		lastBackup      time.Time
		serverMeta      *metaCand
		stackMeta       *metaCand
	}
	byServer := map[string]*acc{}
	for _, snap := range snaps {
		sid := strings.TrimSpace(snap.Hostname)
		if sid == "" {
			sid = "unknown"
		}
		a := byServer[sid]
		if a == nil {
			a = &acc{serverID: sid, stacks: map[string]struct{}{}, paths: map[string]struct{}{}}
			byServer[sid] = a
		}
		a.totalSnapshots++
		if snap.Time.After(a.lastBackup) {
			a.lastBackup = snap.Time
		}
		kind, stackName, customPath, _ := classifyTags(snap)
		id := snap.fullID()
		switch kind {
		case runfile.BrowseKindStack:
			a.stacks[stackName] = struct{}{}
			if id != "" && (a.stackMeta == nil || snap.Time.After(a.stackMeta.at)) {
				a.stackMeta = &metaCand{snapID: id, path: "/homelab/stack.json", at: snap.Time}
			}
		case runfile.BrowseKindServer:
			a.serverSnapshots++
			if id != "" && (a.serverMeta == nil || snap.Time.After(a.serverMeta.at)) {
				a.serverMeta = &metaCand{snapID: id, path: "/homelab/server.json", at: snap.Time}
			}
		case runfile.BrowseKindPath:
			a.paths[customPath] = struct{}{}
		}
	}

	out := make([]runfile.BrowseServer, 0, len(byServer))
	for _, a := range byServer {
		var cands []*metaCand
		switch {
		case a.serverMeta != nil && a.stackMeta != nil:
			if a.stackMeta.at.After(a.serverMeta.at) {
				cands = []*metaCand{a.stackMeta, a.serverMeta}
			} else {
				cands = []*metaCand{a.serverMeta, a.stackMeta}
			}
		case a.serverMeta != nil:
			cands = []*metaCand{a.serverMeta}
		case a.stackMeta != nil:
			cands = []*metaCand{a.stackMeta}
		}
		name := a.serverID
		coreVersion := ""
		for _, c := range cands {
			var hdr browseMetaHeader
			if !t.dumpJSON(ctx, c.snapID, c.path, &hdr) {
				continue
			}
			if hdr.ServerName != "" {
				name = hdr.ServerName
			}
			if hdr.CoreVersion != "" {
				coreVersion = hdr.CoreVersion
			}
			if hdr.ServerName != "" && hdr.CoreVersion != "" {
				break
			}
		}
		out = append(out, runfile.BrowseServer{
			ServerID:        a.serverID,
			ServerName:      name,
			CoreVersion:     coreVersion,
			LastBackup:      a.lastBackup.UTC(),
			StackCount:      len(a.stacks),
			PathCount:       len(a.paths),
			ServerSnapshots: a.serverSnapshots,
			TotalSnapshots:  a.totalSnapshots,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastBackup.Equal(out[j].LastBackup) {
			return out[i].LastBackup.After(out[j].LastBackup)
		}
		if out[i].ServerName != out[j].ServerName {
			return out[i].ServerName < out[j].ServerName
		}
		return out[i].ServerID < out[j].ServerID
	})
	return runfile.BrowseResult{Status: runfile.BrowseStatusOK, Servers: out}
}

func (t *resticTool) browseServer(ctx context.Context, serverID string) runfile.BrowseResult {
	if strings.TrimSpace(serverID) == "" {
		return runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: "server id is required"}
	}
	snaps, fail := t.listHomelabSnapshots(ctx, serverID)
	if fail != nil {
		return *fail
	}
	if len(snaps) == 0 {
		return runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: fmt.Sprintf("server %q was not found in this destination", serverID)}
	}

	type stackAcc struct {
		name   string
		latest browseResticSnap
		count  int
	}
	type pathAcc struct {
		path  string
		snaps []runfile.BrowseSnapshot
	}
	stacksByName := map[string]*stackAcc{}
	pathsByPath := map[string]*pathAcc{}
	var serverSnaps []runfile.BrowseSnapshot
	var lastBackup time.Time

	for _, snap := range snaps {
		if snap.Time.After(lastBackup) {
			lastBackup = snap.Time
		}
		kind, stackName, customPath, backupName := classifyTags(snap)
		switch kind {
		case runfile.BrowseKindStack:
			a := stacksByName[stackName]
			if a == nil {
				stacksByName[stackName] = &stackAcc{name: stackName, latest: snap, count: 1}
			} else {
				a.count++
				if snap.Time.After(a.latest.Time) || (snap.Time.Equal(a.latest.Time) && snap.fullID() > a.latest.fullID()) {
					a.latest = snap
				}
			}
		case runfile.BrowseKindServer:
			serverSnaps = append(serverSnaps, toBrowseSnapshot(snap, backupName))
		case runfile.BrowseKindPath:
			p := pathsByPath[customPath]
			if p == nil {
				p = &pathAcc{path: customPath}
				pathsByPath[customPath] = p
			}
			p.snaps = append(p.snaps, toBrowseSnapshot(snap, backupName))
		}
	}
	sortSnapshotsNewest(serverSnaps)

	stackNames := make([]string, 0, len(stacksByName))
	for name := range stacksByName {
		stackNames = append(stackNames, name)
	}
	sort.Strings(stackNames)

	stacks := make([]runfile.BrowseStack, len(stackNames))
	stackMetaNames := make([]struct {
		serverName  string
		coreVersion string
		at          time.Time
	}, len(stackNames))

	// Read /homelab/stack.json for each stack's latest snapshot with bounded
	// concurrency so a server with dozens of stacks browses quickly.
	sem := make(chan struct{}, browseMaxWorkers)
	var wg sync.WaitGroup
	for i, name := range stackNames {
		acc := stacksByName[name]
		sz, _ := acc.latest.sizeAndFiles()
		stacks[i] = runfile.BrowseStack{
			Stack:            name,
			Label:            name,
			LastBackup:       acc.latest.Time.UTC(),
			Size:             sz,
			SnapshotCount:    acc.count,
			LatestSnapshotID: acc.latest.fullID(),
		}
		snapID := acc.latest.fullID()
		if snapID == "" {
			continue
		}
		wg.Add(1)
		go func(idx int, sid string, at time.Time) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			var meta browseStackMeta
			if !t.dumpJSON(ctx, sid, "/homelab/stack.json", &meta) {
				return
			}
			if meta.Label != "" {
				stacks[idx].Label = meta.Label
			}
			stacks[idx].Commit = meta.Commit
			stacks[idx].CoreVersion = meta.CoreVersion
			stacks[idx].Nixpkgs = meta.Nixpkgs
			stacks[idx].NixpkgsRev = meta.NixpkgsRev
			stacks[idx].NewerFormat = meta.Format > browseStackMaxFormat
			stackMetaNames[idx].serverName = meta.ServerName
			stackMetaNames[idx].coreVersion = meta.CoreVersion
			stackMetaNames[idx].at = at
		}(i, snapID, acc.latest.Time)
	}
	wg.Wait()

	serverName := serverID
	coreVersion := ""
	var metaAt time.Time
	if len(serverSnaps) > 0 {
		var hdr browseMetaHeader
		if t.dumpJSON(ctx, serverSnaps[0].ID, "/homelab/server.json", &hdr) {
			if hdr.ServerName != "" {
				serverName = hdr.ServerName
			}
			if hdr.CoreVersion != "" {
				coreVersion = hdr.CoreVersion
			}
			metaAt = serverSnaps[0].Time
		}
	}
	for _, sm := range stackMetaNames {
		if sm.serverName == "" && sm.coreVersion == "" {
			continue
		}
		if sm.at.After(metaAt) || (serverName == serverID && sm.serverName != "") || (coreVersion == "" && sm.coreVersion != "") {
			if sm.serverName != "" {
				serverName = sm.serverName
			}
			if sm.coreVersion != "" {
				coreVersion = sm.coreVersion
			}
			if sm.at.After(metaAt) {
				metaAt = sm.at
			}
		}
	}

	paths := make([]runfile.BrowseCustomPath, 0, len(pathsByPath))
	for _, pa := range pathsByPath {
		sortSnapshotsNewest(pa.snaps)
		latest := pa.snaps[0]
		paths = append(paths, runfile.BrowseCustomPath{
			Path:             pa.path,
			LastBackup:       latest.Time,
			Size:             latest.Size,
			SnapshotCount:    len(pa.snaps),
			LatestSnapshotID: latest.ID,
			Snapshots:        pa.snaps,
		})
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i].Path < paths[j].Path })

	if serverSnaps == nil {
		serverSnaps = []runfile.BrowseSnapshot{}
	}
	return runfile.BrowseResult{
		Status: runfile.BrowseStatusOK,
		Server: &runfile.BrowseServerDetail{
			ServerID:        serverID,
			ServerName:      serverName,
			CoreVersion:     coreVersion,
			LastBackup:      lastBackup.UTC(),
			Stacks:          stacks,
			ServerSnapshots: serverSnaps,
			Paths:           paths,
		},
	}
}

func (t *resticTool) browseStack(ctx context.Context, serverID, stackName string) runfile.BrowseResult {
	if strings.TrimSpace(serverID) == "" || strings.TrimSpace(stackName) == "" {
		return runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: "server id and stack name are required"}
	}
	snaps, fail := t.listHomelabSnapshots(ctx, serverID)
	if fail != nil {
		return *fail
	}
	wantTag := "stack=" + stackName
	var list []runfile.BrowseSnapshot
	for _, snap := range snaps {
		if !browseHasTag(snap.Tags, wantTag) {
			continue
		}
		_, _, _, backupName := classifyTags(snap)
		list = append(list, toBrowseSnapshot(snap, backupName))
	}
	if len(list) == 0 {
		return runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: fmt.Sprintf("stack %q was not found on server %q", stackName, serverID)}
	}
	sortSnapshotsNewest(list)

	serverName := serverID
	label := stackName
	var meta browseStackMeta
	if t.dumpJSON(ctx, list[0].ID, "/homelab/stack.json", &meta) {
		if meta.ServerName != "" {
			serverName = meta.ServerName
		}
		if meta.Label != "" {
			label = meta.Label
		}
	}
	return runfile.BrowseResult{
		Status: runfile.BrowseStatusOK,
		Stack: &runfile.BrowseStackDetail{
			ServerID:   serverID,
			ServerName: serverName,
			Stack:      stackName,
			Label:      label,
			Snapshots:  list,
		},
	}
}

func (t *resticTool) browseSnapshot(ctx context.Context, snapRef string) runfile.BrowseResult {
	snapRef = strings.TrimSpace(snapRef)
	if !validSnapshotID(snapRef) {
		return runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: fmt.Sprintf("invalid snapshot id %q", snapRef)}
	}
	// List homelab-ngx snapshots and match by full ID, short ID, or prefix so
	// non-homelab-ngx snapshots (D20) are never exposed and missing IDs never
	// masquerade as transport errors.
	snaps, fail := t.listHomelabSnapshots(ctx, "")
	if fail != nil {
		return *fail
	}
	var matched []browseResticSnap
	lowerRef := strings.ToLower(snapRef)
	for _, snap := range snaps {
		id := strings.ToLower(snap.fullID())
		short := strings.ToLower(snap.shortID())
		if id == lowerRef || short == lowerRef || strings.HasPrefix(id, lowerRef) {
			matched = append(matched, snap)
		}
	}
	if len(matched) == 0 {
		return runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: fmt.Sprintf("snapshot %q was not found in this destination", snapRef)}
	}
	if len(matched) > 1 {
		return runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: fmt.Sprintf("snapshot id prefix %q matches more than one snapshot", snapRef)}
	}
	snap := matched[0]
	kind, stackName, customPath, backupName := classifyTags(snap)
	if kind == "" {
		return runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: fmt.Sprintf("snapshot %q is not a homelab-ngx stack, server or path snapshot", snapRef)}
	}

	sz, files := snap.sizeAndFiles()
	detail := &runfile.BrowseSnapshotDetail{
		ID:         snap.fullID(),
		ShortID:    snap.shortID(),
		Kind:       kind,
		Time:       snap.Time.UTC(),
		Backup:     backupName,
		ServerID:   snap.Hostname,
		ServerName: snap.Hostname,
		Size:       sz,
		Files:      files,
	}

	switch kind {
	case runfile.BrowseKindStack:
		detail.Stack = stackName
		detail.Label = stackName
		var meta browseStackMeta
		if t.dumpJSON(ctx, detail.ID, "/homelab/stack.json", &meta) {
			detail.Format = meta.Format
			detail.NewerFormat = meta.Format > browseStackMaxFormat
			detail.CoreVersion = meta.CoreVersion
			if meta.ServerName != "" {
				detail.ServerName = meta.ServerName
			}
			if meta.ServerID != "" {
				detail.ServerID = meta.ServerID
			}
			if meta.Label != "" {
				detail.Label = meta.Label
			}
			detail.Source = meta.Source
			detail.Commit = meta.Commit
			detail.Nixpkgs = meta.Nixpkgs
			detail.NixpkgsRev = meta.NixpkgsRev
			detail.MinVersion = meta.MinVersion
			detail.SkippedFolders = meta.SkippedFolders
			for _, f := range meta.Folders {
				sp := f.SnapshotPath
				if sp == "" && f.Key != "" {
					sp = "/" + path.Join("stack", strings.TrimPrefix(f.Key, "/"))
				}
				detail.Folders = append(detail.Folders, runfile.BrowseSnapshotFolder{
					Key:           f.Key,
					Label:         firstNonEmpty(f.Label, f.Key),
					Kind:          f.Kind,
					HostPath:      f.HostPath,
					Variable:      f.Variable,
					ContainerPath: f.ContainerPath,
					SnapshotPath:  sp,
				})
			}
		}
		sizes, counts, totalSz, totalFiles, err := t.sumStackFolders(ctx, detail.ID)
		if err != nil {
			return runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: err.Error()}
		}
		seen := map[string]bool{}
		for i := range detail.Folders {
			k := detail.Folders[i].Key
			seen[k] = true
			detail.Folders[i].Size = sizes[k]
			detail.Folders[i].Files = counts[k]
		}
		// Include any /stack/<key> directories present in the snapshot even if
		// stack.json was missing or from a newer format.
		var extraKeys []string
		for k := range sizes {
			if !seen[k] {
				extraKeys = append(extraKeys, k)
			}
		}
		sort.Strings(extraKeys)
		for _, k := range extraKeys {
			detail.Folders = append(detail.Folders, runfile.BrowseSnapshotFolder{
				Key:          k,
				Label:        k,
				SnapshotPath: "/stack/" + k,
				Size:         sizes[k],
				Files:        counts[k],
			})
		}
		if detail.Size == 0 && totalSz > 0 {
			detail.Size = totalSz
		}
		if detail.Files == 0 && totalFiles > 0 {
			detail.Files = totalFiles
		}

	case runfile.BrowseKindServer:
		var meta browseServerMeta
		if t.dumpJSON(ctx, detail.ID, "/homelab/server.json", &meta) {
			detail.Format = meta.Format
			detail.NewerFormat = meta.Format > browseServerMaxFormat
			detail.CoreVersion = meta.CoreVersion
			if meta.ServerName != "" {
				detail.ServerName = meta.ServerName
			}
			if meta.ServerID != "" {
				detail.ServerID = meta.ServerID
			}
			detail.Sections = []runfile.BrowseServerSection{
				{Kind: "backups", Count: len(meta.Backups.Jobs)},
				{Kind: "notifications", Count: len(meta.Notifications)},
				{Kind: "host_settings", Count: len(meta.HostSettings)},
				{Kind: "arrays", Count: len(meta.Arrays)},
				{Kind: "ssh_keys", Count: len(meta.SSHKeys.Keys)},
			}
		}

	case runfile.BrowseKindPath:
		detail.Path = customPath
		if detail.Size == 0 && detail.Files == 0 {
			totalSz, totalFiles, err := t.sumAllFiles(ctx, detail.ID)
			if err != nil {
				return runfile.BrowseResult{Status: runfile.BrowseStatusUnreachable, Error: err.Error()}
			}
			detail.Size = totalSz
			detail.Files = totalFiles
		}
	}

	return runfile.BrowseResult{Status: runfile.BrowseStatusOK, Snapshot: detail}
}

// sumStackFolders streams `restic ls --no-lock --json --recursive <snapID> /stack`
// and aggregates file sizes and counts per top-level folder under /stack/<key>.
func (t *resticTool) sumStackFolders(ctx context.Context, snapID string) (sizes, counts map[string]int64, totalSize, totalFiles int64, err error) {
	sizes = map[string]int64{}
	counts = map[string]int64{}
	lctx, cancel := context.WithTimeout(ctx, browseLsTimeout)
	defer cancel()
	stderr, code, runErr := runBrowseStream(lctx, t.bin,
		[]string{"ls", "--no-lock", "--json", "--recursive", snapID, "/stack"}, t.env,
		func(line []byte) {
			if len(line) == 0 || line[0] != '{' {
				return
			}
			var n browseLSNode
			if json.Unmarshal(line, &n) != nil {
				return
			}
			if n.StructType != "node" && n.MessageType != "node" {
				return
			}
			rel, ok := strings.CutPrefix(n.Path, "/stack/")
			if !ok || rel == "" {
				return
			}
			key, _, hasSlash := strings.Cut(rel, "/")
			if key == "" {
				return
			}
			if !hasSlash && n.Type == "dir" {
				if _, exists := sizes[key]; !exists {
					sizes[key] = 0
					counts[key] = 0
				}
				return
			}
			if n.Type == "file" {
				sizes[key] += n.Size
				counts[key]++
				totalSize += n.Size
				totalFiles++
			}
		})
	switch {
	case runErr != nil:
		return nil, nil, 0, 0, runErr
	case lctx.Err() != nil && ctx.Err() == nil:
		return nil, nil, 0, 0, fmt.Errorf("no answer from the repository within %s", browseLsTimeout)
	case code != 0:
		return nil, nil, 0, 0, errors.New(exitError("restic", code, browseResticError(nil, stderr)))
	}
	return sizes, counts, totalSize, totalFiles, nil
}

func (t *resticTool) sumAllFiles(ctx context.Context, snapID string) (totalSize, totalFiles int64, err error) {
	lctx, cancel := context.WithTimeout(ctx, browseLsTimeout)
	defer cancel()
	stderr, code, runErr := runBrowseStream(lctx, t.bin,
		[]string{"ls", "--no-lock", "--json", "--recursive", snapID}, t.env,
		func(line []byte) {
			if len(line) == 0 || line[0] != '{' {
				return
			}
			var n browseLSNode
			if json.Unmarshal(line, &n) != nil {
				return
			}
			if (n.StructType == "node" || n.MessageType == "node") && n.Type == "file" {
				totalSize += n.Size
				totalFiles++
			}
		})
	switch {
	case runErr != nil:
		return 0, 0, runErr
	case lctx.Err() != nil && ctx.Err() == nil:
		return 0, 0, fmt.Errorf("no answer from the repository within %s", browseLsTimeout)
	case code != 0:
		return 0, 0, errors.New(exitError("restic", code, browseResticError(nil, stderr)))
	}
	return totalSize, totalFiles, nil
}

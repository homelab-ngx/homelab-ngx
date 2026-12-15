package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

const (
	maxSnapshotsStdout = 32 << 20 // 32 MiB for `restic snapshots --json`
	maxMetaStdout      = 4 << 20  // 4 MiB for `/homelab/stack.json`, `/homelab/server.json`, or config
	maxResticStderr    = 64 << 10 // 64 KiB for error text

	dumpTimeout = time.Minute
	lsTimeout   = 2 * time.Minute

	// probeRetries is how many failed backend requests a metadata/control call
	// lets restic retry before stopping it. restic retries a failing request
	// for minutes (a wrong key, a missing bucket, a host that does not
	// resolve) and says so only on stderr; interactive callers want that error
	// right away.
	probeRetries = 3
)

const (
	errAlreadyExists = "This location already holds a backup. Add it as an existing backup."
	errNotFound      = "No backup repository was found at this location."
	errWrongPassword = "Wrong password for this repository."
	errNoSnapshots   = "This repository holds no homelab-ngx backups."
)

// resticErr is a classified failure from one restic repository operation.
type resticErr struct {
	status string
	msg    string
}

func (e *resticErr) Error() string { return e.msg }

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if rem := l.max - l.buf.Len(); rem > 0 {
		if len(p) > rem {
			p = p[:rem]
		}
		_, _ = l.buf.Write(p)
	}
	return n, nil
}

// resticRetryRE matches restic's line for a backend request it will retry:
// "Stat(<config/>) returned error, retrying after 2.3s: <error>".
var resticRetryRE = regexp.MustCompile(`returned error, retrying after [^:]+: (.+)$`)

// retryWatch reads restic's stderr and stops it after probeRetries retried
// requests, keeping the last error restic gave.
type retryWatch struct {
	mu      sync.Mutex
	partial []byte
	n       int
	last    string
	stop    context.CancelFunc
}

func (w *retryWatch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimSpace(string(w.partial[:i]))
		w.partial = w.partial[i+1:]
		if m := resticRetryRE.FindStringSubmatch(line); m != nil {
			w.n++
			w.last = m[1]
			if w.n >= probeRetries && w.stop != nil {
				w.stop()
				w.stop = nil
			}
		}
	}
	if len(w.partial) > maxResticStderr {
		w.partial = nil
	}
	return len(p), nil
}

func (w *retryWatch) gaveUp() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last, w.n >= probeRetries
}

func errRetried(last string) string {
	if len(last) > 1000 {
		last = last[:1000] + "…"
	}
	return "restic could not reach the repository: " + last
}

// runResticCapture runs a restic command with separate bounded stdout/stderr
// buffers and retryWatch fast-fail wired on stderr.
func runResticCapture(ctx context.Context, bin string, args, env []string, maxOut int) (stdout, stderr []byte, code int, gaveUp string, err error) {
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := &retryWatch{stop: cancel}
	out := &limitedBuffer{max: maxOut}
	errBuf := &limitedBuffer{max: maxResticStderr}
	cmd := toolCmd(wctx, bin, "", args, env)
	cmd.Stdout = out
	cmd.Stderr = io.MultiWriter(errBuf, w)
	if err := cmd.Start(); err != nil {
		return nil, nil, -1, "", errors.Join(errNotStarted, err)
	}
	code, err = waitExitCode(cmd.Wait())
	if last, ok := w.gaveUp(); ok {
		return out.buf.Bytes(), errBuf.buf.Bytes(), code, errRetried(last), nil
	}
	return out.buf.Bytes(), errBuf.buf.Bytes(), code, "", err
}

// resticErrorFromOutput extracts the most specific error message restic wrote
// to stderr or stdout (JSON error/exit_error or plain Fatal: text).
func resticErrorFromOutput(stdout, stderr []byte) string {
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

func classifyResticExit(ctx, cctx context.Context, timeout time.Duration, stdout, stderr []byte, code int, gaveUp string, err error) *resticErr {
	switch {
	case gaveUp != "":
		return &resticErr{status: runfile.StatusUnreachable, msg: gaveUp}
	case err != nil:
		if ctx.Err() != nil {
			return &resticErr{status: runfile.StatusCancelled, msg: "cancelled"}
		}
		return &resticErr{status: runfile.StatusUnreachable, msg: err.Error()}
	case ctx.Err() != nil:
		return &resticErr{status: runfile.StatusCancelled, msg: "cancelled"}
	case cctx.Err() != nil:
		return &resticErr{status: runfile.StatusUnreachable, msg: fmt.Sprintf("no answer from the repository within %s", timeout)}
	case code == resticNoRepository:
		return &resticErr{status: runfile.StatusRepoNotFound, msg: errNotFound}
	case code == resticWrongPassword:
		return &resticErr{status: runfile.StatusWrongPassword, msg: errWrongPassword}
	case code != 0:
		return &resticErr{status: runfile.StatusUnreachable, msg: exitError("restic", code, resticErrorFromOutput(stdout, stderr))}
	default:
		return nil
	}
}

type resticRepoConfig struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
}

type resticSnapshotSummary struct {
	TotalFilesProcessed int64 `json:"total_files_processed"`
	TotalBytesProcessed int64 `json:"total_bytes_processed"`
}

type resticSnapshot struct {
	ID       string                 `json:"id"`
	ShortID  string                 `json:"short_id"`
	Time     time.Time              `json:"time"`
	Hostname string                 `json:"hostname"`
	Tags     []string               `json:"tags"`
	Paths    []string               `json:"paths"`
	Summary  *resticSnapshotSummary `json:"summary"`
}

func (s resticSnapshot) fullID() string {
	if s.ID != "" {
		return s.ID
	}
	return s.ShortID
}

func (s resticSnapshot) shortID() string {
	if s.ShortID != "" {
		return s.ShortID
	}
	if len(s.ID) >= 8 {
		return s.ID[:8]
	}
	return s.ID
}

func (s resticSnapshot) sizeAndFiles() (int64, int64) {
	if s.Summary == nil {
		return 0, 0
	}
	return s.Summary.TotalBytesProcessed, s.Summary.TotalFilesProcessed
}

func (s resticSnapshot) classifyTags() (kind, stackName, customPath, backupName string) {
	for _, tag := range s.Tags {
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
	if kind == runfile.BrowseKindPath && len(s.Paths) > 0 && strings.HasPrefix(s.Paths[0], "/") {
		customPath = s.Paths[0]
	}
	return kind, stackName, customPath, backupName
}

func hasTag(tags []string, want string) bool {
	for _, tag := range tags {
		if tag == want {
			return true
		}
	}
	return false
}

type snapshotMetaHeader struct {
	Format      int    `json:"format"`
	CoreVersion string `json:"core_version"`
	ServerID    string `json:"server_id"`
	ServerName  string `json:"server_name"`
}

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

// capture runs one metadata/control restic command with timeout and retryWatch.
func (t *resticTool) capture(ctx context.Context, timeout time.Duration, args, envOverride []string, maxOut int) ([]byte, *resticErr) {
	env := t.env
	if envOverride != nil {
		env = envOverride
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stdout, stderr, code, gaveUp, err := runResticCapture(cctx, t.bin, args, env, maxOut)
	if rerr := classifyResticExit(ctx, cctx, timeout, stdout, stderr, code, gaveUp, err); rerr != nil {
		return stdout, rerr
	}
	return stdout, nil
}

// catConfig reads the repository's config JSON.
func (t *resticTool) catConfig(ctx context.Context, noLock bool) (resticRepoConfig, *resticErr) {
	args := []string{"cat", "config"}
	if noLock {
		args = append(args, "--no-lock")
	}
	args = append(args, "--json")
	stdout, rerr := t.capture(ctx, checkTimeout, args, nil, maxMetaStdout)
	if rerr != nil {
		return resticRepoConfig{}, rerr
	}
	var cfg resticRepoConfig
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &cfg); err != nil {
		return resticRepoConfig{}, &resticErr{
			status: runfile.StatusUnreachable,
			msg:    fmt.Sprintf("read repository config: %v", err),
		}
	}
	return cfg, nil
}

// requireFormat2 checks that the repository opens and uses restic format >= 2.
func (t *resticTool) requireFormat2(ctx context.Context) (resticRepoConfig, *resticErr) {
	cfg, rerr := t.catConfig(ctx, true)
	if rerr != nil {
		return resticRepoConfig{}, rerr
	}
	if cfg.Version < 2 {
		return cfg, &resticErr{
			status: runfile.StatusOldFormat,
			msg: fmt.Sprintf(
				"This repository uses restic format %d. Upgrade it with \"restic migrate upgrade_repo_v2\" before adding it.",
				cfg.Version,
			),
		}
	}
	return cfg, nil
}

// initRepo initializes a new format-2 repository with retryWatch fast-fail.
func (t *resticTool) initRepo(ctx context.Context) *resticErr {
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	stdout, stderr, code, gaveUp, err := runResticCapture(cctx, t.bin,
		[]string{"init", "--repository-version", "2", "--json"}, t.env, maxMetaStdout)
	if rerr := classifyResticExit(ctx, cctx, checkTimeout, stdout, stderr, code, gaveUp, err); rerr != nil {
		if rerr.status == runfile.StatusUnreachable &&
			strings.Contains(strings.ToLower(resticErrorFromOutput(stdout, stderr)), "config file already exists") {
			return &resticErr{status: runfile.StatusAlreadyExists, msg: errAlreadyExists}
		}
		return rerr
	}
	return nil
}

// resticKeyAddedRE matches `restic key add`'s line naming the new key.
var resticKeyAddedRE = regexp.MustCompile(`saved new key with ID ([0-9a-f]+)`)

// addKey wraps the repository's master key with ps.NewPassword (`restic key add`)
// and verifies the new password opens the repository on its own.
func (t *resticTool) addKey(ctx context.Context, ps runfile.ProbeSpec) (string, *resticErr) {
	newFile := filepath.Join(t.r.spec.WorkDir, fmt.Sprintf("dest-%d.restic.newkey", t.dest.ID))
	if err := os.WriteFile(newFile, []byte(ps.NewPassword), 0o600); err != nil {
		return "", &resticErr{status: runfile.StatusUnreachable, msg: fmt.Sprintf("write the new password file: %v", err)}
	}
	defer os.Remove(newFile)

	args := []string{"key", "add", "--new-password-file", newFile}
	if ps.KeyHost != "" {
		args = append(args, "--host", ps.KeyHost)
	}
	if ps.KeyUser != "" {
		args = append(args, "--user", ps.KeyUser)
	}
	t.r.log.printf("restic: adding a key")
	stdout, rerr := t.capture(ctx, checkTimeout, args, nil, maxMetaStdout)
	if rerr != nil {
		return "", rerr
	}
	keyID := ""
	if m := resticKeyAddedRE.FindSubmatch(stdout); m != nil {
		keyID = string(m[1])
	}

	env := make([]string, 0, len(t.env))
	for _, kv := range t.env {
		if !strings.HasPrefix(kv, "RESTIC_PASSWORD_FILE=") {
			env = append(env, kv)
		}
	}
	env = append(env, "RESTIC_PASSWORD_FILE="+newFile)
	if _, verr := t.capture(ctx, checkTimeout, []string{"cat", "config", "--json"}, env, maxMetaStdout); verr != nil {
		verr.status = runfile.StatusUnreachable
		if !strings.HasPrefix(verr.msg, "restic could not reach") && !strings.HasPrefix(verr.msg, "no answer from") {
			verr.msg = "the new key was added but does not open the repository: " + verr.msg
		}
		return keyID, verr
	}
	return keyID, nil
}

// snapshots lists homelab-ngx snapshots (optionally filtered by host).
func (t *resticTool) snapshots(ctx context.Context, host string) ([]resticSnapshot, *resticErr) {
	host = strings.TrimSpace(host)
	args := []string{"snapshots", "--no-lock", "--json", "--tag", resticTagHomelab}
	if host != "" {
		args = append(args, "--host", host)
	}
	stdout, rerr := t.capture(ctx, checkTimeout, args, nil, maxSnapshotsStdout)
	if rerr != nil {
		return nil, rerr
	}
	raw := bytes.TrimSpace(stdout)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var all []resticSnapshot
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, &resticErr{status: runfile.StatusUnreachable, msg: fmt.Sprintf("parse restic snapshots: %v", err)}
	}
	out := make([]resticSnapshot, 0, len(all))
	for _, snap := range all {
		// D20: snapshots without the homelab-ngx tag get no handling.
		if !hasTag(snap.Tags, resticTagHomelab) {
			continue
		}
		if host != "" && snap.Hostname != host {
			continue
		}
		out = append(out, snap)
	}
	return out, nil
}

// dump reads one file out of snapID with retryWatch and dumpTimeout.
func (t *resticTool) dump(ctx context.Context, snapID, filePath string) ([]byte, *resticErr) {
	return t.capture(ctx, dumpTimeout, []string{"dump", "--no-lock", snapID, filePath}, nil, maxMetaStdout)
}

func (t *resticTool) dumpJSON(ctx context.Context, snapID, filePath string, dst any) bool {
	stdout, rerr := t.dump(ctx, snapID, filePath)
	if rerr != nil {
		return false
	}
	return json.NewDecoder(io.LimitReader(bytes.NewReader(stdout), maxMetaStdout)).Decode(dst) == nil
}

// streamLS streams `restic ls --no-lock --json [--recursive] <snapID> [targetPath]`
// node by node with retryWatch fast-fail wired on stderr. Returning false from
// onNode stops reading early without error.
func (t *resticTool) streamLS(ctx context.Context, snapID, targetPath string, recursive bool, timeout time.Duration, onNode func(resticLSNode) bool) *resticErr {
	args := []string{"ls", "--no-lock", "--json"}
	if recursive {
		args = append(args, "--recursive")
	}
	args = append(args, snapID)
	if targetPath != "" {
		args = append(args, targetPath)
	}

	tctx, tcancel := context.WithTimeout(ctx, timeout)
	defer tcancel()
	sctx, scancel := context.WithCancel(tctx)
	defer scancel()

	errBuf := &limitedBuffer{max: maxResticStderr}
	watch := &retryWatch{stop: scancel}
	var (
		mu           sync.Mutex
		stoppedEarly bool
	)
	code, err := runStream(sctx, t.bin, "", args, t.env, io.MultiWriter(errBuf, watch), func(line []byte) {
		mu.Lock()
		early := stoppedEarly
		mu.Unlock()
		if early || len(line) == 0 || line[0] != '{' {
			return
		}
		var n resticLSNode
		if json.Unmarshal(line, &n) != nil || !n.isNode() {
			return
		}
		if !onNode(n) {
			mu.Lock()
			stoppedEarly = true
			mu.Unlock()
			scancel()
		}
	})
	mu.Lock()
	early := stoppedEarly
	mu.Unlock()
	if early {
		return nil
	}
	gaveUp := ""
	if last, ok := watch.gaveUp(); ok {
		gaveUp = errRetried(last)
	}
	return classifyResticExit(ctx, tctx, timeout, nil, errBuf.buf.Bytes(), code, gaveUp, err)
}

// aggregateServers folds a snapshot list into per-server BrowseServer entries
// (ordered newest backup first), reading server_name and core_version from the
// newest server.json or stack.json snapshot for each server.
func (t *resticTool) aggregateServers(ctx context.Context, snaps []resticSnapshot) []runfile.BrowseServer {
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
		kind, stackName, customPath, _ := snap.classifyTags()
		id := snap.fullID()
		switch kind {
		case runfile.BrowseKindStack:
			a.stacks[stackName] = struct{}{}
			if id != "" && (a.stackMeta == nil || snap.Time.After(a.stackMeta.at)) {
				a.stackMeta = &metaCand{snapID: id, path: runfile.MetaStackFile, at: snap.Time}
			}
		case runfile.BrowseKindServer:
			a.serverSnapshots++
			if id != "" && (a.serverMeta == nil || snap.Time.After(a.serverMeta.at)) {
				a.serverMeta = &metaCand{snapID: id, path: runfile.MetaServerFile, at: snap.Time}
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
			var hdr snapshotMetaHeader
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
	return out
}

// readSummary reads the per-server homelab-ngx snapshot summary.
func (t *resticTool) readSummary(ctx context.Context) ([]runfile.ServerSummary, error) {
	snaps, rerr := t.snapshots(ctx, "")
	if rerr != nil {
		return nil, rerr
	}
	if len(snaps) == 0 {
		return []runfile.ServerSummary{}, nil
	}
	servers := t.aggregateServers(ctx, snaps)
	out := make([]runfile.ServerSummary, len(servers))
	for i, srv := range servers {
		out[i] = runfile.ServerSummary{
			ServerID:    srv.ServerID,
			ServerName:  srv.ServerName,
			Stacks:      srv.StackCount,
			LastBackup:  srv.LastBackup,
			CoreVersion: srv.CoreVersion,
		}
	}
	return out, nil
}

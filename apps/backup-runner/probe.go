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
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

const (
	maxProbeStdout = 16 << 20 // 16 MiB for `restic snapshots --json`
	maxMetaStdout  = 4 << 20  // 4 MiB for `/homelab/stack.json` or `/homelab/server.json`
	maxProbeStderr = 64 << 10 // 64 KiB for error text
)

const (
	errAlreadyExists = "This location already holds a backup. Add it as an existing backup."
	errNotFound      = "No backup repository was found at this location."
	errWrongPassword = "Wrong password for this repository."
	errNoSnapshots   = "This repository holds no homelab-ngx backups."
)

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

// probeRetries is how many failed backend requests a probe lets restic retry
// before it gives up. restic retries a failing request for minutes (a wrong
// key, a bucket that does not exist, a host that does not resolve) and says
// so only on stderr; the operator waiting on the form wants that error now.
const probeRetries = 3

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
	if len(w.partial) > maxProbeStderr {
		w.partial = nil
	}
	return len(p), nil
}

// gaveUp returns the backend error when the watch stopped restic.
func (w *retryWatch) gaveUp() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last, w.n >= probeRetries
}

// errRetried is the probe's error after restic kept retrying a failed request.
func errRetried(last string) string {
	if len(last) > 1000 {
		last = last[:1000] + "…"
	}
	return "restic could not reach the repository: " + last
}

// runProbeCapture is runCapture for a probe: restic is stopped after
// probeRetries retried requests, and gaveUp holds restic's error then.
func runProbeCapture(ctx context.Context, bin string, args, env []string, maxOut int) (stdout, stderr []byte, code int, gaveUp string, err error) {
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := &retryWatch{stop: cancel}
	stdout, stderr, code, err = runCaptureWatch(wctx, bin, args, env, maxOut, w)
	if last, ok := w.gaveUp(); ok {
		return stdout, stderr, code, errRetried(last), nil
	}
	return stdout, stderr, code, "", err
}

// runCapture runs bin with separate bounded stdout and stderr buffers so JSON
// output on stdout is never mixed with diagnostic lines on stderr.
func runCapture(ctx context.Context, bin string, args, env []string, maxOut int) (stdout, stderr []byte, code int, err error) {
	return runCaptureWatch(ctx, bin, args, env, maxOut, nil)
}

func runCaptureWatch(ctx context.Context, bin string, args, env []string, maxOut int, watch io.Writer) (stdout, stderr []byte, code int, err error) {
	out := &limitedBuffer{max: maxOut}
	errBuf := &limitedBuffer{max: maxProbeStderr}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = out
	cmd.Stderr = errBuf
	if watch != nil {
		cmd.Stderr = io.MultiWriter(errBuf, watch)
	}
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

type resticRepoConfig struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
}

type resticSnapshot struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"short_id"`
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname"`
	Tags     []string  `json:"tags"`
	Paths    []string  `json:"paths"`
}

type snapshotMetaHeader struct {
	CoreVersion string `json:"core_version"`
	ServerID    string `json:"server_id"`
	ServerName  string `json:"server_name"`
}

func (t *resticTool) probe(ctx context.Context, ps runfile.ProbeSpec) runfile.ProbeResult {
	switch ps.Mode {
	case runfile.ProbeNew, runfile.ProbeExisting, runfile.ProbeSummary:
	case runfile.ProbeAddKey:
		if ps.NewPassword == "" {
			return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: "no new password to add"}
		}
	default:
		return runfile.ProbeResult{
			Status: runfile.ProbeStatusUnreachable,
			Error:  fmt.Sprintf("unknown probe mode %q", ps.Mode),
		}
	}
	if err := t.setup(); err != nil {
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: err.Error()}
	}

	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	stdout, stderr, code, gaveUp, err := runProbeCapture(cctx, t.bin, []string{"cat", "config", "--json"}, t.env, maxMetaStdout)
	switch {
	case gaveUp != "":
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: gaveUp}
	case err != nil:
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: err.Error()}
	case cctx.Err() != nil && ctx.Err() == nil:
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: fmt.Sprintf("no answer from the repository within %s", checkTimeout)}
	}

	if ps.Mode == runfile.ProbeNew {
		return t.probeNew(ctx, ps.Init, stdout, stderr, code)
	}

	switch code {
	case resticNoRepository:
		return runfile.ProbeResult{Status: runfile.ProbeStatusNotFound, Error: errNotFound}
	case resticWrongPassword:
		return runfile.ProbeResult{Status: runfile.ProbeStatusWrongPassword, Error: errWrongPassword}
	case 0:
	default:
		return runfile.ProbeResult{
			Status: runfile.ProbeStatusUnreachable,
			Error:  exitError("restic", code, resticErrorFromOutput(stdout, stderr)),
		}
	}

	if ps.Mode == runfile.ProbeAddKey {
		return t.addKey(ctx, ps)
	}

	var cfg resticRepoConfig
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &cfg); err != nil {
		return runfile.ProbeResult{
			Status: runfile.ProbeStatusUnreachable,
			Error:  fmt.Sprintf("read repository config: %v", err),
		}
	}
	if cfg.Version < 2 {
		return runfile.ProbeResult{
			Status:      runfile.ProbeStatusOldFormat,
			RepoVersion: cfg.Version,
			Error: fmt.Sprintf(
				"This repository uses restic format %d. Upgrade it with \"restic migrate upgrade_repo_v2\" before adding it.",
				cfg.Version,
			),
		}
	}

	servers, err := t.readSummary(ctx)
	if err != nil {
		return runfile.ProbeResult{
			Status:      runfile.ProbeStatusUnreachable,
			RepoVersion: cfg.Version,
			Error:       err.Error(),
		}
	}
	if ps.Mode == runfile.ProbeExisting && len(servers) == 0 {
		return runfile.ProbeResult{
			Status:      runfile.ProbeStatusNoSnapshots,
			RepoVersion: cfg.Version,
			Error:       errNoSnapshots,
		}
	}
	return runfile.ProbeResult{
		Status:      runfile.ProbeStatusOK,
		RepoVersion: cfg.Version,
		Servers:     servers,
	}
}

// resticKeyAddedRE matches `restic key add`'s line naming the new key.
var resticKeyAddedRE = regexp.MustCompile(`saved new key with ID ([0-9a-f]+)`)

// addKey adds a key for ps.NewPassword with `restic key add`, which wraps the
// repository's master key with the new password: no data is rewritten and
// every existing key, the current one included, keeps working. It then opens
// the repository with the new password alone, so the daemon stores a password
// that is known to work.
func (t *resticTool) addKey(ctx context.Context, ps runfile.ProbeSpec) runfile.ProbeResult {
	newFile := filepath.Join(t.r.spec.WorkDir, fmt.Sprintf("dest-%d.restic.newkey", t.dest.ID))
	if err := os.WriteFile(newFile, []byte(ps.NewPassword), 0o600); err != nil {
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: fmt.Sprintf("write the new password file: %v", err)}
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
	actx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	stdout, stderr, code, gaveUp, err := runProbeCapture(actx, t.bin, args, t.env, maxMetaStdout)
	switch {
	case gaveUp != "":
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: gaveUp}
	case err != nil:
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: err.Error()}
	case actx.Err() != nil && ctx.Err() == nil:
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: fmt.Sprintf("no answer from the repository within %s", checkTimeout)}
	case code == resticWrongPassword:
		return runfile.ProbeResult{Status: runfile.ProbeStatusWrongPassword, Error: errWrongPassword}
	case code != 0:
		return runfile.ProbeResult{
			Status: runfile.ProbeStatusUnreachable,
			Error:  exitError("restic", code, resticErrorFromOutput(stdout, stderr)),
		}
	}
	keyID := ""
	if m := resticKeyAddedRE.FindSubmatch(stdout); m != nil {
		keyID = string(m[1])
	}

	// The new password alone must open the repository.
	env := make([]string, 0, len(t.env))
	for _, kv := range t.env {
		if !strings.HasPrefix(kv, "RESTIC_PASSWORD_FILE=") {
			env = append(env, kv)
		}
	}
	env = append(env, "RESTIC_PASSWORD_FILE="+newFile)
	vctx, vcancel := context.WithTimeout(ctx, checkTimeout)
	defer vcancel()
	vout, verr, vcode, vgaveUp, err := runProbeCapture(vctx, t.bin, []string{"cat", "config", "--json"}, env, maxMetaStdout)
	switch {
	case vgaveUp != "":
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, KeyID: keyID, Error: vgaveUp}
	case err != nil:
		return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, KeyID: keyID, Error: err.Error()}
	case vcode != 0:
		return runfile.ProbeResult{
			Status: runfile.ProbeStatusUnreachable, KeyID: keyID,
			Error: "the new key was added but does not open the repository: " +
				exitError("restic", vcode, resticErrorFromOutput(vout, verr)),
		}
	}
	return runfile.ProbeResult{Status: runfile.ProbeStatusOK, KeyID: keyID}
}

func (t *resticTool) probeNew(ctx context.Context, doInit bool, stdout, stderr []byte, code int) runfile.ProbeResult {
	switch code {
	case 0:
		var cfg resticRepoConfig
		_ = json.Unmarshal(bytes.TrimSpace(stdout), &cfg)
		return runfile.ProbeResult{
			Status:      runfile.ProbeStatusAlreadyExists,
			RepoVersion: cfg.Version,
			Error:       errAlreadyExists,
		}
	case resticWrongPassword:
		return runfile.ProbeResult{
			Status: runfile.ProbeStatusAlreadyExists,
			Error:  errAlreadyExists,
		}
	case resticNoRepository:
		if !doInit {
			return runfile.ProbeResult{Status: runfile.ProbeStatusOK}
		}
		t.r.log.printf("restic: initializing format 2 repository")
		ictx, cancel := context.WithTimeout(ctx, checkTimeout)
		defer cancel()
		out, errOut, icode, gaveUp, err := runProbeCapture(ictx, t.bin, []string{"init", "--repository-version", "2", "--json"}, t.env, maxMetaStdout)
		switch {
		case gaveUp != "":
			return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: gaveUp}
		case err != nil:
			return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: err.Error()}
		case ictx.Err() != nil && ctx.Err() == nil:
			return runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, Error: fmt.Sprintf("no answer from the repository within %s", checkTimeout)}
		case icode == 0:
			return runfile.ProbeResult{
				Status:      runfile.ProbeStatusOK,
				RepoVersion: 2,
				Initialized: true,
			}
		default:
			msg := resticErrorFromOutput(out, errOut)
			if strings.Contains(strings.ToLower(msg), "config file already exists") {
				return runfile.ProbeResult{Status: runfile.ProbeStatusAlreadyExists, Error: errAlreadyExists}
			}
			return runfile.ProbeResult{
				Status: runfile.ProbeStatusUnreachable,
				Error:  exitError("restic", icode, msg),
			}
		}
	default:
		return runfile.ProbeResult{
			Status: runfile.ProbeStatusUnreachable,
			Error:  exitError("restic", code, resticErrorFromOutput(stdout, stderr)),
		}
	}
}

// readSummary reads `restic snapshots --no-lock --json --tag homelab-ngx` and
// aggregates one ServerSummary per server, reading server_name and core_version
// from the newest server.json or stack.json snapshot for each server.
func (t *resticTool) readSummary(ctx context.Context) ([]runfile.ServerSummary, error) {
	sctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	stdout, stderr, code, gaveUp, err := runProbeCapture(sctx, t.bin,
		[]string{"snapshots", "--no-lock", "--json", "--tag", resticTagHomelab}, t.env, maxProbeStdout)
	switch {
	case gaveUp != "":
		return nil, errors.New(gaveUp)
	case err != nil:
		return nil, err
	case sctx.Err() != nil && ctx.Err() == nil:
		return nil, fmt.Errorf("no answer from the repository within %s", checkTimeout)
	case code != 0:
		return nil, errors.New(exitError("restic", code, resticErrorFromOutput(stdout, stderr)))
	}

	raw := bytes.TrimSpace(stdout)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return []runfile.ServerSummary{}, nil
	}
	var snaps []resticSnapshot
	if err := json.Unmarshal(raw, &snaps); err != nil {
		return nil, fmt.Errorf("parse restic snapshots: %w", err)
	}
	if len(snaps) == 0 {
		return []runfile.ServerSummary{}, nil
	}

	type metaCand struct {
		snapID string
		path   string
		at     time.Time
	}
	type serverAcc struct {
		serverID   string
		stacks     map[string]struct{}
		lastBackup time.Time
		serverMeta *metaCand
		stackMeta  *metaCand
	}
	byServer := map[string]*serverAcc{}
	for _, snap := range snaps {
		if !hasTag(snap.Tags, resticTagHomelab) {
			continue
		}
		sid := strings.TrimSpace(snap.Hostname)
		if sid == "" {
			sid = "unknown"
		}
		acc := byServer[sid]
		if acc == nil {
			acc = &serverAcc{serverID: sid, stacks: map[string]struct{}{}}
			byServer[sid] = acc
		}
		if snap.Time.After(acc.lastBackup) {
			acc.lastBackup = snap.Time
		}
		snapID := snap.ID
		if snapID == "" {
			snapID = snap.ShortID
		}
		isServer := false
		isStack := false
		for _, tag := range snap.Tags {
			if tag == "server" {
				isServer = true
			} else if name, ok := strings.CutPrefix(tag, "stack="); ok && name != "" {
				acc.stacks[name] = struct{}{}
				isStack = true
			}
		}
		if snapID != "" && isServer && (acc.serverMeta == nil || snap.Time.After(acc.serverMeta.at)) {
			acc.serverMeta = &metaCand{snapID: snapID, path: "/homelab/server.json", at: snap.Time}
		}
		if snapID != "" && isStack && (acc.stackMeta == nil || snap.Time.After(acc.stackMeta.at)) {
			acc.stackMeta = &metaCand{snapID: snapID, path: "/homelab/stack.json", at: snap.Time}
		}
	}

	out := make([]runfile.ServerSummary, 0, len(byServer))
	for _, acc := range byServer {
		var cands []*metaCand
		switch {
		case acc.serverMeta != nil && acc.stackMeta != nil:
			if acc.stackMeta.at.After(acc.serverMeta.at) {
				cands = []*metaCand{acc.stackMeta, acc.serverMeta}
			} else {
				cands = []*metaCand{acc.serverMeta, acc.stackMeta}
			}
		case acc.serverMeta != nil:
			cands = []*metaCand{acc.serverMeta}
		case acc.stackMeta != nil:
			cands = []*metaCand{acc.stackMeta}
		}
		name := acc.serverID
		coreVersion := ""
		for _, c := range cands {
			hdr, ok := t.dumpMetaHeader(ctx, c.snapID, c.path)
			if !ok {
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
		out = append(out, runfile.ServerSummary{
			ServerID:    acc.serverID,
			ServerName:  name,
			Stacks:      len(acc.stacks),
			LastBackup:  acc.lastBackup.UTC(),
			CoreVersion: coreVersion,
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
	return out, nil
}

func (t *resticTool) dumpMetaHeader(ctx context.Context, snapID, filePath string) (snapshotMetaHeader, bool) {
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stdout, _, code, err := runCapture(dctx, t.bin, []string{"dump", "--no-lock", snapID, filePath}, t.env, maxMetaStdout)
	if err != nil || code != 0 {
		return snapshotMetaHeader{}, false
	}
	var hdr snapshotMetaHeader
	if err := json.NewDecoder(io.LimitReader(bytes.NewReader(stdout), maxMetaStdout)).Decode(&hdr); err != nil {
		return snapshotMetaHeader{}, false
	}
	return hdr, true
}

func hasTag(tags []string, want string) bool {
	for _, tag := range tags {
		if tag == want {
			return true
		}
	}
	return false
}

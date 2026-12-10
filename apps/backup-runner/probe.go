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
	"sort"
	"strings"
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

// runCapture runs bin with separate bounded stdout and stderr buffers so JSON
// output on stdout is never mixed with diagnostic lines on stderr.
func runCapture(ctx context.Context, bin string, args, env []string, maxOut int) (stdout, stderr []byte, code int, err error) {
	out := &limitedBuffer{max: maxOut}
	errBuf := &limitedBuffer{max: maxProbeStderr}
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
	stdout, stderr, code, err := runCapture(cctx, t.bin, []string{"cat", "config", "--json"}, t.env, maxMetaStdout)
	switch {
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
		out, errOut, icode, err := runCapture(ictx, t.bin, []string{"init", "--repository-version", "2", "--json"}, t.env, maxMetaStdout)
		switch {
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
	stdout, stderr, code, err := runCapture(sctx, t.bin,
		[]string{"snapshots", "--no-lock", "--json", "--tag", resticTagHomelab}, t.env, maxProbeStdout)
	switch {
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

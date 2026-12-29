package stacks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/sysupdates"
)

// Kinds and results of a stored attempt (stack_updates).
const (
	attemptInstall  = "install"
	attemptUpdate   = "update"
	attemptRollback = "rollback"

	resultRunning     = "running"
	resultHealthy     = "healthy"
	resultRolledBack  = "rolled_back"
	resultBuildFailed = "build_failed"
	resultFailed      = "failed"
)

// maxBuildLog caps the log kept per build or attempt. A failed nix build prints
// its last lines; the cap keeps the head, which names the step, and the tail,
// which has the error.
const maxBuildLog = 256 << 10

// BuildLog is a capped build or attempt log: every phase and build output line.
// It keeps the first half of maxBuildLog and the most recent rest.
type BuildLog struct {
	head, tail strings.Builder
	dropped    int
}

// Line appends one line to the log, dropping middle lines on a line boundary
// once the log exceeds maxBuildLog.
func (l *BuildLog) Line(s string) {
	s += "\n"
	if l.head.Len()+len(s) <= maxBuildLog/2 {
		l.head.WriteString(s)
		return
	}
	l.tail.WriteString(s)
	if over := l.tail.Len() - maxBuildLog/2; over > 0 {
		rest := l.tail.String()[over:]
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			rest = rest[i+1:]
		}
		l.dropped += l.tail.Len() - len(rest)
		l.tail.Reset()
		l.tail.WriteString(rest)
	}
}

func (l *BuildLog) String() string {
	if l.dropped == 0 {
		return l.head.String() + l.tail.String()
	}
	return fmt.Sprintf("%s[… %d bytes left out …]\n%s", l.head.String(), l.dropped, l.tail.String())
}

// startAttempt stores the attempt an operation makes. A failure to store it
// is logged, not fatal: the operation is what matters.
func (s *Service) startAttempt(ctx context.Context, o *operation, name, kind, rev string, from int64) {
	id, err := s.st.Queries().InsertStackUpdate(ctx, store.InsertStackUpdateParams{
		Stack: name, Kind: kind, Rev: rev, FromGeneration: from, Now: s.now().UnixMilli(),
	})
	if err != nil {
		s.log.Warn("stack attempt not recorded", "stack", name, "error", err)
		return
	}
	s.mu.Lock()
	o.attempt = id
	o.attemptStack = name
	o.attemptKind = kind
	onAttempt := o.onAttempt
	s.mu.Unlock()
	if onAttempt != nil {
		onAttempt(id)
	}
}

// attemptBuilt stores the generation an attempt built and the packages that
// changed from the generation before it, which the operator reads while the
// switch and health check run.
func (s *Service) attemptBuilt(ctx context.Context, o *operation, to int64, fromSystem, toSystem string) {
	s.mu.Lock()
	id := o.attempt
	s.mu.Unlock()
	if id == 0 {
		return
	}
	changes := []sysupdates.UpdateChange{}
	if fromSystem != "" && fromSystem != toSystem {
		c, err := s.packageChanges(ctx, fromSystem, toSystem)
		if err != nil {
			s.logf(o, "package changes unavailable: %v", err)
		} else {
			changes = c
		}
	}
	b, _ := json.Marshal(changes)
	if err := s.st.Queries().SetStackUpdateBuilt(ctx, store.SetStackUpdateBuiltParams{
		ID: id, ToGeneration: to, Changes: string(b),
	}); err != nil {
		s.log.Warn("stack attempt not updated", "attempt", id, "error", err)
	}
}

// packageChanges lists the packages whose versions differ between the
// closures of two built systems.
func (s *Service) packageChanges(ctx context.Context, fromSystem, toSystem string) ([]sysupdates.UpdateChange, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// iets exits 1 when the closures differ and 2 when it fails.
	res, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "iets",
		Args:       []string{"diff", "--closure", "--json", fromSystem, toSystem},
		ExpectExit: []int{1},
	})
	if err != nil && res.ExitCode != 1 {
		return nil, err
	}
	changes, perr := sysupdates.ParseClosureDiff(res.Stdout)
	if perr != nil && err != nil {
		// Exit 1 without a diff: iets did not start.
		return nil, err
	}
	return changes, perr
}

// endAttempt stores how the operation's attempt ended. A daemon that is
// shutting down leaves it running; the next one marks it interrupted.
func (s *Service) endAttempt(ctx context.Context, o *operation, err error) {
	s.mu.Lock()
	id, stack, kind, result, notified, quiet, log := o.attempt, o.attemptStack, o.attemptKind, o.result, o.notified, o.quiet, o.log.String()
	s.mu.Unlock()
	if id == 0 || ctx.Err() != nil {
		return
	}
	reason := ""
	if err != nil {
		reason = err.Error()
		if result == "" {
			result = resultFailed
		}
	} else if result == "" {
		result = resultHealthy
	}
	if ferr := s.st.Queries().FinishStackUpdate(ctx, store.FinishStackUpdateParams{
		ID: id, Now: s.now().UnixMilli(), Result: result, Reason: reason, Log: log,
	}); ferr != nil {
		s.log.Warn("stack attempt not finished", "attempt", id, "error", ferr)
	}
	// A quiet update that went well is what the operator chose not to
	// hear of; one that failed is told like any other.
	if !notified && result != resultRolledBack && !(quiet && result == resultHealthy) {
		s.notifyAttempt(ctx, stack, kind, result, reason)
	}
}

var attemptNotices = map[string]struct {
	okTitle  string
	okCode   notifications.Code
	failCode notifications.Code
}{
	attemptInstall:  {"installed", notifications.CodeStackInstalled, notifications.CodeStackInstallFailed},
	attemptUpdate:   {"updated", notifications.CodeStackUpdated, notifications.CodeStackUpdateFailed},
	attemptRollback: {"rolled back", notifications.CodeStackRolledBack, notifications.CodeStackRollbackFailed},
}

func (s *Service) notifyAttempt(ctx context.Context, stack, kind, result, reason string) {
	if s.notifier == nil || stack == "" || s.jobsService() != nil {
		return
	}
	spec, ok := attemptNotices[kind]
	if !ok {
		return
	}
	msg := notifications.Message{
		Severity: notifications.Alert,
		Title:    "Stack " + stack + " " + kind + " failed",
		Body:     reason,
		Path:     "/stacks/" + stack,
		Event:    "stack." + kind,
		Key:      "stack-" + kind + ":" + stack,
		Code:     spec.failCode,
		Fields:   notifications.Fields{"stack": stack},
	}
	switch {
	case result == resultHealthy:
		msg.Severity, msg.Title, msg.Body, msg.Code = notifications.Info, "Stack "+stack+" "+spec.okTitle, "", spec.okCode
	case kind == attemptUpdate && result == resultBuildFailed:
		msg.Title, msg.Code = "Stack "+stack+" build failed", notifications.CodeStackBuildFailed
	}
	if msg.Severity == notifications.Alert {
		msg.Fields["error"] = reason
	}
	if _, err := s.notifier.Send(ctx, msg); err != nil && !errors.Is(err, notifications.ErrNoChannels) {
		s.log.Warn("stack attempt notification not delivered", "stack", stack, "kind", kind, "error", err)
	}
}

// setResult records an outcome that is not plain success or failure.
func (s *Service) setResult(o *operation, result string) {
	s.mu.Lock()
	o.result = result
	s.mu.Unlock()
}

// logf adds a line to the operation's attempt log.
func (s *Service) logf(o *operation, format string, a ...any) {
	s.mu.Lock()
	o.log.Line(time.Now().Format("15:04:05 ") + fmt.Sprintf(format, a...))
	s.mu.Unlock()
}

// buildLogged builds the output fragment (#attr.path) of the flake
// reference url. It reads nix's structured log: the operation shows how far
// the build is while it runs, and the attempt's log gets the lines nix
// would have printed, a build's output after its package's name.
//
// When the memory profile lends the build tmpfs (scratch.go) the build's
// scratch goes there. A build that runs out of room in it, or is killed,
// is built once more in Nix's own build directory on disk.
func (s *Service) buildLogged(ctx context.Context, o *operation, sshKey, url, fragment string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()
	ref, err := s.buildRef(ctx, url)
	if err != nil {
		return "", fmt.Errorf("building: %w", err)
	}
	dir, why, release := s.buildScratch()
	defer release()
	if dir != "" {
		s.logf(o, "build scratch in RAM (%s)", dir)
	} else if why != "" {
		s.logf(o, "build scratch on disk: %s", why)
	}
	out, err := s.runBuild(ctx, o, sshKey, ref+fragment, dir)
	if dir == "" || err == nil || ctx.Err() != nil || !scratchFailed(err) {
		return out, err
	}
	release()
	s.logf(o, "the build failed in RAM (%v); building again on disk", err)
	return s.runBuild(ctx, o, sshKey, ref+fragment, "")
}

// errScratchFull is a build that ran out of room or was killed: one the
// build tmpfs may have caused.
type errScratchFull struct{ error }

func (e errScratchFull) Unwrap() error { return e.error }

// scratchFailed reports whether err is a build the build tmpfs may have
// failed.
func scratchFailed(err error) bool {
	var e errScratchFull
	return errors.As(err, &e)
}

// noSpaceRE matches ENOSPC as a builder or nix prints it; killedRE nix's
// word for a builder the kernel or systemd-oomd killed. When systemd-oomd
// kills nix-daemon.service whole, nix says only that the daemon went away.
var (
	noSpaceRE = regexp.MustCompile(`(?i)no space left on device`)
	killedRE  = regexp.MustCompile(`signal 9\b|\(Killed\)|daemon disconnected unexpectedly`)
)

// killed reports whether the command was killed by SIGKILL, or exited 137
// (a shell's report of the same).
func killed(err error) bool {
	var ce *cmdrunner.Error
	if errors.As(err, &ce) && ce.Result.ExitCode == 137 {
		return true
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL {
			return true
		}
	}
	return false
}

// runBuild runs one nix build of target, with its scratch in buildDir
// when that is not "".
func (s *Service) runBuild(ctx context.Context, o *operation, sshKey, target, buildDir string) (string, error) {
	args := []string{"--extra-experimental-features", "nix-command flakes",
		"build", "--no-link", "--print-out-paths", "--print-build-logs", "--log-format", "internal-json"}
	if buildDir != "" {
		args = append(args, "--option", "build-dir", buildDir)
	}
	args = append(args, "--", target)
	nix := &nixLog{}
	s.mu.Lock()
	o.nix = nix
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		o.nix = nil
		s.mu.Unlock()
	}()
	noSpace := false
	res, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "nix",
		Args: args, Env: s.nixEnvFor(sshKey),
		// The log is read a line at a time; kept whole it is many megabytes.
		DropStderr: true,
		OnLine: func(stream, line string) {
			ev, ok := parseNixEvent(line)
			s.mu.Lock()
			defer s.mu.Unlock()
			if noSpaceRE.MatchString(line) {
				noSpace = true
			}
			if !ok || stream == "stdout" {
				o.log.Line(line)
				return
			}
			prevBuilt, prevToBuild := nix.buildCounts()
			for _, l := range nix.apply(ev, s.now()) {
				o.log.Line(l)
			}
			curBuilt, curToBuild := nix.buildCounts()
			onProg := o.onProgress
			if onProg != nil && (curBuilt != prevBuilt || curToBuild != prevToBuild) {
				steps := append([]StackStep(nil), o.steps...)
				step := o.step
				view := nix.view()
				s.mu.Unlock()
				onProg(steps, step, view, false)
				s.mu.Lock()
			}
		},
	})
	if err != nil {
		s.mu.Lock()
		why := nix.errorText()
		full := noSpace || noSpaceRE.MatchString(why) || killedRE.MatchString(why) || killed(err)
		s.mu.Unlock()
		// nix's errors are events too; the command's own error has none of them.
		var ce *cmdrunner.Error
		if errors.As(err, &ce) && ce.Result.ExitCode > 0 {
			if why == "" {
				why = fmt.Sprintf("nix build failed (exit %d)", ce.Result.ExitCode)
			}
			err = fmt.Errorf("building: %s", why)
		} else {
			err = fmt.Errorf("building: %w", err)
		}
		if full {
			err = errScratchFull{err}
		}
		return "", err
	}
	return buildPath(res.Stdout)
}

// Updates lists attempts, newest first; stack "" lists every stack's.
func (s *Service) Updates(ctx context.Context, stack string, limit int) ([]StackUpdate, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.st.Queries().ListStackUpdates(ctx, store.ListStackUpdatesParams{Stack: stack, Lim: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]StackUpdate, 0, len(rows))
	for _, r := range rows {
		out = append(out, attemptView(store.StackUpdate{
			ID: r.ID, Stack: r.Stack, Kind: r.Kind, Rev: r.Rev, FromGeneration: r.FromGeneration,
			ToGeneration: r.ToGeneration, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
			Result: r.Result, Reason: r.Reason, Changes: r.Changes,
		}))
	}
	return out, nil
}

// UpdateAttempt returns one attempt with its log.
func (s *Service) UpdateAttempt(ctx context.Context, id int64) (StackUpdate, error) {
	r, err := s.st.Queries().GetStackUpdate(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return StackUpdate{}, httpx.NotFound("unknown_update", "no stack update %d", id)
	}
	if err != nil {
		return StackUpdate{}, err
	}
	v := attemptView(r)
	// A running attempt's log is in memory until it ends.
	if r.Result == resultRunning {
		s.mu.Lock()
		if o := s.ops[r.Stack]; o != nil && o.attempt == id {
			r.Log = o.log.String()
		}
		s.mu.Unlock()
	}
	v.Log = r.Log
	return v, nil
}

func attemptView(r store.StackUpdate) StackUpdate {
	v := StackUpdate{
		Id: r.ID, Stack: r.Stack, Kind: StackUpdateKind(r.Kind), Rev: r.Rev,
		FromGeneration: int(r.FromGeneration), ToGeneration: int(r.ToGeneration),
		StartedAt: time.UnixMilli(r.StartedAt), Result: StackUpdateResult(r.Result),
		Reason: r.Reason, Changes: []sysupdates.UpdateChange{},
	}
	if r.FinishedAt != 0 {
		t := time.UnixMilli(r.FinishedAt)
		v.FinishedAt = &t
	}
	if r.Changes != "" {
		_ = json.Unmarshal([]byte(r.Changes), &v.Changes)
	}
	if v.Changes == nil {
		v.Changes = []sysupdates.UpdateChange{}
	}
	return v
}

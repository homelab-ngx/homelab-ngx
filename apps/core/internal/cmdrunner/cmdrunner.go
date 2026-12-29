package cmdrunner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	logging "homelab-ngx.com/core/internal/logging"
)

type Escalation int

const (
	EscalateNone Escalation = iota
	EscalateAsUser
)

func (e Escalation) String() string {
	switch e {
	case EscalateNone:
		return "none"
	case EscalateAsUser:
		return "impersonate"
	default:
		return "unknown"
	}
}

// maxLine is the longest line a line handler is given. A structured log
// carries a whole error, with its trace, on one line.
const maxLine = 4 << 20

type OutputMode int

const (
	OutputRaw OutputMode = iota
	OutputVerbose
	OutputCombined
)

type Builder struct {
	callerModule   string
	name           string
	args           []string
	user           string
	escalation     Escalation
	cwd            string
	env            []string
	ctx            context.Context
	timeout        time.Duration
	stdin          io.Reader
	lineHandler    func(stream, line string)
	outputMode     OutputMode
	dropStderr     bool
	expectExit     []int
	slice          string
	memoryMax      uint64
	callerCanceled bool // set by logAndError; logs the failure at DEBUG
}

type Result struct {
	Cmd       string
	Args      []string
	ExitCode  int
	Stdout    string
	Stderr    string
	Output    string
	Duration  time.Duration
	Cancelled bool
}

func (r Result) String() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("$ %s\n", strings.Join(r.Args, " ")))
	if r.Stdout != "" {
		sb.WriteString(r.Stdout)
		if !strings.HasSuffix(r.Stdout, "\n") {
			sb.WriteString("\n")
		}
	}
	if r.Stderr != "" {
		sb.WriteString("[stderr]\n")
		sb.WriteString(r.Stderr)
		if !strings.HasSuffix(r.Stderr, "\n") {
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

type Error struct {
	Result Result
	Err    error
}

func (e *Error) Error() string {
	if e.Result.ExitCode > 0 {
		return fmt.Sprintf("command %s exited with code %d: %s", e.Result.Cmd, e.Result.ExitCode, strings.TrimSpace(e.Result.Stderr))
	}
	return fmt.Sprintf("command %s failed: %v", e.Result.Cmd, e.Err)
}

func (e *Error) Unwrap() error {
	return e.Err
}

var canonicalModules = map[string]struct{}{
	"bug": {}, "api": {}, "monitor": {}, "middleware": {},
	"storage": {}, "updates": {}, "cmdrunner": {},
	"systemd": {}, "services": {}, "backups": {}, "notifications": {},
	"sysupdates": {}, "system": {}, "doctor": {}, "stacks": {}, "drafts": {}, "audit": {},
	"hostcfg": {}, "installer": {}, "memprofile": {}, "nixbuild": {}, "routes": {}, "power": {},
}

var cmdrunnerLog = logging.CmdLogger()

const slowCommand = time.Second

var forbiddenCommandNames = map[string]struct{}{
	"sudo":   {},
	"pkexec": {},
	"doas":   {},
	"su":     {},
	"sh":     {},
	"bash":   {},
}

// New creates a Builder for a single command. name is resolved to an
// absolute path via exec.LookPath. args are the command arguments.
// Callers that previously used "sh -c" should use .WithCwd(), .WithEnv(),
// and explicit args instead.
func New(callerModule, name string, args ...string) *Builder {
	if _, ok := canonicalModules[callerModule]; !ok {
		panic(fmt.Sprintf("cmdrunner: invalid caller module %q; must be canonical module", callerModule))
	}
	if name == "" {
		panic("cmdrunner: command name cannot be empty")
	}
	base := name
	if i := strings.LastIndex(name, "/"); i >= 0 {
		base = name[i+1:]
	}
	if _, forbidden := forbiddenCommandNames[base]; forbidden {
		panic(fmt.Sprintf(
			"cmdrunner: refusing %q as command name. Use .AsUser(<user>) for escalation. "+
				"Passing the escalation wrapper inline makes the cmd log line report "+
				"escalation=\"none\" even when it isn't.",
			name,
		))
	}
	return &Builder{
		callerModule: callerModule,
		name:         name,
		args:         args,
		escalation:   EscalateNone,
		outputMode:   OutputRaw,
	}
}

var forbiddenUIDs = map[int]struct{}{0: {}} // never impersonate root

func (b *Builder) AsUser(userName string) *Builder {
	u, err := user.Lookup(userName)
	if err != nil {
		panic(fmt.Sprintf("cmdrunner: AsUser(%q): user not found", userName))
	}
	uid, _ := strconv.Atoi(u.Uid)
	if _, forbidden := forbiddenUIDs[uid]; forbidden {
		panic(fmt.Sprintf("cmdrunner: AsUser(%q): forbidden — cannot impersonate root", userName))
	}
	b.user = userName
	b.escalation = EscalateAsUser
	return b
}

// nixosUserPath builds a PATH that mirrors the standard NixOS login
// environment: wrappers, user-local, nix profiles (home-manager, per-user
// NixOS, default), system path, and finally standard Unix fallbacks.
func nixosUserPath(homeDir, userName string) string {
	return fmt.Sprintf(
		"/run/wrappers/bin:%s/.local/bin:%s/.nix-profile/bin:/nix/profile/bin:"+
			"%s/.local/state/nix/profiles/profile/bin:/etc/profiles/per-user/%s/bin:"+
			"/nix/var/nix/profiles/default/bin:/run/current-system/sw/bin:/usr/bin:/bin",
		homeDir, homeDir, homeDir, userName,
	)
}

// resolveCommand finds name in the given PATH string without mutating the
// process-global PATH environment variable.
func resolveCommand(name, path string) (string, error) {
	if strings.Contains(name, "/") {
		if err := checkExecutable(name); err != nil {
			return "", &exec.Error{Name: name, Err: err}
		}
		return name, nil
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		if checkExecutable(candidate) == nil {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

func checkExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return syscall.EISDIR
	}
	if info.Mode()&0o111 == 0 {
		return os.ErrPermission
	}
	return nil
}

func (b *Builder) WithCwd(dir string) *Builder {
	b.cwd = dir
	return b
}

func (b *Builder) WithEnv(kvs ...string) *Builder {
	b.env = append(b.env, kvs...)
	return b
}

func (b *Builder) WithContext(ctx context.Context) *Builder {
	b.ctx = ctx
	return b
}

func (b *Builder) WithTimeout(d time.Duration) *Builder {
	b.timeout = d
	return b
}

func (b *Builder) WithStdin(r io.Reader) *Builder {
	b.stdin = r
	return b
}

func (b *Builder) WithLineHandler(fn func(stream, line string)) *Builder {
	b.lineHandler = fn
	return b
}

// DropStderr keeps stderr out of the result when a line handler reads it.
func (b *Builder) DropStderr() *Builder {
	b.dropStderr = true
	return b
}

// ExpectExit marks non-zero exit codes that are a normal answer rather than
// a failure (`systemctl is-active` → 3 for an inactive unit). The command
// still returns its *Error; only the log line drops to DEBUG.
func (b *Builder) ExpectExit(codes ...int) *Builder {
	b.expectExit = append(b.expectExit, codes...)
	return b
}

// InSlice runs the command in a transient scope in slice (systemd-run
// --scope), under the slice's limits instead of the caller's unit. The
// command keeps its process (systemd-run execs it), environment, stdio
// and exit code. Ignored with AsUser: systemd-run needs root.
func (b *Builder) InSlice(slice string) *Builder {
	b.slice = slice
	return b
}

// scopeArgs are systemd-run's arguments before the command.
func scopeArgs(slice string, memoryMax uint64) []string {
	args := []string{"--scope", "--quiet", "--collect"}
	if slice != "" {
		args = append(args, "--slice="+slice)
	} else if os.Geteuid() != 0 {
		args = append(args, "--user")
	}
	if memoryMax != 0 {
		args = append(args, "--property=MemoryMax="+strconv.FormatUint(memoryMax, 10), "--property=MemorySwapMax=0")
	}
	return append(args, "--")
}

func (b *Builder) Output(mode OutputMode) *Builder {
	b.outputMode = mode
	return b
}

func credentialForUser(u *user.User) *syscall.Credential {
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	gidStrs, _ := u.GroupIds()
	gids := make([]uint32, len(gidStrs))
	for i, g := range gidStrs {
		v, _ := strconv.Atoi(g)
		gids[i] = uint32(v)
	}
	return &syscall.Credential{
		Uid:    uint32(uid),
		Gid:    uint32(gid),
		Groups: gids,
	}
}

func (b *Builder) Run() (Result, error) {
	start := time.Now()

	// Resolve absolute path. When impersonating, search the user's NixOS
	// profile paths so home-manager / nix-profile binaries are found.
	var absCmd string
	var err error
	var impUser *user.User
	if b.escalation == EscalateAsUser && b.user != "" {
		impUser, err = user.Lookup(b.user)
		if err != nil {
			return b.logAndError(Result{ExitCode: -1}, start,
				fmt.Errorf("lookup user %q: %w", b.user, err), b.ctx)
		}
		absCmd, err = resolveCommand(b.name, nixosUserPath(impUser.HomeDir, impUser.Username))
	} else {
		absCmd, err = exec.LookPath(b.name)
	}
	if err != nil {
		return b.logAndError(Result{ExitCode: -1}, start,
			fmt.Errorf("command %q not found in PATH: %w", b.name, err), b.ctx)
	}

	var cred *syscall.Credential
	if impUser != nil {
		cred = credentialForUser(impUser)
	}

	args := b.args
	if b.memoryMax != 0 && b.escalation != EscalateNone {
		return b.logAndError(Result{ExitCode: -1}, start, errors.New("cannot set MemoryMax with AsUser"), b.ctx)
	}
	if (b.slice != "" || b.memoryMax != 0) && b.escalation == EscalateNone {
		run, err := exec.LookPath("systemd-run")
		if err != nil {
			return b.logAndError(Result{ExitCode: -1}, start,
				fmt.Errorf("command %q not found in PATH: %w", "systemd-run", err), b.ctx)
		}
		args = append(append(scopeArgs(b.slice, b.memoryMax), absCmd), b.args...)
		absCmd = run
	}

	res := Result{
		Cmd:      absCmd,
		Args:     append([]string{absCmd}, args...),
		ExitCode: -1,
	}

	ctx := b.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	var cancel context.CancelFunc
	if b.timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, b.timeout)
		defer cancel()
	}

	cmd := exec.CommandContext(ctx, absCmd, args...)
	if b.cwd != "" {
		cmd.Dir = b.cwd
	}
	if cred != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	}
	if b.stdin != nil {
		cmd.Stdin = b.stdin
	}

	// Build clean environment for impersonated processes.
	if impUser != nil {
		env := []string{
			"PATH=" + nixosUserPath(impUser.HomeDir, impUser.Username),
			"HOME=" + impUser.HomeDir,
			"USER=" + impUser.Username,
			"LOGNAME=" + impUser.Username,
		}
		env = append(env, b.env...)
		cmd.Env = env
	} else if len(b.env) > 0 {
		cmd.Env = append(os.Environ(), b.env...)
	}

	// Pipes
	var stdoutPipe, stderrPipe io.ReadCloser
	var stdoutBuf, stderrBuf strings.Builder

	if b.lineHandler != nil || b.outputMode == OutputCombined {
		stdoutPipe, err = cmd.StdoutPipe()
		if err != nil {
			return b.logAndError(res, start, fmt.Errorf("stdout pipe: %w", err), ctx)
		}
		stderrPipe, err = cmd.StderrPipe()
		if err != nil {
			_ = stdoutPipe.Close()
			return b.logAndError(res, start, fmt.Errorf("stderr pipe: %w", err), ctx)
		}
	} else {
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf
	}

	if err := cmd.Start(); err != nil {
		return b.logAndError(res, start, fmt.Errorf("start process: %w", err), ctx)
	}

	if stdoutPipe != nil && stderrPipe != nil {
		var wg sync.WaitGroup
		var bufMu sync.Mutex
		wg.Add(2)

		go func() {
			defer wg.Done()
			scanner := bufio.NewScanner(stdoutPipe)
			scanner.Buffer(nil, maxLine)
			// A line past the limit ends the scan; the rest is read and
			// dropped so the command is not left blocked on a full pipe.
			defer io.Copy(io.Discard, stdoutPipe) //nolint:errcheck
			for scanner.Scan() {
				line := scanner.Text()
				if b.lineHandler != nil {
					b.lineHandler("stdout", line)
				}
				bufMu.Lock()
				stdoutBuf.WriteString(line + "\n")
				bufMu.Unlock()
			}
		}()

		go func() {
			defer wg.Done()
			scanner := bufio.NewScanner(stderrPipe)
			scanner.Buffer(nil, maxLine)
			defer io.Copy(io.Discard, stderrPipe) //nolint:errcheck
			for scanner.Scan() {
				line := scanner.Text()
				if b.lineHandler != nil {
					b.lineHandler("stderr", line)
				}
				if b.dropStderr {
					continue
				}
				if b.outputMode == OutputCombined {
					bufMu.Lock()
					stdoutBuf.WriteString(line + "\n")
					bufMu.Unlock()
				} else {
					stderrBuf.WriteString(line + "\n")
				}
			}
		}()

		wg.Wait()
	}

	err = cmd.Wait()
	res.Duration = time.Since(start)
	res.Stdout = stdoutBuf.String()
	res.Stderr = stderrBuf.String()

	if ctx.Err() != nil {
		res.Cancelled = true
	}

	switch b.outputMode {
	case OutputVerbose:
		res.Output = res.String()
	case OutputCombined:
		res.Output = res.Stdout
	default:
		res.Output = res.Stdout
	}

	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok {
				res.ExitCode = status.ExitStatus()
			} else {
				res.ExitCode = exitErr.ExitCode()
			}
		}
		return b.logAndError(res, start, err, ctx)
	}

	res.ExitCode = 0
	b.logResult(res, start, nil)
	return res, nil
}

func (b *Builder) logAndError(res Result, start time.Time, err error, ctx context.Context) (Result, error) {
	res.Duration = time.Since(start)
	if ctx != nil && ctx.Err() != nil {
		res.Cancelled = true
		// The caller gave up (an API client hung up), as opposed to a
		// deadline expiring, which still deserves a WARN/ERROR.
		b.callerCanceled = errors.Is(ctx.Err(), context.Canceled)
	}
	b.logResult(res, start, err)
	return res, &Error{Result: res, Err: err}
}

func (b *Builder) summary() string {
	base := b.name
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	full := base
	if len(b.args) > 0 {
		full = base + " " + strings.Join(b.args, " ")
	}
	const maxLen = 100
	if len(full) > maxLen {
		full = full[:maxLen-1] + "…"
	}
	return full
}

func (b *Builder) logResult(res Result, start time.Time, err error) {
	durMs := int(res.Duration.Milliseconds())
	logger := logging.CmdLogger()
	cmdSummary := b.summary()

	args := res.Args

	if err != nil {
		if b.callerCanceled {
			logger.Debug(
				fmt.Sprintf("%s → canceled by caller (%dms)", cmdSummary, durMs),
				"cmd", res.Cmd,
				"args", args,
				"duration_ms", durMs,
				"caller_module", b.callerModule,
				"error", err.Error(),
			)
		} else if res.ExitCode > 0 && slices.Contains(b.expectExit, res.ExitCode) {
			logger.Debug(
				fmt.Sprintf("%s → exit %d, expected (%dms)", cmdSummary, res.ExitCode, durMs),
				"cmd", res.Cmd,
				"args", args,
				"escalation", b.escalation.String(),
				"exit_code", res.ExitCode,
				"duration_ms", durMs,
				"caller_module", b.callerModule,
			)
		} else if res.ExitCode > 0 {
			logger.Warn(
				fmt.Sprintf("%s → exit %d (%dms)", cmdSummary, res.ExitCode, durMs),
				"cmd", res.Cmd,
				"args", args,
				"escalation", b.escalation.String(),
				"exit_code", res.ExitCode,
				"duration_ms", durMs,
				"cancelled", res.Cancelled,
				"caller_module", b.callerModule,
				"error", err.Error(),
			)
		} else {
			logger.Error(
				fmt.Sprintf("%s → exec failed: %v", cmdSummary, err),
				"cmd", res.Cmd,
				"args", args,
				"escalation", b.escalation.String(),
				"exit_code", res.ExitCode,
				"duration_ms", durMs,
				"cancelled", res.Cancelled,
				"caller_module", b.callerModule,
				"error", err.Error(),
			)
		}
	} else {
		level := slog.LevelDebug
		if res.Duration > slowCommand {
			level = slog.LevelInfo
		}
		logger.Log(context.Background(), level,
			fmt.Sprintf("%s → ok (%dms)", cmdSummary, durMs),
			"cmd", res.Cmd,
			"args", args,
			"escalation", b.escalation.String(),
			"exit_code", res.ExitCode,
			"duration_ms", durMs,
			"cancelled", res.Cancelled,
			"caller_module", b.callerModule,
		)
	}
}

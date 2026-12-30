// Package iets runs the Live Extension's Nix client. Only the classic
// commands can hand work to the OS Image's Nix.
package iets

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/logging"
)

const Name = "iets"
const nixName = "nix"

type Client struct {
	Runner cmdrunner.Runner
	Env    []string
}

type fallbackKey struct{}
type logKey struct{}

// WithFallback reports the command name only. Arguments may contain credentials.
func WithFallback(ctx context.Context, report func(string)) context.Context {
	return context.WithValue(ctx, fallbackKey{}, report)
}

// WithCommandLog lets the caller redact arguments before recording each command.
// The environment is never included.
func WithCommandLog(ctx context.Context, log func(string, []string)) context.Context {
	return context.WithValue(ctx, logKey{}, log)
}

func LogCommand(ctx context.Context, name string, args []string) {
	if log, ok := ctx.Value(logKey{}).(func(string, []string)); ok {
		log(name, args)
	}
}

var logger = logging.Logger("stacks")

type command string

const (
	lock     command = "flake lock"
	prefetch command = "flake prefetch"
	archive  command = "flake archive"
	build    command = "build"
	eval     command = "eval"
)

// classic keeps the invocation and the arguments Nix receives together.
// Only build has an iets-only setting. The daemon manages its own GC roots.
func (c Client) classic(ctx context.Context, op command, flags, targets []string, asUser string, onLine func(string, string)) (cmdrunner.Result, error) {
	args := append([]string{"--extra-experimental-features", "nix-command flakes"}, strings.Fields(string(op))...)
	args = append(args, flags...)
	var options []string
	if op == build {
		options = []string{"--iets-option", "build-gc-root", "false"}
	}
	cmd := cmdrunner.Cmd{Module: "stacks", Name: Name, Args: slices.Concat([]string{nixName}, args, options, targets),
		Env: slices.Concat(c.Env, []string{"IETS_FALLBACK_FORMAT=json"}), AsUser: asUser, DropStderr: onLine != nil}
	LogCommand(ctx, Name, cmd.Args)
	report, _ := ctx.Value(fallbackKey{}).(func(string))
	seen := false
	// Only the stderr reader calls consume while Run is active. Run joins
	// both readers before the buffered result and error are examined.
	consume := func(line string) bool {
		raw, ok := strings.CutPrefix(line, "@iets ")
		if !ok {
			return false
		}
		var event struct{ Event, Program, Reason string }
		if json.Unmarshal([]byte(raw), &event) != nil || event.Event != "fallback" || event.Program != nixName {
			return false
		}
		if !seen {
			seen = true
			name := nixName + " " + string(op)
			logger.Warn("iets fell back to Nix: "+name, "reason", event.Reason)
			if report != nil {
				report(name)
			}
			LogCommand(ctx, nixName, slices.Concat(args, targets))
			if onLine != nil {
				onLine("stderr", "iets: falling back to "+nixName+": "+event.Reason)
			}
		}
		return true
	}
	// Do not put large archive or evaluation results through a line scanner.
	if onLine != nil || report != nil && (op == lock || op == prefetch) {
		cmd.OnLine = func(stream, line string) {
			if stream == "stderr" && consume(line) {
				return
			}
			if onLine != nil {
				onLine(stream, line)
			}
		}
	}
	res, err := c.Runner.Run(ctx, cmd)
	strip := func(stderr string) string {
		if !strings.Contains(stderr, "@iets ") {
			return stderr
		}
		return strings.Join(slices.DeleteFunc(strings.Split(stderr, "\n"), consume), "\n")
	}
	res.Stderr = strip(res.Stderr)
	var ce *cmdrunner.Error
	if errors.As(err, &ce) {
		ce.Result.Stderr = strip(ce.Result.Stderr)
	}
	return res, err
}

func (c Client) native(ctx context.Context, args ...string) (cmdrunner.Result, error) {
	LogCommand(ctx, Name, args)
	return c.Runner.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: Name, Env: c.Env, Args: args})
}

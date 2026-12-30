package nixbuild

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sync"
	"syscall"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/iets"
)

const Timeout = 2 * time.Hour

type Scratch interface {
	BuildScratch() (dir, why string, release func())
}

// Build follows a single stack system build. View can run concurrently
// with Run. Callbacks run outside the progress lock.
type Build struct {
	Client   iets.Client
	Memory   Scratch
	Now      func() time.Time
	Log      *BuildLog
	Progress func(*StackBuildProgress)

	mu  sync.Mutex
	log nixLog
}

func (b *Build) View() *StackBuildProgress {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.log.view()
}

// Run lends scratch to the first attempt only. Both attempts share the
// caller's deadline. A canceled build never retries.
func (b *Build) Run(ctx context.Context, target string) (string, error) {
	var dir, why string
	var release func()
	if b.Memory != nil {
		dir, why, release = b.Memory.BuildScratch()
		release = sync.OnceFunc(release)
		defer release()
		if dir != "" {
			b.Log.Logf("build scratch in RAM (%s)", dir)
		} else if why != "" {
			b.Log.Logf("build scratch on disk: %s", why)
		}
	}
	path, retry, err := b.attempt(ctx, target, dir)
	if release != nil {
		release()
	}
	if dir != "" && retry && ctx.Err() == nil {
		b.Log.Logf("the build failed in RAM (%v); building again on disk", err)
		path, _, err = b.attempt(ctx, target, "")
	}
	return path, err
}

// noSpaceRE matches ENOSPC as a builder or nix prints it; killedRE nix's
// word for a builder the kernel or systemd-oomd killed. When systemd-oomd
// kills nix-daemon.service whole, nix says only that the daemon went away,
// and iets that its connection to the daemon failed.
var (
	noSpaceRE = regexp.MustCompile(`(?i)no space left on device`)
	killedRE  = regexp.MustCompile(`signal 9\b|\(Killed\)|daemon disconnected unexpectedly|daemon connection:`)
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

func (b *Build) attempt(ctx context.Context, target, dir string) (string, bool, error) {
	b.mu.Lock()
	b.log = nixLog{}
	b.mu.Unlock()
	var noSpace bool
	onLine := func(stream, line string) {
		ev, ok := parseNixEvent(line)
		b.mu.Lock()
		noSpace = noSpace || noSpaceRE.MatchString(line)
		if !ok || stream == "stdout" {
			b.mu.Unlock()
			b.Log.Line(line)
			return
		}
		prevBuilt, prevTotal := b.log.buildCounts()
		lines := b.log.apply(ev, b.Now())
		built, total := b.log.buildCounts()
		var view *StackBuildProgress
		if b.Progress != nil && (built != prevBuilt || total != prevTotal) {
			view = b.log.view()
		}
		b.mu.Unlock()
		for _, l := range lines {
			b.Log.Line(l)
		}
		if view != nil {
			b.Progress(view)
		}
	}
	path, err := b.Client.Build(ctx, iets.Build{Target: target, BuildDir: dir, OnLine: onLine})
	if err == nil || errors.Is(err, iets.ErrBuildPath) {
		return path, false, err
	}
	// Both output streams have closed. The command error omits streamed stderr.
	why := b.log.errorText()
	retry := noSpace || noSpaceRE.MatchString(why) || killedRE.MatchString(why) || killed(err)
	var ce *cmdrunner.Error
	if errors.As(err, &ce) && ce.Result.ExitCode > 0 {
		if why == "" {
			why = fmt.Sprintf("nix build failed (exit %d)", ce.Result.ExitCode)
		}
		return "", retry, fmt.Errorf("building: %s", why)
	}
	return "", retry, fmt.Errorf("building: %w", err)
}

// BuildFiles streams the log of a draft or command-line build on disk.
func BuildFiles(ctx context.Context, client iets.Client, target string, lineOut func(string)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	// Without the structured log, iets holds a build's output until it ends
	// and prints a failed one with no error message.
	log := &nixLog{}
	onLine := func(stream, line string) {
		if lineOut == nil || stream == "stdout" {
			return
		}
		ev, ok := parseNixEvent(line)
		if !ok {
			lineOut(line)
			return
		}
		for _, l := range log.apply(ev, time.Now()) {
			lineOut(l)
		}
	}
	system, err := client.Build(ctx, iets.Build{Target: target, OnLine: onLine})
	if errors.Is(err, iets.ErrBuildPath) {
		return "", err
	}
	if err != nil {
		// nix's error is in the lines OnLine was given; the command's own
		// error repeats all of it.
		var ce *cmdrunner.Error
		if errors.As(err, &ce) && ce.Result.ExitCode > 0 {
			return "", fmt.Errorf("nix build failed (exit %d)", ce.Result.ExitCode)
		}
		return "", fmt.Errorf("nix build: %w", err)
	}
	return system, nil
}

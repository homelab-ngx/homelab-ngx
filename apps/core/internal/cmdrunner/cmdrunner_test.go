package cmdrunner

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEchoSuccess(t *testing.T) {
	t.Parallel()
	res, err := New("api", "echo", "hello").Run()
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if res.ExitCode != 0 {
		t.Errorf("expected exit code 0, got: %d", res.ExitCode)
	}
	trimmed := strings.TrimSpace(res.Stdout)
	if trimmed != "hello" {
		t.Errorf("expected stdout 'hello', got: %q", res.Stdout)
	}
	if res.Output != res.Stdout {
		t.Errorf("expected Output to match Stdout under OutputRaw, got %q", res.Output)
	}
}

func TestCommandFailed(t *testing.T) {
	t.Parallel()
	_, err := New("api", "false").Run()
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	var cmdErr *Error
	if !errors.As(err, &cmdErr) {
		t.Fatalf("expected error of type *cmdrunner.Error, got: %T", err)
	}

	if cmdErr.Result.ExitCode != 1 {
		t.Errorf("expected exit code 1, got: %d", cmdErr.Result.ExitCode)
	}
}

func TestWithLineHandler(t *testing.T) {
	t.Parallel()
	var lines []string
	res, err := New("api", "echo", "hello\nworld").
		WithLineHandler(func(stream, line string) {
			lines = append(lines, line)
		}).
		Run()

	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if len(lines) != 2 {
		t.Errorf("expected 2 lines, got: %v", lines)
	}

	if lines[0] != "hello" || lines[1] != "world" {
		t.Errorf("expected hello/world, got: %v", lines)
	}

	trimmedStdout := strings.TrimSpace(res.Stdout)
	if trimmedStdout != "hello\nworld" {
		t.Errorf("expected res.Stdout 'hello\\nworld', got %q", res.Stdout)
	}
}

func TestTimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	_, err := New("api", "sleep", "1").
		WithContext(ctx).
		Run()

	if err == nil {
		t.Fatal("expected error from timeout, got nil")
	}

	var cmdErr *Error
	if !errors.As(err, &cmdErr) {
		t.Fatalf("expected error to wrap *cmdrunner.Error, got %T", err)
	}

	if !cmdErr.Result.Cancelled {
		t.Errorf("expected Result.Cancelled to be true, got false")
	}
}

// TestRejectsInlineEscalation ensures New() panics when a caller tries to
// pass sudo/pkexec/doas/su/sh/bash as the command name instead of using the
// builder methods.
func TestRejectsInlineEscalation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cmd  string
	}{
		{"sudo bare", "sudo"},
		{"sudo absolute", "/run/wrappers/bin/sudo"},
		{"sudo /usr/bin", "/usr/bin/sudo"},
		{"pkexec bare", "pkexec"},
		{"pkexec absolute", "/run/wrappers/bin/pkexec"},
		{"doas", "doas"},
		{"su", "/usr/bin/su"},
		{"sh", "sh"},
		{"bash", "bash"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatalf("expected panic for %q, got none", tc.cmd)
				}
				msg, _ := r.(string)
				if !strings.Contains(msg, "AsUser") {
					t.Errorf("panic message should mention .AsUser(), got: %q", msg)
				}
			}()
			_ = New("api", tc.cmd, "-i", "-u", "alice", "echo", "hi")
		})
	}
}

// TestAllowsLegitimateCommands sanity-checks the forbidden list doesn't
// reject normal commands that happen to share substrings.
func TestAllowsLegitimateCommands(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{"git", "echo", "systemctl", "bcachefs", "sudoers-thing-not-real"} {
		// Should not panic.
		_ = New("api", cmd)
	}
}

func TestBuildAccumulatesFields(t *testing.T) {
	t.Parallel()
	b := New("api", "echo", "hello").
		AsUser("nobody").
		WithCwd("/tmp").
		WithEnv("FOO=bar", "BAZ=qux")

	if b.escalation != EscalateAsUser || b.user != "nobody" {
		t.Errorf("expected EscalateAsUser and user 'nobody', got: %v %q", b.escalation, b.user)
	}
	if b.cwd != "/tmp" {
		t.Errorf("expected cwd '/tmp', got %q", b.cwd)
	}
}

func TestCommandNotFound(t *testing.T) {
	t.Parallel()
	_, err := New("api", "nonexistent-command-zzz123").Run()
	if err == nil {
		t.Fatal("expected error for nonexistent command")
	}
	if !strings.Contains(err.Error(), "not found in PATH") {
		t.Errorf("error should mention PATH, got: %v", err)
	}
}

// captureLogs routes slog.Default to a JSON buffer at DEBUG for the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestExpectExitLogsAtDebug(t *testing.T) {
	cases := []struct {
		name   string
		expect []int
		level  string
	}{
		{"unexpected exit warns", nil, "WARN"},
		{"expected exit is debug", []int{1}, "DEBUG"},
		{"other expected code still warns", []int{3}, "WARN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureLogs(t)
			_, err := OS{}.Run(context.Background(), Cmd{Module: "api", Name: "false", ExpectExit: tc.expect})
			var cmdErr *Error
			if !errors.As(err, &cmdErr) || cmdErr.Result.ExitCode != 1 {
				t.Fatalf("want *Error with exit 1 regardless of ExpectExit, got %v", err)
			}
			if want := `"level":"` + tc.level + `"`; !strings.Contains(buf.String(), want) {
				t.Errorf("log line missing %s:\n%s", want, buf.String())
			}
		})
	}
}

func TestCallerCancelLogsAtDebugButDeadlineDoesNot(t *testing.T) {
	t.Run("canceled", func(t *testing.T) {
		buf := captureLogs(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := (OS{}).Run(ctx, Cmd{Module: "api", Name: "sleep", Args: []string{"5"}}); err == nil {
			t.Fatal("want an error from a canceled command")
		}
		if out := buf.String(); strings.Contains(out, `"level":"ERROR"`) || strings.Contains(out, `"level":"WARN"`) {
			t.Errorf("caller cancel logged above DEBUG:\n%s", out)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		buf := captureLogs(t)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if _, err := (OS{}).Run(ctx, Cmd{Module: "api", Name: "sleep", Args: []string{"5"}}); err == nil {
			t.Fatal("want an error from a timed-out command")
		}
		if out := buf.String(); !strings.Contains(out, `"level":"ERROR"`) && !strings.Contains(out, `"level":"WARN"`) {
			t.Errorf("a timeout must still log as a failure:\n%s", out)
		}
	})
}

func TestSuccessLogLevelDependsOnDuration(t *testing.T) {
	cases := []struct {
		name  string
		took  time.Duration
		level string
	}{
		{"fast success is debug", 0, "DEBUG"},
		{"slow success stays info", slowCommand + 100*time.Millisecond, "INFO"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureLogs(t)
			// The level depends only on the measured duration; no process
			// needs to run that long.
			New("api", "sleep").logResult(Result{Cmd: "sleep", Duration: tc.took}, time.Now(), nil)
			if want := `"level":"` + tc.level + `"`; !strings.Contains(buf.String(), want) {
				t.Errorf("log line missing %s:\n%s", want, buf.String())
			}
		})
	}
}

// A line handler is given stderr a line at a time; DropStderr keeps it out
// of the result, and a line longer than a scanner's default is still read.
func TestDropStderrStillFeedsLineHandler(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var stderr []string
	res, err := New("api", "awk", `BEGIN { s = sprintf("%200000s", ""); print s > "/dev/stderr"; print "last" > "/dev/stderr"; print "out" }`).
		WithLineHandler(func(stream, line string) {
			if stream == "stderr" {
				mu.Lock()
				stderr = append(stderr, line)
				mu.Unlock()
			}
		}).
		DropStderr().
		Run()
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if len(stderr) != 2 || len(stderr[0]) != 200000 || stderr[1] != "last" {
		t.Errorf("stderr lines = %d, want a 200000-byte line and \"last\"", len(stderr))
	}
	if res.Stderr != "" || strings.TrimSpace(res.Stdout) != "out" {
		t.Errorf("Stderr = %d bytes, Stdout = %q; want none and \"out\"", len(res.Stderr), res.Stdout)
	}
}

// TestInSliceRunsThroughSystemdRun: the command, resolved, follows
// systemd-run's scope arguments; its output and exit code come back.
func TestInSliceRunsThroughSystemdRun(t *testing.T) {
	dir := t.TempDir()
	// A stand-in for systemd-run that prints its arguments and exits as
	// the command would.
	script := "#!/bin/sh\necho \"$@\"\nexit 3\n"
	if err := os.WriteFile(filepath.Join(dir, "systemd-run"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	echo, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("no echo:", err)
	}
	res, err := OS{}.Run(context.Background(), Cmd{Module: "stacks", Name: "echo", Args: []string{"a", "b"}, Slice: "x.slice"})
	if res.ExitCode != 3 || err == nil {
		t.Errorf("exit %d, %v", res.ExitCode, err)
	}
	want := "--scope --quiet --collect --slice=x.slice -- " + echo + " a b"
	if got := strings.TrimSpace(res.Stdout); got != want {
		t.Errorf("systemd-run got %q, want %q", got, want)
	}
	if res.Cmd != filepath.Join(dir, "systemd-run") {
		t.Errorf("Cmd = %s", res.Cmd)
	}
	for _, slice := range []string{"", "x.slice"} {
		res, err := OS{}.Run(t.Context(), Cmd{Module: "drafts", Name: "echo", Args: []string{"a"}, Slice: slice, MemoryMax: 256 << 20})
		if res.ExitCode != 3 || err == nil {
			t.Errorf("exit %d, %v", res.ExitCode, err)
		}
		want := "--scope --quiet --collect"
		if slice != "" {
			want += " --slice=" + slice
		} else if os.Geteuid() != 0 {
			want += " --user"
		}
		want += " --property=MemoryMax=268435456 --property=MemorySwapMax=0 -- " + echo + " a"
		if got := strings.TrimSpace(res.Stdout); got != want {
			t.Errorf("systemd-run got %q, want %q", got, want)
		}
	}
}

func TestOutputCombinedConcurrentStreams(t *testing.T) {
	t.Parallel()
	res, err := New("api", "awk", `BEGIN { for (i = 0; i < 200; i++) { print "out-" i; print "err-" i > "/dev/stderr" } }`).
		Output(OutputCombined).
		Run()
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if res.Stderr != "" {
		t.Errorf("expected empty Stderr under OutputCombined, got %d bytes", len(res.Stderr))
	}
	if res.Output != res.Stdout {
		t.Errorf("expected Output to match Stdout under OutputCombined")
	}
	lines := strings.Split(strings.TrimSpace(res.Output), "\n")
	if len(lines) != 400 {
		t.Errorf("expected 400 combined lines, got %d", len(lines))
	}
}

func TestResolveCommand(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	dir3 := t.TempDir()

	// dir1 has a directory named "tool", dir2 has a non-executable file named
	// "tool", and dir3 has the actual executable.
	if err := os.Mkdir(filepath.Join(dir1, "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "tool"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir3, "tool")
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	customPath := strings.Join([]string{dir1, dir2, dir3}, string(os.PathListSeparator))

	got, err := resolveCommand("tool", customPath)
	if err != nil {
		t.Fatalf("resolveCommand(tool) failed: %v", err)
	}
	if got != want {
		t.Errorf("resolveCommand(tool) = %q, want %q", got, want)
	}

	// Direct path with slash.
	got, err = resolveCommand(want, "")
	if err != nil || got != want {
		t.Errorf("resolveCommand(%q) = %q, %v; want %q, nil", want, got, err, want)
	}
	if _, err := resolveCommand(filepath.Join(dir1, "tool"), ""); err == nil {
		t.Errorf("expected error for directory path")
	}
	if _, err := resolveCommand(filepath.Join(dir2, "tool"), ""); err == nil {
		t.Errorf("expected error for non-executable path")
	}

	// Missing command returns exec.ErrNotFound.
	if _, err := resolveCommand("nonexistent-tool-zzz", customPath); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("expected exec.ErrNotFound, got %v", err)
	}

	// Must not mutate process-global PATH.
	origPath := os.Getenv("PATH")
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
				if p := os.Getenv("PATH"); p != origPath {
					t.Errorf("process PATH mutated to %q during resolveCommand", p)
					return
				}
			}
		}
	}()
	for range 200 {
		if _, err := resolveCommand("tool", customPath); err != nil {
			t.Fatalf("resolveCommand failed: %v", err)
		}
	}
	close(done)
	wg.Wait()
}

func TestAsUserLookupFailureInRun(t *testing.T) {
	t.Parallel()
	b := New("api", "echo", "hello")
	b.escalation = EscalateAsUser
	b.user = "nonexistent-user-zzz123"
	_, err := b.Run()
	if err == nil {
		t.Fatal("expected error for nonexistent impersonated user, got nil")
	}
	if !strings.Contains(err.Error(), "lookup user") {
		t.Errorf("expected user lookup error, got: %v", err)
	}
}

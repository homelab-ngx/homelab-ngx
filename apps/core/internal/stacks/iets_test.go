package stacks

import (
	"bytes"
	"context"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
)

// realClient runs iets where it is installed. Elsewhere it runs nix with the
// same arguments, as iets does for what it hands on; with neither, it skips.
func realClient(t *testing.T) cmdrunner.Runner {
	t.Helper()
	if _, err := exec.LookPath(iets); err == nil {
		t.Log("client: iets")
		return cmdrunner.OS{}
	}
	if _, err := exec.LookPath("nix"); err != nil {
		t.Skip("requires iets or Nix")
	}
	t.Log("client: nix, since iets is not on PATH")
	return nixForIets{}
}

type nixForIets struct{}

func (nixForIets) Run(ctx context.Context, c cmdrunner.Cmd) (cmdrunner.Result, error) {
	c.Name, c.Args = c.Args[0], slices.Clone(c.Args[1:])
	if i := slices.Index(c.Args, "--iets-option"); i >= 0 {
		c.Args = slices.Delete(c.Args, i, i+3)
	}
	return cmdrunner.OS{}.Run(ctx, c)
}

func TestIetsBuildKeepsNoRootOfItsOwn(t *testing.T) {
	t.Parallel()
	got := strings.Join(ietsBuild("path:/x#system", "--no-link").Args, " ")
	want := "nix --extra-experimental-features nix-command flakes build --no-link --iets-option build-gc-root false -- path:/x#system"
	if got != want {
		t.Errorf("build runs iets %s\nwant iets %s", got, want)
	}
}

func captureIetsLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	prev := slog.Default()
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestIetsErrorsLeaveOutTheFallbackLine(t *testing.T) {
	t.Parallel()
	f := cmdrunnertest.NewFake()
	f.On("iets", "nix").Fail("iets: falling back to nix: subcommand 'flake'\nerror: unable to download")
	_, err := runIets(context.Background(), f, ietsNix("flake", "prefetch"))
	if err == nil || strings.Contains(err.Error(), "falling back") || !strings.Contains(err.Error(), "error: unable to download") {
		t.Errorf("error = %v", err)
	}
}

func TestIetsFailureLogsTheFallback(t *testing.T) {
	buf := captureIetsLogs(t)
	f := cmdrunnertest.NewFake()
	f.On("iets", "nix").Fail("iets: falling back to nix: subcommand 'flake'\nerror: unable to download")
	_, err := runIets(context.Background(), f, ietsNix("flake", "prefetch"))
	if err == nil || !strings.Contains(err.Error(), "error: unable to download") {
		t.Fatalf("error = %v", err)
	}
	logged := buf.String()
	for _, want := range []string{`"level":"WARN"`, `iets fell back to Nix: nix flake prefetch`, `"reason":"subcommand 'flake'"`} {
		if !strings.Contains(logged, want) {
			t.Errorf("log does not contain %q: %s", want, logged)
		}
	}
}

func TestIetsSuccessLogsTheFallbackWithoutFailing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result cmdrunner.Result
	}{
		{"stderr", cmdrunner.Result{Stdout: `{"storePath":"/nix/store/x"}`,
			Stderr: "iets: falling back to nix: subcommand 'flake'\nwarning: something else\n"}},
		{"stdout", cmdrunner.Result{Stdout: "iets: falling back to nix: subcommand 'flake'\n{\"storePath\":\"/nix/store/x\"}\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureIetsLogs(t)
			f := cmdrunnertest.NewFake()
			f.On("iets", "nix").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
				return tc.result, nil
			})
			res, err := runIets(context.Background(), f, ietsNix("flake", "prefetch", "--json"))
			if err != nil {
				t.Fatalf("successful fallback became an error: %v", err)
			}
			if strings.Contains(res.Stderr, "falling back") || strings.Contains(res.Stdout, "falling back") {
				t.Errorf("result still has the fallback line: %+v", res)
			}
			if !strings.Contains(res.Stdout, `"storePath":"/nix/store/x"`) {
				t.Errorf("result stdout = %q", res.Stdout)
			}
			if tc.name == "stderr" && !strings.Contains(res.Stderr, "warning: something else") {
				t.Errorf("result stderr = %q", res.Stderr)
			}
			logged := buf.String()
			if !strings.Contains(logged, `"level":"WARN"`) || !strings.Contains(logged, `iets fell back to Nix: nix flake prefetch`) {
				t.Errorf("fallback not logged: %s", logged)
			}
			if strings.Count(logged, "iets fell back to Nix:") != 1 {
				t.Errorf("fallback logged more than once: %s", logged)
			}
		})
	}
}

// The base keeps the build inputs its derivation used, read from the store;
// without its derivation, the system alone.
func TestBaseKeepsItsBuildTools(t *testing.T) {
	t.Parallel()
	const system, drv, tool = "/nix/store/s-system", "/nix/store/d-system.drv", "/nix/store/t-gcc"
	for _, known := range []bool{true, false} {
		svc, _, h := newV7Runtime(t)
		h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "build").Reply(system + "\n")
		deriver := h.On("iets", "store", "query", "--deriver", system)
		want := []string{system}
		if known {
			deriver.Reply(drv + "\n")
			h.On("iets", "store", "query", "--requisites", "--include-outputs", drv).Reply(system + "\n" + drv + "\n" + tool + "\n")
			want = append(want, tool)
		} else {
			deriver.Fail("error: the store has no deriver for '" + system + "'")
		}
		keep, err := svc.nixBuildBase(context.Background(), fakeNixpkgs("nixos-unstable"))
		if err != nil || !slices.Equal(keep, want) {
			t.Errorf("deriver known %v: kept %v, %v; want %v", known, keep, err, want)
		}
	}
}

func TestOperationTracksNixFallbacksWhileBuilding(t *testing.T) {
	t.Parallel()
	svc, _, _ := newV7Runtime(t)
	svc.host.NixCPULimit = 4
	o := &operation{stack: "x", kind: opUpdate}
	svc.ops["x"] = o
	if v := svc.operationView(context.Background(), "x"); v.Nix != nil {
		t.Errorf("before the build: %+v", v.Nix)
	}
	ctx := svc.trackNix(context.Background(), o)
	initial := svc.operationView(context.Background(), "x").Nix
	if initial == nil || initial.Client != "iets" || initial.CPULimit != 4 || initial.Fallbacks == nil || len(initial.Fallbacks) != 0 {
		t.Fatalf("before a fallback: %+v", initial)
	}

	f := cmdrunnertest.NewFake()
	f.On("iets", "nix").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		if c.OnLine == nil {
			t.Fatal("missing live fallback handler")
		}
		if !c.DropStderr {
			const notice = "iets: falling back to nix: subcommand 'flake'"
			c.OnLine("stderr", notice)
			if got := svc.operationView(context.Background(), "x").Nix.Fallbacks; !slices.Equal(got, []string{"nix flake lock"}) {
				t.Errorf("while locking: %q", got)
			}
			return cmdrunner.Result{Stderr: notice + "\n"}, nil
		}
		// Builds drop stderr. Only the live client message counts.
		c.OnLine("stderr", `@nix {"action":"result","fields":["iets: falling back to nix: package output"]}`)
		if got := svc.operationView(context.Background(), "x").Nix.Fallbacks; !slices.Equal(got, []string{"nix flake lock"}) {
			t.Errorf("before the build message: %q", got)
		}
		c.OnLine("stderr", `@nix {"action":"msg","level":3,"msg":"iets: falling back to nix: unsupported feature"}`)
		if got := svc.operationView(context.Background(), "x").Nix.Fallbacks; !slices.Equal(got, []string{"nix flake lock", "nix build"}) {
			t.Errorf("during the build: %q", got)
		}
		return cmdrunner.Result{Stdout: "/nix/store/system\n"}, nil
	})
	for range 2 {
		if _, err := runIets(ctx, f, ietsNix("flake", "lock", "path:/x")); err != nil {
			t.Fatal(err)
		}
	}
	svc.r = f
	if _, err := svc.runBuild(ctx, o, "", "path:/x#system", ""); err != nil {
		t.Fatal(err)
	}
	if len(initial.Fallbacks) != 0 {
		t.Errorf("earlier view changed: %+v", initial)
	}
}

func TestIetsCommandsAreWrittenToTheCommandLog(t *testing.T) {
	t.Parallel()
	const run = "run: iets nix --extra-experimental-features 'nix-command flakes' "
	fellBack := "iets: falling back to nix: IETS_NIX_FALLBACK is always"
	c := ietsBuild("path:/x#system", "--no-link")
	c.Env = []string{"NIX_CONFIG=access-tokens = github.com=sesame"}
	handedOn := "run: nix --extra-experimental-features 'nix-command flakes' build --no-link -- path:/x#system"
	for name, tc := range map[string]struct {
		stream bool // the build's stderr goes to OnLine only
		stderr string
		want   []string
	}{
		"iets alone":                      {false, "", nil},
		"fallback in the result":          {false, fellBack + "\n", []string{handedOn}},
		"fallback line by line":           {true, fellBack, []string{handedOn, fellBack}},
		"fallback as a log event":         {true, nixLogPrefix + `{"action":"msg","level":0,"msg":"` + fellBack + `"}`, []string{handedOn, nixLogPrefix + `{"action":"msg","level":0,"msg":"` + fellBack + `"}`}},
		"only the start of a line counts": {true, "x> " + fellBack, []string{"x> " + fellBack}},
	} {
		var got []string
		c := c
		if tc.stream {
			c.OnLine = func(_, line string) { got = append(got, line) }
		}
		f := cmdrunnertest.NewFake()
		f.On("iets", "nix").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
			if len(got) != 1 {
				t.Errorf("%s: iets started before its command was logged: %q", name, got)
			}
			if tc.stream {
				c.OnLine("stderr", tc.stderr)
				return cmdrunner.Result{}, nil
			}
			return cmdrunner.Result{Stderr: tc.stderr}, nil
		})
		ctx := withCommandLog(context.Background(), func(l string) { got = append(got, l) })
		if _, err := runIets(ctx, f, c); err != nil {
			t.Fatal(err)
		}
		want := append([]string{run + "build --no-link --iets-option build-gc-root false -- path:/x#system"}, tc.want...)
		if !slices.Equal(got, want) {
			t.Errorf("%s: log\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

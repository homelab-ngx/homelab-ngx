package stacks

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/iets"
)

// realClient runs iets where it is installed. Elsewhere it runs nix with the
// same arguments, as iets does for what it hands on; with neither, it skips.
func realClient(t *testing.T) cmdrunner.Runner {
	t.Helper()
	if _, err := exec.LookPath(iets.Name); err == nil {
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

const fallbackNotice = `@iets {"event":"fallback","program":"nix","reason":"subcommand 'flake'"}`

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
		keep, err := svc.nixStore.BuildBase(context.Background(), fakeNixpkgs("nixos-unstable"))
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
			const notice = fallbackNotice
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
		c.OnLine("stderr", "iets: falling back to nix: package output")
		c.OnLine("stderr", `@iets {"event":"other","program":"nix"}`)
		if got := svc.operationView(context.Background(), "x").Nix.Fallbacks; len(got) != 1 {
			t.Errorf("spurious fallback: %q", got)
		}
		c.OnLine("stderr", fallbackNotice)
		if got := svc.operationView(context.Background(), "x").Nix.Fallbacks; !slices.Equal(got, []string{"nix flake lock", "nix build"}) {
			t.Errorf("during the build: %q", got)
		}
		return cmdrunner.Result{Stdout: "/nix/store/system\n"}, nil
	})
	for range 2 {
		if err := (iets.Client{Runner: f}).Lock(ctx, "/x"); err != nil {
			t.Fatal(err)
		}
	}
	svc.r = f
	if _, err := svc.buildLogged(ctx, o, "", "github:o/r", "#system"); err != nil {
		t.Fatal(err)
	}
	if len(initial.Fallbacks) != 0 {
		t.Errorf("earlier view changed: %+v", initial)
	}
}

func TestIetsCommandsAreWrittenToTheCommandLog(t *testing.T) {
	t.Parallel()
	const run = "run: iets nix --extra-experimental-features 'nix-command flakes' "
	const fellBack = "iets: falling back to nix: subcommand 'flake'"
	const flags = "build --no-link --print-out-paths "
	for name, tc := range map[string]struct {
		stream bool // the build's stderr goes to OnLine only
		stderr string
		want   []string
	}{
		"iets alone":             {false, "", nil},
		"fallback in the result": {false, fallbackNotice + "\n", []string{"run: nix --extra-experimental-features 'nix-command flakes' " + flags + "-- path:/x#system"}},
		"fallback line by line":  {true, fallbackNotice, []string{"run: nix --extra-experimental-features 'nix-command flakes' " + flags + "--print-build-logs --log-format internal-json -- path:/x#system", fellBack}},
		"package output":         {true, "x> " + fallbackNotice, []string{"x> " + fallbackNotice}},
		"text is not an event":   {true, fellBack, []string{fellBack}},
		"invalid JSON":           {true, "@iets {", []string{"@iets {"}},
	} {
		var got []string
		c := iets.Build{Target: "path:/x#system"}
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
				return cmdrunner.Result{Stdout: "/nix/store/x"}, nil
			}
			return cmdrunner.Result{Stdout: "/nix/store/x", Stderr: tc.stderr}, nil
		})
		ctx := withCommandLog(context.Background(), func(l string) { got = append(got, l) })
		if _, err := (iets.Client{Runner: f, Env: []string{"NIX_CONFIG=access-tokens = github.com=sesame"}}).Build(ctx, c); err != nil {
			t.Fatal(err)
		}
		extra := ""
		if tc.stream {
			extra = "--print-build-logs --log-format internal-json "
		}
		want := append([]string{run + flags + extra + "--iets-option build-gc-root false -- path:/x#system"}, tc.want...)
		if !slices.Equal(got, want) {
			t.Errorf("%s: log\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestIetsUnreadableNixpkgs(t *testing.T) {
	t.Parallel()
	rev := strings.Repeat("a", 40)
	for _, out := range []string{"{", `{"locked":{"lastModified":"today"}}`, `{}`} {
		f := cmdrunnertest.NewFake()
		f.On("iets", "nix").Reply(out)
		_, _, err := prefetchNixpkgs(t.Context(), f, rev)
		if err == nil || err.Error() != "reading nixpkgs aaaaaaaaaaaa: unreadable nix output" {
			t.Errorf("prefetch %q: %v", out, err)
		}
	}
}

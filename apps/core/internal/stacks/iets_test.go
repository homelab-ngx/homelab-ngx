package stacks

import (
	"context"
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

func TestIetsErrorsLeaveOutTheFallbackLine(t *testing.T) {
	t.Parallel()
	f := cmdrunnertest.NewFake()
	f.On("iets", "nix").Fail("iets: falling back to nix: subcommand 'flake'\nerror: unable to download")
	_, err := runIets(context.Background(), f, ietsNix("flake", "prefetch"))
	if err == nil || strings.Contains(err.Error(), "falling back") || !strings.Contains(err.Error(), "error: unable to download") {
		t.Errorf("error = %v", err)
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

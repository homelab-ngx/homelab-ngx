package stacks

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
)

func TestCommandLineRedactsSecrets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		arg  []string
		want string
	}{
		{[]string{"git+https://sesame@gitlab.com/o/r?rev=abc"}, "'git+https://[redacted]@gitlab.com/o/r?rev=abc'"},
		{[]string{"git+https://me:ses@me@gitlab.com/o/r"}, "'git+https://[redacted]@gitlab.com/o/r'"},
		{[]string{"HTTPS://sesame@gitlab.com/o/r"}, "'HTTPS://[redacted]@gitlab.com/o/r'"},
		{[]string{"git+ssh://me:sesame@host/o/r"}, "'git+ssh://[redacted]@host/o/r'"},
		{[]string{"https://host/r.tar.gz?access_token=sesame"}, "'https://host/r.tar.gz?access_token=[redacted]'"},
		{[]string{"https://host/r.tar.gz?rev=abc&sig=sesame"}, "'https://host/r.tar.gz?rev=abc&sig=[redacted]'"},
		{[]string{"--option", "access-tokens", "github.com=sesame"}, "--option access-tokens [redacted]"},
		{[]string{"--access-tokens=github.com=sesame gitlab.com=sesame"}, "'--access-tokens=[redacted]'"},
		{[]string{"--password", "sesame", "x"}, "--password [redacted] x"},
		{[]string{"--api-key=sesame"}, "'--api-key=[redacted]'"},
		{[]string{"ghp_0123456789abcdefghij"}, "[redacted]"},
	} {
		if got := commandLine("x", tc.arg); got != "x "+tc.want || strings.Contains(got, "sesame") {
			t.Errorf("%q is logged as %s\nwant x %s", tc.arg, got, tc.want)
		}
	}
}

func TestCommandLineKeepsWhatIsNotASecret(t *testing.T) {
	t.Parallel()
	for arg, want := range map[string]string{
		"git+ssh://git@github.com/o/r.git?ref=main&rev=abc": "'git+ssh://git@github.com/o/r.git?ref=main&rev=abc'",
		"path:/nix/store/abc-source?narHash=sha256-x/y+z=":  "'path:/nix/store/abc-source?narHash=sha256-x/y+z='",
		"path:/builds/secret-santa#system":                  "path:/builds/secret-santa#system",
		"github:o/token-server/abc?dir=stacks/auth":         "'github:o/token-server/abc?dir=stacks/auth'",
		"https://host/a@b":                                  "https://host/a@b",
		"":                                                  "''",
		"it's":                                              `'it'"'"'s'`,
		"a\nb'\x1b[31m":                                     `$'a\nb\'\x1b[31m'`,
	} {
		if got := commandLine("x", []string{arg}); got != "x "+want {
			t.Errorf("%q is logged as %s\nwant x %s", arg, got, want)
		}
	}
}

// An update's log has each Nix command in the order they ran, before its
// output, and none of the environment.
func TestUpdateLogShowsTheCommands(t *testing.T) {
	t.Parallel()
	svc, _, h := newV7Runtime(t)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("sesame"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.host.GitHubTokenFiles = []string{token}
	finished(t, svc, svc.Start)
	svc.resolveNixpkgs = func(context.Context, string) (string, error) { return strings.Repeat("b", 40), nil }
	if _, err := svc.CheckUpdates(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "build").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		c.OnLine("stderr", "output of the build")
		return ok("/nix/store/bbbbbbb2-system\n")
	})
	finished(t, svc, svc.Update)

	up, err := svc.UpdateAttempt(context.Background(), attempts(t, svc)[0].Id)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for l := range strings.Lines(up.Log) {
		l = strings.TrimSpace(l)
		if l == "output of the build" {
			got = append(got, l)
		} else if m := regexp.MustCompile(`^\d\d:\d\d:\d\d (run: .*)`).FindStringSubmatch(l); m != nil {
			got = append(got, m[1])
		}
	}
	nix := "run: iets nix --extra-experimental-features 'nix-command flakes' "
	dir, profile := filepath.Join(svc.host.BuildsDir, "immich"), svc.profile("immich")
	want := []string{
		nix + "flake lock path:" + dir,
		nix + "build --no-link --print-out-paths --print-build-logs --log-format internal-json --iets-option build-gc-root false -- path:" + dir + "#" + WrapperSystem,
		"output of the build",
		"run: nix-env --profile " + profile + " --set /nix/store/bbbbbbb2-system",
		"run: nix-env --profile " + profile + " --list-generations",
	}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Errorf("commands:\n%s\nwant first\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(up.Log, "run: iets diff --closure --json ") {
		t.Errorf("the package diff is not in the log:\n%s", up.Log)
	}
	if strings.Contains(up.Log, "sesame") || strings.Contains(up.Log, "NIX_CONFIG") {
		t.Errorf("the log has the environment:\n%s", up.Log)
	}
}

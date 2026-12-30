package iets_test

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/iets"
)

func TestIetsBuildKeepsNoRootOfItsOwn(t *testing.T) {
	t.Parallel()
	f := cmdrunnertest.NewFake()
	f.On("iets", "nix").Reply("/nix/store/system")
	_, err := (iets.Client{Runner: f}).Build(t.Context(), iets.Build{Target: "path:/x#system"})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(f.Calls()[0].Args, " ")
	want := "nix --extra-experimental-features nix-command flakes build --no-link --print-out-paths --iets-option build-gc-root false -- path:/x#system"
	if got != want {
		t.Errorf("build runs iets %s\nwant iets %s", got, want)
	}
}

const fallbackNotice = `@iets {"event":"fallback","program":"nix","reason":"subcommand 'flake'"}`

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
	f.On("iets", "nix").Fail(fallbackNotice + "\nerror: unable to download")
	_, err := (iets.Client{Runner: f}).Prefetch(t.Context(), iets.Fetch{Ref: "example"})
	if err == nil || strings.Contains(err.Error(), "@iets") || !strings.Contains(err.Error(), "error: unable to download") {
		t.Errorf("error = %v", err)
	}
}

func TestIetsFailureLogsTheFallback(t *testing.T) {
	buf := captureIetsLogs(t)
	f := cmdrunnertest.NewFake()
	f.On("iets", "nix").Fail(fallbackNotice + "\nerror: unable to download")
	_, err := (iets.Client{Runner: f}).Prefetch(t.Context(), iets.Fetch{Ref: "example"})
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
	buf := captureIetsLogs(t)
	f := cmdrunnertest.NewFake()
	f.On("iets", "nix").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		if !slices.Contains(c.Env, "IETS_FALLBACK_FORMAT=json") {
			t.Fatalf("missing fallback option")
		}
		return cmdrunner.Result{Stdout: `{"storePath":"/nix/store/x"}`, Stderr: fallbackNotice + "\nwarning: something else\n"}, nil
	})
	res, err := (iets.Client{Runner: f}).Prefetch(t.Context(), iets.Fetch{Ref: "example"})
	if err != nil || res.StorePath != "/nix/store/x" {
		t.Fatalf("result %+v, %v", res, err)
	}
	if strings.Count(buf.String(), "iets fell back to Nix: nix flake prefetch") != 1 {
		t.Errorf("fallback log: %s", buf)
	}
}

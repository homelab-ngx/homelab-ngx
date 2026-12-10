package nixbuild

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
)

func TestCPUQuota(t *testing.T) {
	for _, c := range []struct {
		cpus int
		want string
	}{
		{0, "100%"}, {1, "100%"}, {2, "100%"}, {3, "150%"}, {4, "200%"},
		{8, "400%"}, {12, "600%"}, {16, "800%"}, {64, "3200%"},
	} {
		if got := CPUQuota(c.cpus); got != c.want {
			t.Errorf("CPUQuota(%d) = %s, want %s", c.cpus, got, c.want)
		}
	}
}

func TestCapCPUSetsOnlyTheQuota(t *testing.T) {
	r := cmdrunnertest.NewFake()
	r.On("systemctl").Reply("")
	q, err := CapCPU(context.Background(), r, 8)
	if err != nil || q != "400%" {
		t.Fatalf("CapCPU = %q, %v", q, err)
	}
	calls := r.Calls()
	want := []string{"set-property", "--runtime", "nix-daemon.service", "CPUQuota=400%"}
	if len(calls) != 1 || !slices.Equal(calls[0].Args, want) {
		t.Errorf("calls: %v", calls)
	}
}

// TestRunnerKnowsTheModule: cmdrunner panics on a caller module it does
// not list.
func TestRunnerKnowsTheModule(t *testing.T) {
	cmdrunner.New(module, "true")
}

func TestUseDaemon(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "socket")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets here:", err)
	}
	defer l.Close()
	plain := filepath.Join(dir, "file")
	if err := os.WriteFile(plain, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	unset := func() { t.Setenv(remoteEnv, "") }

	unset()
	if got := UseDaemon(sock); got != "daemon" || os.Getenv(remoteEnv) != "daemon" {
		t.Errorf("with a socket: %q, NIX_REMOTE=%q", got, os.Getenv(remoteEnv))
	}

	for _, p := range []string{filepath.Join(dir, "missing"), plain} {
		unset()
		if got := UseDaemon(p); got != "" {
			t.Errorf("%s: %q", p, got)
		}
		if v := os.Getenv(remoteEnv); v != "" {
			t.Errorf("%s: NIX_REMOTE=%s", p, v)
		}
	}

	// What the environment already says is kept.
	t.Setenv(remoteEnv, "local")
	if got := UseDaemon(sock); got != "local" || os.Getenv(remoteEnv) != "local" {
		t.Errorf("kept: %q", got)
	}
}

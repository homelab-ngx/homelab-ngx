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

func TestCPULimitIsTheQuotaInCPUs(t *testing.T) {
	for cpus, want := range map[int]float64{0: 1, 1: 1, 2: 1, 3: 1.5, 4: 2, 8: 4, 64: 32} {
		if got := CPULimit(cpus); got != want {
			t.Errorf("CPULimit(%d) = %v, want %v", cpus, got, want)
		}
	}
}

func TestCapCPUSetsOnlyTheCPU(t *testing.T) {
	r := cmdrunnertest.NewFake()
	r.On("systemctl").Reply("")
	q, err := CapCPU(context.Background(), r, 8)
	if err != nil || q != "400%" {
		t.Fatalf("CapCPU = %q, %v", q, err)
	}
	want := [][]string{
		{"set-property", "--runtime", "nix.slice", "CPUQuota=400%", "CPUWeight=20"},
		{"set-property", "--runtime", "nix-daemon.service", "CPUQuota=400%", "CPUWeight=20"},
	}
	calls := r.Calls()
	if len(calls) != len(want) {
		t.Fatalf("calls: %v", calls)
	}
	for i, c := range calls {
		if !slices.Equal(c.Args, want[i]) {
			t.Errorf("call %d: %v, want %v", i, c.Args, want[i])
		}
	}
}

func TestCapCPUStopsAtAFailure(t *testing.T) {
	r := cmdrunnertest.NewFake()
	r.On("systemctl").Fail("Access denied")
	if _, err := CapCPU(context.Background(), r, 2); err == nil {
		t.Fatal("no error")
	}
	if n := len(r.Calls()); n != 1 {
		t.Errorf("%d calls after a failure", n)
	}
}

func TestInSliceMovesOnlyNixClients(t *testing.T) {
	f := cmdrunnertest.NewFake()
	f.On().Reply("")
	r := InSlice(f)
	ctx := context.Background()
	for _, c := range []cmdrunner.Cmd{
		{Module: "stacks", Name: "iets", Args: []string{"build"}},
		{Module: "stacks", Name: "nix", Args: []string{"build"}},
		{Module: "stacks", Name: "nix-store", Args: []string{"--query"}},
		{Module: "drafts", Name: "nix-instantiate"},
		{Module: "stacks", Name: "/run/current-system/sw/bin/nix-build"},
		{Module: "stacks", Name: "git", Args: []string{"fetch"}},
		{Module: "stacks", Name: "systemctl"},
		{Module: "stacks", Name: "nix", AsUser: "nobody"},
		{Module: "stacks", Name: "nix", Slice: "other.slice"},
	} {
		if _, err := r.Run(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, c := range f.Calls() {
		got = append(got, c.Slice)
	}
	want := []string{EvalSlice, EvalSlice, EvalSlice, EvalSlice, EvalSlice, "", "", "", "other.slice"}
	if !slices.Equal(got, want) {
		t.Errorf("slices %q, want %q", got, want)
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

func TestMoveDaemon(t *testing.T) {
	root := t.TempDir()
	cg := func(path, procs string) {
		t.Helper()
		dir := filepath.Join(root, path)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(procs), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cg("system.slice/nix-daemon.service", "100\n")
	cg("system.slice/busy.service", "100\n101\n")
	for _, c := range []struct {
		name, show string
		want       Moved
		stop       bool
	}{
		{"idle in system.slice", "Slice=nix.slice\nActiveState=active\nControlGroup=/system.slice/nix-daemon.service\n", Stopped, true},
		{"serving a client", "Slice=nix.slice\nActiveState=active\nControlGroup=/system.slice/busy.service\n", Busy, false},
		{"already in nix.slice", "Slice=nix.slice\nActiveState=active\nControlGroup=/nix.slice/nix-daemon.service\n", AlreadyIn, false},
		{"not running", "Slice=nix.slice\nActiveState=inactive\nControlGroup=\n", AlreadyIn, false},
		{"no drop-in", "Slice=system.slice\nActiveState=active\nControlGroup=/system.slice/nix-daemon.service\n", NoDropIn, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := cmdrunnertest.NewFake()
			r.On("systemctl", "show").Reply(c.show)
			r.On("systemctl", "stop").Reply("")
			got, err := MoveDaemon(context.Background(), r, root)
			if err != nil || got != c.want {
				t.Fatalf("MoveDaemon = %q, %v; want %q", got, err, c.want)
			}
			stops := r.CallsMatching("systemctl", "stop", "nix-daemon.service")
			if (len(stops) == 1) != c.stop {
				t.Errorf("stops: %v", stops)
			}
		})
	}
}

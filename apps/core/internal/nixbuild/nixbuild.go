// Package nixbuild keeps the host's Nix builds in nix-daemon.service, under
// its limits.
//
// Nix run as root uses the store directly unless told otherwise, and builds
// in the caller's own cgroup: a stack build started by the daemon ran in
// homelab-daemon.service, past nix-daemon.service's memory limits (set by
// the memory profile) and its CPU quota. UseDaemon has every nix command
// the daemon runs, and its children's, go through nix-daemon instead.
//
// The nix client's own work (evaluation, flake fetches, copies into the
// store) stays in the caller: InSlice moves it to EvalSlice, which has the
// same CPU quota as nix-daemon and, from the memory profile, its memory
// limits. Both weigh less than the stacks, so a stack wins the CPU from a
// build or an evaluation when they compete.
package nixbuild

import (
	"context"
	"os"
	"path/filepath"
	"strconv"

	"homelab-ngx.com/core/internal/cmdrunner"
)

const (
	// Unit is where Nix builds run.
	Unit = "nix-daemon.service"
	// EvalSlice is where the daemon's nix client commands run. No dash: a
	// dash would nest it in a parent slice, and CPUWeight only weighs a
	// unit against its siblings.
	EvalSlice = "nixeval.slice"
	// StacksSlice is where the stacks run.
	StacksSlice = "machine.slice"
	// Weight is nix-daemon's and EvalSlice's CPUWeight; StacksWeight is
	// the stacks'. The default is 100. nix-daemon.service is in
	// system.slice, a sibling of machine.slice: its own weight only puts
	// it behind the core units there, so machine.slice weighs more than
	// system.slice too.
	Weight       = "20"
	StacksWeight = "200"
	// Socket is nix-daemon's socket.
	Socket = "/nix/var/nix/daemon-socket/socket"
	// remoteEnv picks the store nix uses; "daemon" is nix-daemon's.
	remoteEnv = "NIX_REMOTE"
	module    = "nixbuild"
)

// UseDaemon sets NIX_REMOTE=daemon for this process and the commands it
// starts, when nix-daemon's socket is at socket and NIX_REMOTE is empty.
// It reports the store nix uses: "daemon", what NIX_REMOTE already said,
// or "" (the store itself) when there is no socket.
func UseDaemon(socket string) string {
	if v := os.Getenv(remoteEnv); v != "" {
		return v
	}
	if fi, err := os.Stat(socket); err != nil || fi.Mode().Type() != os.ModeSocket {
		return ""
	}
	if err := os.Setenv(remoteEnv, "daemon"); err != nil {
		return ""
	}
	return "daemon"
}

// CPUQuota is nix-daemon.service's CPUQuota: half the host's logical CPUs,
// and at least one whole CPU, so a one- or two-CPU host still builds at
// the speed of one.
func CPUQuota(cpus int) string {
	return strconv.Itoa(max(100, cpus*50)) + "%"
}

// CapCPU sets the CPU properties of nix-daemon.service and EvalSlice
// (CPUQuota for cpus logical CPUs, and Weight) and machine.slice's
// StacksWeight, as runtime properties: they are gone after a reboot, and
// set again at the daemon's start. It leaves the units' other properties
// as they are. A one- or two-CPU host gets the 100% floor as its quota,
// which caps nothing there; the weights are what let the stacks win.
func CapCPU(ctx context.Context, r cmdrunner.Runner, cpus int) (string, error) {
	q := CPUQuota(cpus)
	for _, args := range [][]string{
		{Unit, "CPUQuota=" + q, "CPUWeight=" + Weight},
		{EvalSlice, "CPUQuota=" + q, "CPUWeight=" + Weight},
		{StacksSlice, "CPUWeight=" + StacksWeight},
	} {
		if _, err := r.Run(ctx, cmdrunner.Cmd{Module: module, Name: "systemctl",
			Args: append([]string{"set-property", "--runtime"}, args...)}); err != nil {
			return q, err
		}
	}
	return q, nil
}

// clientCommands are the nix commands whose client work InSlice moves.
var clientCommands = map[string]bool{
	"nix": true, "nix-build": true, "nix-instantiate": true, "nix-store": true,
}

// InSlice returns a Runner that runs every nix client command in a
// transient scope in EvalSlice, and every other command as r does. The
// builds those commands ask for still run in nix-daemon.service
// (UseDaemon). Use it only once CapCPU has set EvalSlice's limits.
func InSlice(r cmdrunner.Runner) cmdrunner.Runner { return sliced{r} }

type sliced struct{ r cmdrunner.Runner }

func (s sliced) Run(ctx context.Context, c cmdrunner.Cmd) (cmdrunner.Result, error) {
	if clientCommands[filepath.Base(c.Name)] && c.AsUser == "" && c.Slice == "" {
		c.Slice = EvalSlice
	}
	return s.r.Run(ctx, c)
}

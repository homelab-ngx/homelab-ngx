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
// store) stays in the caller: InSlice moves it to EvalSlice. Both
// nix-daemon.service (by the core extension's drop-in) and EvalSlice are
// in Slice, a top-level slice that holds half the CPUs between them and
// weighs less than the stacks' machine.slice and the core units'
// system.slice, so a stack wins the CPU from Nix when they compete. The
// memory profile gives each of the two its own memory limits.
package nixbuild

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/cmdrunner"
)

const (
	// Unit is where Nix builds run.
	Unit = "nix-daemon.service"
	// Slice holds all Nix work. Top-level, a sibling of machine.slice and
	// system.slice: CPUWeight only weighs a unit against its siblings.
	Slice = "nix.slice"
	// EvalSlice is where the daemon's nix client commands run; the dash
	// puts it in Slice.
	EvalSlice = "nix-eval.slice"
	// Weight is Slice's CPUWeight, against the default 100 of the others.
	Weight = "20"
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
	return strconv.Itoa(quotaPercent(cpus)) + "%"
}

// CPULimit is CPUQuota as a number of logical CPUs: 4 on a host with 8, and
// 1.5 on a host with 3.
func CPULimit(cpus int) float64 {
	return float64(quotaPercent(cpus)) / 100
}

func quotaPercent(cpus int) int { return max(100, cpus*50) }

// CapCPU sets Slice's CPUQuota for cpus logical CPUs and its Weight, as
// runtime properties: they are gone after a reboot, and set again at the
// daemon's start. nix-daemon.service gets the same, for as long as it still
// runs in system.slice (started before the core extension's drop-in was
// loaded). It leaves the units' other properties as they are. A one- or
// two-CPU host gets the 100% floor as its quota, which caps nothing there;
// the weight is what lets the stacks win.
func CapCPU(ctx context.Context, r cmdrunner.Runner, cpus int) (string, error) {
	q := CPUQuota(cpus)
	for _, args := range [][]string{
		{Slice, "CPUQuota=" + q, "CPUWeight=" + Weight},
		{Unit, "CPUQuota=" + q, "CPUWeight=" + Weight},
	} {
		if _, err := r.Run(ctx, cmdrunner.Cmd{Module: module, Name: "systemctl",
			Args: append([]string{"set-property", "--runtime"}, args...)}); err != nil {
			return q, err
		}
	}
	return q, nil
}

// Moved says where nix-daemon.service runs after MoveDaemon.
type Moved string

const (
	AlreadyIn Moved = "in_slice"   // already in Slice, or not running
	Stopped   Moved = "stopped"    // stopped idle; its socket starts it in Slice
	Busy      Moved = "busy"       // serving a client: left where it is
	NoDropIn  Moved = "no_drop_in" // the unit's Slice is not Slice
)

// CgroupRoot is where the cgroup tree is mounted.
const CgroupRoot = "/sys/fs/cgroup"

// MoveDaemon puts a running nix-daemon.service into Slice. Its Slice
// comes from the core extension's drop-in, which only applies when the
// unit starts: a nix-daemon started before the extension was merged (a
// core update without a reboot) keeps running in system.slice. When it
// serves no client (one process in its cgroup, the listener; it has
// several threads, so not TasksCurrent) it is stopped, and its socket
// starts it again, in Slice, at the next connection. A busy one is left
// alone until the next daemon start.
func MoveDaemon(ctx context.Context, r cmdrunner.Runner, cgroupRoot string) (Moved, error) {
	res, err := r.Run(ctx, cmdrunner.Cmd{Module: module, Name: "systemctl",
		Args: []string{"show", Unit, "--property=Slice,ActiveState,ControlGroup"}})
	if err != nil {
		return "", err
	}
	p := map[string]string{}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			p[k] = v
		}
	}
	switch {
	case p["Slice"] != Slice:
		return NoDropIn, nil
	case p["ActiveState"] != "active" || strings.HasPrefix(p["ControlGroup"], "/"+Slice+"/"):
		return AlreadyIn, nil
	}
	procs, err := os.ReadFile(filepath.Join(cgroupRoot, p["ControlGroup"], "cgroup.procs"))
	if err != nil {
		return "", err
	}
	if len(strings.Fields(string(procs))) != 1 {
		return Busy, nil
	}
	if _, err := r.Run(ctx, cmdrunner.Cmd{Module: module, Name: "systemctl",
		Args: []string{"stop", Unit}}); err != nil {
		return "", err
	}
	return Stopped, nil
}

// clientCommands are the nix commands whose client work InSlice moves.
var clientCommands = map[string]bool{
	"iets": true, "nix": true, "nix-build": true, "nix-instantiate": true, "nix-store": true,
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

// Package nixbuild keeps the host's Nix builds in nix-daemon.service, under
// its limits.
//
// Nix run as root uses the store directly unless told otherwise, and builds
// in the caller's own cgroup: a stack build started by the daemon ran in
// homelab-daemon.service, past nix-daemon.service's memory limits (set by
// the memory profile) and its CPU quota. UseDaemon has every nix command
// the daemon runs, and its children's, go through nix-daemon instead.
package nixbuild

import (
	"context"
	"os"
	"strconv"

	"homelab-ngx.com/core/internal/cmdrunner"
)

const (
	// Unit is where Nix builds run.
	Unit = "nix-daemon.service"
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

// CapCPU sets nix-daemon.service's CPUQuota for cpus logical CPUs, as a
// runtime property: it is gone after a reboot, and set again at the
// daemon's start. It leaves the unit's other properties as they are.
func CapCPU(ctx context.Context, r cmdrunner.Runner, cpus int) (string, error) {
	q := CPUQuota(cpus)
	_, err := r.Run(ctx, cmdrunner.Cmd{Module: module, Name: "systemctl",
		Args: []string{"set-property", "--runtime", Unit, "CPUQuota=" + q}})
	return q, err
}

package stacks

import (
	"context"
	"errors"
	"slices"
	"strings"

	"homelab-ngx.com/core/internal/cmdrunner"
)

// iets is the Nix client that fetches, evaluates, builds and queries the
// store here, never nix itself. Under `iets nix` it takes nix's own arguments
// and hands what it does not do itself to the host's nix, with one line on
// stderr that starts with ietsFallback. The store, the builds and nix-daemon
// stay Nix's, and so do profiles (nix-env) and garbage collection
// (nix-collect-garbage), which iets has no command for.
const (
	iets         = "iets"
	ietsFallback = "iets: falling back to "
)

// ietsNix is `iets nix` with args, a nix subcommand and its arguments.
//
// Fetches go through it, not `iets flake prefetch`: that keeps the source in
// iets's own cache and prints a store path that does not exist.
func ietsNix(args ...string) cmdrunner.Cmd {
	return cmdrunner.Cmd{Module: "stacks", Name: iets,
		Args: append([]string{"nix", "--extra-experimental-features", "nix-command flakes"}, args...)}
}

// ietsBuild is `iets nix build` of target with flags. iets would keep a
// garbage collector root of its own for each build without a link, and the
// store cleanup would never free a removed stack; the daemon has its own
// roots.
func ietsBuild(target string, flags ...string) cmdrunner.Cmd {
	return ietsNix(slices.Concat([]string{"build"}, flags,
		[]string{"--iets-option", "build-gc-root", "false", "--", target})...)
}

// runIets runs c. An error it returns leaves out the line that says iets ran
// nix, which is no part of what went wrong.
func runIets(ctx context.Context, r cmdrunner.Runner, c cmdrunner.Cmd) (cmdrunner.Result, error) {
	res, err := r.Run(ctx, c)
	var ce *cmdrunner.Error
	if errors.As(err, &ce) {
		lines := strings.Split(ce.Result.Stderr, "\n")
		ce.Result.Stderr = strings.Join(slices.DeleteFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, ietsFallback)
		}), "\n")
	}
	return res, err
}

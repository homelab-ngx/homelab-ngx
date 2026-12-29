package stacks

import (
	"context"
	"errors"
	"slices"
	"strings"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/logging"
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
	// ietsNixName is the word nix in a fallback note, not a command to run.
	ietsNixName = "nix"
)

// ietsLog records when iets hands a command to the host's Nix. It is a
// warning, not an error: the command still runs.
var ietsLog = logging.Logger("stacks")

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

// runIets runs c. The line that says iets ran nix is not part of what went
// wrong, so it is left out of the result and the error; it is logged once per
// call instead, so the operator can see that the host's Nix ran.
func runIets(ctx context.Context, r cmdrunner.Runner, c cmdrunner.Cmd) (cmdrunner.Result, error) {
	res, err := r.Run(ctx, c)
	var found []string
	seen := map[string]bool{}
	note := func(lines []string) {
		for _, l := range lines {
			if !seen[l] {
				seen[l] = true
				found = append(found, l)
			}
		}
	}
	var ce *cmdrunner.Error
	if errors.As(err, &ce) {
		var f []string
		ce.Result.Stderr, f = stripFallbackLines(ce.Result.Stderr)
		note(f)
		ce.Result.Stdout, f = stripFallbackLines(ce.Result.Stdout)
		note(f)
	}
	var f []string
	res.Stderr, f = stripFallbackLines(res.Stderr)
	note(f)
	res.Stdout, f = stripFallbackLines(res.Stdout)
	note(f)
	for _, l := range found {
		logFallback(c, l)
	}
	return res, err
}

// stripFallbackLines removes lines about iets falling back to Nix from s and
// returns what followed ietsFallback on each, without the "iets: falling back
// to " prefix: "nix: subcommand 'flake'".
func stripFallbackLines(s string) (string, []string) {
	if !strings.Contains(s, ietsFallback) {
		return s, nil
	}
	lines := strings.Split(s, "\n")
	var kept, found []string
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(l, ietsFallback); ok {
			found = append(found, rest)
			continue
		}
		kept = append(kept, l)
	}
	return strings.Join(kept, "\n"), found
}

// logFallback records that iets fell back to Nix for the command c. fallback
// is what follows ietsFallback, "nix: subcommand 'flake'".
func logFallback(c cmdrunner.Cmd, fallback string) {
	name, reason, _ := strings.Cut(fallback, ": ")
	if name == "" {
		name = ietsNixName
	}
	target := name
	if name == ietsNixName {
		target = ietsNixCommand(c)
	}
	ietsLog.Warn("iets fell back to Nix: "+target, "reason", reason)
}

// ietsNixCommand names the Nix command of c for a fallback note, such as
// "nix flake prefetch" or "nix build".
func ietsNixCommand(c cmdrunner.Cmd) string {
	if c.Name != iets || len(c.Args) == 0 {
		return c.Name
	}
	if c.Args[0] != ietsNixName {
		words := []string{iets}
		for _, a := range c.Args {
			if a == "--" || strings.HasPrefix(a, "-") || len(words) == 3 {
				break
			}
			words = append(words, a)
		}
		return strings.Join(words, " ")
	}
	words := []string{ietsNixName}
	for i := 1; i < len(c.Args); {
		a := c.Args[i]
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			i += 1 + ietsFlagArity(a)
			continue
		}
		words = append(words, a)
		// A nix command with a subcommand names both: flake prefetch, store
		// query, derivation show.
		if a == "flake" || a == "store" || a == "derivation" {
			for j := i + 1; j < len(c.Args); {
				next := c.Args[j]
				if next == "--" {
					break
				}
				if strings.HasPrefix(next, "-") {
					j += 1 + ietsFlagArity(next)
					continue
				}
				words = append(words, next)
				break
			}
		}
		break
	}
	return strings.Join(words, " ")
}

// ietsFlagArity is how many values a global `iets nix` flag takes, for giving
// a fallback command a readable name. Unknown flags are assumed to take none.
func ietsFlagArity(flag string) int {
	switch flag {
	case "--option", "--arg", "--argstr":
		return 2
	case "--extra-experimental-features", "-I", "--include", "--eval-store", "--log-format", "-j":
		return 1
	}
	return 0
}

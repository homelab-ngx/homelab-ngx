package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v2"

	"homelab-ngx.com/core/internal/stacks"
)

func printStackList(c *cli.Context, in *[]stacks.Stack) error {
	list := []stacks.Stack{}
	if in != nil {
		list = *in
	}
	if jsonFlag(c) {
		return printJSON(list)
	}
	if len(list) == 0 {
		fmt.Println("No stacks installed.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "STACK\tSTATE\tRUNS\tAPPROVED\tFETCHED\tWAITING\tSOURCE")
	for _, s := range list {
		approved := "-"
		if s.Approved != nil {
			approved = shortRev(s.Approved.Rev)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Name, stackState(s), stackRuns(s), approved, shortRev(s.Fetched.Rev), stackWaiting(s), s.Source)
	}
	return w.Flush()
}

// `homelab stacks` — service stacks: which are installed, the commit each
// is pinned to, the grants the operator approved, and running them.

func stacksCmd() *cli.Command {
	return &cli.Command{
		Name:  "stacks",
		Usage: "Install service stacks from their repos, approve what they ask of the host and run them",
		Subcommands: []*cli.Command{
			{
				Name:  "list",
				Usage: "List installed stacks with their approved and fetched commits",
				Action: func(c *cli.Context) error {
					l, err := call[[]stacks.Stack](c.Context, http.MethodGet, "/stacks", nil)
					if err != nil {
						return err
					}
					return printStackList(c, l)
				},
			},
			{
				Name:  "check",
				Usage: "Read every stack's repo for new commits now (the daemon also does it every 6 hours)",
				Action: func(c *cli.Context) error {
					l, err := call[[]stacks.Stack](c.Context, http.MethodPost, "/stacks-check", nil)
					if err != nil {
						return err
					}
					return printStackList(c, l)
				},
			},
			{
				Name:  "lock",
				Usage: "Print the lock of the installed stacks (the daemon keeps it in the stacks' state directory)",
				Action: func(c *cli.Context) error {
					l, err := call[stacks.StackLock](c.Context, http.MethodGet, "/stacks-lock", nil)
					if err != nil {
						return err
					}
					return printJSON(l)
				},
			},
			{
				Name:      "restore",
				Usage:     "Reinstall the stacks a lock lists that are not installed, and start them one at a time",
				ArgsUsage: "[lock file]  (default: the daemon's stacks.lock.json)",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "age-key-file", Usage: "Previous host's age key file (keys.txt) to re-seal stack variables"},
					&cli.BoolFlag{Name: "age-key-stdin", Usage: "Read the previous host's age key from stdin"},
					&cli.StringSliceFlag{Name: "start", Usage: "restored stack to start; repeatable (default: every restored stack)"},
					&cli.BoolFlag{Name: "no-start", Usage: "Start none of the restored stacks"},
				},
				Action: func(c *cli.Context) error {
					args, ageKey, err := readAgeKeyFlag(c, false)
					if err != nil {
						return err
					}
					if len(args) > 1 {
						return fmt.Errorf("usage: homelab stacks restore [lock file]")
					}
					req := stacks.StackRestore{UseHostLock: true, AgeKey: ageKey}
					if len(args) == 1 {
						path := args[0]
						data, err := os.ReadFile(path)
						if err != nil {
							return err
						}
						var l stacks.StackLock
						if err := json.Unmarshal(data, &l); err != nil {
							return fmt.Errorf("%s: %w", path, err)
						}
						req = stacks.StackRestore{Version: l.Version, Stacks: l.Stacks, AgeKey: ageKey}
					}
					switch {
					case c.Bool("no-start") && c.IsSet("start"):
						return fmt.Errorf("--start and --no-start cannot be used together")
					case c.Bool("no-start"):
						req.Start = []string{}
					case c.IsSet("start"):
						req.Start = c.StringSlice("start")
					}
					r, err := call[stacks.StackRestoreResult](c.Context, http.MethodPost, "/stacks-lock/restore", req)
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(r)
					}
					for _, n := range r.Restored {
						fmt.Printf("✔ %s restored\n", n)
					}
					for _, n := range r.Resealed {
						fmt.Printf("✔ %s variables re-sealed\n", n)
					}
					if len(r.Starting) > 0 {
						fmt.Printf("starting one at a time: %s\n", strings.Join(r.Starting, ", "))
					}
					if len(r.DroppedLinks) > 0 {
						clients := make([]string, 0, len(r.DroppedLinks))
						for n := range r.DroppedLinks {
							clients = append(clients, n)
						}
						sort.Strings(clients)
						for _, n := range clients {
							fmt.Printf("! %s: dropped links to missing stacks: %s\n", n, strings.Join(r.DroppedLinks[n], ", "))
						}
					}
					for n, why := range r.Skipped {
						fmt.Printf("✗ %s: %s\n", n, why)
					}
					return nil
				},
			},
			{
				Name:      "show",
				Usage:     "Show one stack: its commits and what its manifest asks for",
				ArgsUsage: "<name>",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab stacks show <name>"); err != nil {
						return err
					}
					s, err := getStack(c, c.Args().First())
					if err != nil {
						return err
					}
					return printStack(c, s)
				},
			},
			{
				Name:      "add",
				Usage:     "Install a stack from its repo; nothing is approved, built or started",
				ArgsUsage: "[--name <name>] <source>  (github:owner/repo[/branch], git+ssh://…, git+https://…)",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "name", Usage: "install under this name instead of the one the stack's manifest suggests; fixed once installed"},
				},
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab stacks add [--name <name>] <source>"); err != nil {
						return err
					}
					s, err := call[stacks.Stack](c.Context, http.MethodPost, "/stacks",
						stacks.StackAdd{Source: c.Args().First(), Name: c.String("name")})
					if err != nil {
						return err
					}
					return printStack(c, *s)
				},
			},
			stacksBuildCommand(),
			stacksFmtCommand(),
			{
				Name:      "nixpkgs",
				Usage:     "Choose the nixpkgs a stack is built with (nixos-unstable, nixos-YY.MM, a commit, or recommended); the next update applies it",
				ArgsUsage: "[--allow-downgrade] <name> <channel|commit|recommended>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "allow-downgrade", Usage: "accept a nixpkgs older than the one the stack runs (it can break a stack whose data a newer version upgraded)"},
				},
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks nixpkgs [--allow-downgrade] <name> <channel|commit|recommended>"); err != nil {
						return err
					}
					spec := c.Args().Get(1)
					if spec == "recommended" {
						spec = ""
					}
					return patchStack(c, c.Args().First(), stacks.StackPatch{Nixpkgs: &spec, AllowDowngrade: c.Bool("allow-downgrade")})
				},
			},
			{
				Name:      "label",
				Usage:     "Set the name the dashboard shows for a stack; an empty label shows its name again",
				ArgsUsage: "<name> <label>",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks label <name> <label>"); err != nil {
						return err
					}
					label := c.Args().Get(1)
					return patchStack(c, c.Args().First(), stacks.StackPatch{Label: &label})
				},
			},
			{
				Name:      "source",
				Usage:     "Move a stack to another repo and fetch it there; what runs, its variables and its data stay",
				ArgsUsage: "<name> <source>  (github:owner/repo[/branch], git+ssh://…, git+https://…)",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks source <name> <source>"); err != nil {
						return err
					}
					source := c.Args().Get(1)
					return patchStack(c, c.Args().First(), stacks.StackPatch{Source: &source})
				},
			},
			{
				Name:      "fetch",
				Usage:     "Read the newest commit from the stack's repo; new grants wait for approval",
				ArgsUsage: "<name>",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab stacks fetch <name>"); err != nil {
						return err
					}
					s, err := call[stacks.Stack](c.Context, http.MethodPost, stackPath(c.Args().First(), "/fetch"), nil)
					if err != nil {
						return err
					}
					return printStack(c, *s)
				},
			},
			{
				Name:      "approve",
				Usage:     "Approve the fetched commit and its manifest grants, optionally disabling services or declining grants",
				ArgsUsage: "<name> <rev> [--disable <service>...] [--decline <grant-key>...] [--with-dependents]",
				Flags: []cli.Flag{
					&cli.StringSliceFlag{Name: "disable", Usage: "service (by main unit) to disable with this approval; repeatable (sets the disabled set; omit to keep current)"},
					&cli.StringSliceFlag{Name: "decline", Usage: "grant key to decline with this approval; repeatable (sets the declined set; omit to keep current)"},
					&cli.BoolFlag{Name: "with-dependents", Usage: "also disable any services that depend on a --disable service"},
				},
				Action: stackApproveAction,
			},
			{
				Name:      "remove",
				Usage:     "Remove a stopped stack, its approvals, and its built generations; its state directory stays",
				ArgsUsage: "<name>",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab stacks remove <name>"); err != nil {
						return err
					}
					name := c.Args().First()
					if err := send(c.Context, http.MethodDelete, stackPath(name, ""), nil); err != nil {
						return err
					}
					return emit(c, nil, fmt.Sprintf("✔ %s removed.", name))
				},
			},
			stackOpCmd("start", "Start a stack, building its approved commit first when nothing is built", nil),
			stackOpCmd("restart", "Stop and start a stack", nil),
			{
				Name:      "stop",
				Usage:     "Stop one or more stacks and remove their routes and network rules",
				ArgsUsage: "<name> [name...]",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "force", Usage: "cancel a start waiting for health and stop the stack"}},
				Action: func(c *cli.Context) error {
					args, flags := argsAndBools(c, "force")
					if len(args) < 1 {
						return fmt.Errorf("usage: homelab stacks stop <name> [name...] [--force]")
					}
					if len(args) > 1 {
						return runBulkStackOp(c, "stop", args)
					}
					var in any
					if flags["force"] {
						in = stacks.StackStop{Force: true}
					}
					return runStackOp(c, "stop", args[0], in)
				},
			},
			stackPreviousCopyCmd(),
			stackFreezeCmd("freeze", "Freeze a running stack: its processes stop where they are and keep their memory until it is thawed; a reboot loses it"),
			stackFreezeCmd("thaw", "Thaw a frozen stack: its processes carry on where they stopped"),
			{
				Name:      "autostart",
				Usage:     "Set whether a stack starts after the host boots",
				ArgsUsage: "<name> on|off",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks autostart <name> on|off"); err != nil {
						return err
					}
					var on bool
					switch c.Args().Get(1) {
					case "on":
						on = true
					case "off":
					default:
						return fmt.Errorf("autostart is on or off, not %q", c.Args().Get(1))
					}
					return patchStack(c, c.Args().First(), stacks.StackPatch{Autostart: &on})
				},
			},
			{
				Name:      "quiet-updates",
				Usage:     "Set whether a stack's dependency-only updates are applied without asking, at night and at most weekly",
				ArgsUsage: "<name> on|off|default",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks quiet-updates <name> on|off|default"); err != nil {
						return err
					}
					v := stacks.StackQuietUpdates(c.Args().Get(1))
					switch v {
					case stacks.QuietOn, stacks.QuietOff, stacks.QuietDefault:
					default:
						return fmt.Errorf("quiet-updates is on, off or default, not %q", v)
					}
					return patchStack(c, c.Args().First(), stacks.StackPatch{QuietUpdates: &v})
				},
			},
			stackSettingsCmd(),
			stackOpCmd("update", "Build the approved commit and switch the stack to it; an unhealthy result is rolled back", nil),
			withFlags(stackOpCmd("rollback", "Switch a stack back to an earlier generation (the one before the current one by default)",
				func(c *cli.Context) any {
					if g := c.Int("generation"); g != 0 {
						return stacks.StackRollback{Generation: g}
					}
					return nil
				}), &cli.IntFlag{Name: "generation", Usage: "the generation to go back to"}),
			stackShellCmd(),
			stackServicesCmd(),
			stackGrantsCmd(),
			stackVarCmd(),
			stackFolderCmd(),
			stackLinkCmd(),
			stackEgressCmd(),
			stackIDsCmd(),
		},
	}
}

// stackVarCmd is `homelab stacks var`: the values a stack gets at
// /run/secrets. A value is read from stdin or a prompt, never argv.
// addedFoldersHint is the hint for added folders in the stack's approved
// manifest, or in the fetched one before any approval; nil when there is
// none.
func addedFoldersHint(s stacks.Stack) *stacks.StackManifestAddedFolders {
	if s.Approved != nil {
		return s.Approved.Manifest.AddedFolders
	}
	return s.Fetched.Manifest.AddedFolders
}

// folderMount is where an added folder given as arg goes: arg itself when it
// is a path, else <under>/<arg> when the stack's manifest names its added
// folders.
func folderMount(s stacks.Stack, arg string) (string, error) {
	if strings.HasPrefix(arg, "/") {
		return arg, nil
	}
	h := addedFoldersHint(s)
	if h == nil {
		return "", fmt.Errorf("%q is not a mount: give the path in the stack, such as /data/%s", arg, arg)
	}
	if arg == "" || arg == "." || arg == ".." || strings.ContainsAny(arg, "/\\:") {
		return "", fmt.Errorf("%q is not a name for %s: no '/', '\\' or ':'", arg, strings.ToLower(h.Label))
	}
	return h.Under + "/" + arg, nil
}

// stackFolderCmd makes and re-owns the folder of a stack's path variable.
func stackFolderCmd() *cli.Command {
	return &cli.Command{
		Name:  "folder",
		Usage: "Bind additional host directories into a stack, create a path variable directory, or set its owner to the stack ids",
		Subcommands: []*cli.Command{
			{
				Name:      "list",
				Usage:     "List added directories bound into a stack",
				ArgsUsage: "<stack>",
				Action:    listStackField("folder", func(s stacks.Stack) any { return s.Folders }, printStackFolders),
			},
			{
				Name:      "add",
				Usage:     "Bind a host directory into a stack at a mount point, read-only unless --read-write; applied on next restart",
				ArgsUsage: "<stack> <host-dir> <mount|name>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "read-write", Usage: "let the stack write to the directory"}},
				Action: func(c *cli.Context) error {
					args, flags := argsAndBools(c, "read-write")
					if len(args) < 3 {
						return fmt.Errorf("usage: homelab stacks folder add <stack> <host-dir> <mount|name> [--read-write]")
					}
					name := args[0]
					cur, err := getStack(c, name)
					if err != nil {
						return err
					}
					mount, err := folderMount(cur, args[2])
					if err != nil {
						return err
					}
					in := foldersIn(cur, "")
					in = append(in, stacks.StackFolderIn{Path: args[1], Mount: mount, ReadOnly: !flags["read-write"]})
					return setStackFolders(c, name, in, fmt.Sprintf("✔ %s is bound at %s in %s.", args[1], mount, name))
				},
			},
			{
				Name:      "rm",
				Usage:     "Remove a directory bind at a mount point (or name); applied on next restart, and the directory stays",
				ArgsUsage: "<stack> <mount|name>",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks folder rm <stack> <mount|name>"); err != nil {
						return err
					}
					name := c.Args().Get(0)
					cur, err := getStack(c, name)
					if err != nil {
						return err
					}
					mount, err := folderMount(cur, c.Args().Get(1))
					if err != nil {
						return err
					}
					in := foldersIn(cur, mount)
					if len(in) == len(cur.Folders) {
						return fmt.Errorf("%s binds no added directory at %s", name, mount)
					}
					return setStackFolders(c, name, in, fmt.Sprintf("✔ %s no longer binds a directory at %s.", name, mount))
				},
			},
			{
				Name:      "create",
				Usage:     "Create the directory (a subvolume on a pool), owned by the stack ids, and set it as the value",
				ArgsUsage: "<stack> <NAME>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "place", Usage: "the pool or partition, by its directory; needed when the host has more than one"},
					&cli.StringFlag{Name: "name", Usage: "the directory name there (default: the stack's name)"},
				},
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks folder create <stack> <NAME> [--place DIR] [--name NAME]"); err != nil {
						return err
					}
					name, v := c.Args().Get(0), c.Args().Get(1)
					body := stacks.StackFolderCreate{Place: c.String("place"), Folder: c.String("name")}
					s, err := call[stacks.Stack](c.Context, http.MethodPost, stackVarPath(name, v)+"/folder", body)
					if err != nil {
						return err
					}
					return emit(c, s, "✔ "+v+" is "+stackVarValue(s, v))
				},
			},
			{
				Name:      "own",
				Usage:     "Change the owner of the directory and everything in it to the stack ids; cannot be undone",
				ArgsUsage: "<stack> <NAME>",
				Flags:     []cli.Flag{&cli.StringFlag{Name: "confirm", Usage: "the directory path, to confirm", Required: true}},
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks folder own <stack> <NAME> --confirm <path>"); err != nil {
						return err
					}
					name, v := c.Args().Get(0), c.Args().Get(1)
					s, err := call[stacks.Stack](c.Context, http.MethodPost, stackVarPath(name, v)+"/own", stacks.StackFolderOwn{Confirm: c.String("confirm")})
					if err != nil {
						return err
					}
					return emit(c, s, "✔ "+stackVarValue(s, v)+" and everything in it has the stack ids")
				},
			},
		},
	}
}

// foldersIn is the stack's added folders as a request, without the one at
// mount drop.
func foldersIn(s stacks.Stack, drop string) []stacks.StackFolderIn {
	out := []stacks.StackFolderIn{}
	for _, f := range s.Folders {
		if f.Mount != drop {
			out = append(out, stacks.StackFolderIn{Path: f.Path, Mount: f.Mount, ReadOnly: f.ReadOnly})
		}
	}
	return out
}

func setStackFolders(c *cli.Context, name string, in []stacks.StackFolderIn, msg string) error {
	s, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/folders"), stacks.StackFoldersSet{Folders: in})
	if err != nil {
		return err
	}
	if s != nil && s.RestartNeeded {
		msg += fmt.Sprintf(" Restart the stack to apply it: homelab stacks restart %s", name)
	}
	return emit(c, s, msg)
}

// printStackFolders prints a stack's added folders as a table.
func printStackFolders(s stacks.Stack) {
	if len(s.Folders) == 0 {
		fmt.Println("No added directories.")
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MOUNT\tDIRECTORY\tMODE\tNOTES")
	for _, f := range s.Folders {
		mode := "read-write"
		if f.ReadOnly {
			mode = "read-only"
		}
		notes := ""
		if f.ShadowedBy != "" {
			notes = "not bound: overlaps " + f.ShadowedBy
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", f.Mount, f.Path, mode, notes)
	}
	_ = w.Flush()
}

func stackVarValue(s *stacks.Stack, name string) string {
	for _, v := range s.Variables {
		if v.Name == name {
			return v.Value
		}
	}
	return name
}

// stackLinkCmd manages links between installed stacks.
func stackLinkCmd() *cli.Command {
	return &cli.Command{
		Name:  "link",
		Usage: "Let installed stacks open connections to each other and reach each other by name",
		Subcommands: []*cli.Command{
			{
				Name:      "list",
				Usage:     "List the links involving this stack",
				ArgsUsage: "<stack>",
				Action:    listStackField("link", func(s stacks.Stack) any { return s.Links }, printStackLinks),
			},
			{
				Name:      "add",
				Usage:     "Link a stack to another installed stack (one-way or --two-way; takes effect live)",
				ArgsUsage: "<stack> <target>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "two-way", Usage: "Allow both stacks to reach each other"},
				},
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks link add [--two-way] <stack> <target>"); err != nil {
						return err
					}
					name, target := c.Args().Get(0), c.Args().Get(1)
					twoWay := c.Bool("two-way")
					s, err := call[stacks.Stack](c.Context, http.MethodPost, stackPath(name, "/links"), stacks.StackLinkAdd{
						Target: target,
						TwoWay: twoWay,
					})
					if err != nil {
						return err
					}
					msg := fmt.Sprintf("✔ %s can reach %s.", name, target)
					if twoWay || hasTwoWayLink(s, target) {
						msg = fmt.Sprintf("✔ %s and %s can reach each other.", name, target)
					}
					if s != nil && s.RestartNeeded {
						msg += fmt.Sprintf(" Restart the stack to resolve names: homelab stacks restart %s", name)
					}
					return emit(c, s, msg)
				},
			},
			{
				Name:      "rm",
				Usage:     "Remove a link between two stacks from either side (takes effect live)",
				ArgsUsage: "<stack> <target>",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks link rm <stack> <target>"); err != nil {
						return err
					}
					name, target := c.Args().Get(0), c.Args().Get(1)
					s, err := call[stacks.Stack](c.Context, http.MethodDelete, stackPath(name, "/links/"+url.PathEscape(target)), nil)
					if err != nil {
						return err
					}
					msg := fmt.Sprintf("✔ %s is no longer linked to %s.", name, target)
					if s != nil && s.RestartNeeded {
						msg += fmt.Sprintf(" Restart the stack to resolve names: homelab stacks restart %s", name)
					}
					return emit(c, s, msg)
				},
			},
		},
	}
}

func hasTwoWayLink(s *stacks.Stack, target string) bool {
	if s == nil {
		return false
	}
	for _, l := range s.Links {
		if l.Target == target && l.Direction == stacks.StackLinkTwoWay {
			return true
		}
	}
	return false
}

func linkDirArrow(d stacks.StackLinkDirection) string {
	switch d {
	case stacks.StackLinkTwoWay:
		return "↔"
	case stacks.StackLinkInbound:
		return "←"
	default:
		return "→"
	}
}

func printStackLinks(s stacks.Stack) {
	if len(s.Links) == 0 {
		fmt.Println("No added links.")
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TARGET\tDIRECTION\tADDRESS\tSTATE\tNOTES")
	for _, l := range s.Links {
		addr := l.Address
		if addr == "" {
			addr = "-"
		}
		state := "stopped"
		if l.Frozen {
			state = "frozen"
		} else if l.Running {
			state = "running"
		}
		notes := ""
		if l.Idle {
			notes = "idle: " + idleReasonLabel(l.IdleReasonCode, "", l.Target)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", l.Target, linkDirArrow(l.Direction), addr, state, notes)
	}
	_ = w.Flush()
}

// stackEgressCmd manages operator-added egress entries on a stack.
func stackEgressCmd() *cli.Command {
	return &cli.Command{
		Name:  "egress",
		Usage: "Open outbound destinations and ports on a stack without changing its manifest",
		Subcommands: []*cli.Command{
			{
				Name:      "list",
				Usage:     "List a stack's added outbound access rules",
				ArgsUsage: "<stack>",
				Action:    listStackField("egress", func(s stacks.Stack) any { return s.AddedEgress }, printStackEgress),
			},
			{
				Name:      "add",
				Usage:     "Open an outbound destination and port or range (takes effect live)",
				ArgsUsage: "<stack> <to> <port>[-<port>][/proto]",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 3, "homelab stacks egress add <stack> <to> <port>[-<port>][/proto]"); err != nil {
						return err
					}
					name, rawTo, rawPort := c.Args().Get(0), c.Args().Get(1), c.Args().Get(2)
					to, err := stacks.ParseEgressTo(rawTo)
					if err != nil {
						return err
					}
					port, portEnd, proto, err := stacks.ParseEgressPortSpec(rawPort)
					if err != nil {
						return err
					}
					cur, err := getStack(c, name)
					if err != nil {
						return err
					}
					entry := stacks.StackEgressIn{
						To:      to,
						Port:    port,
						PortEnd: portEnd,
						Proto:   stacks.StackEgressProto(proto),
					}
					entries := egressInputs(cur, nil)
					if !slices.Contains(entries, entry) {
						entries = append(entries, entry)
					}
					spec := stacks.FormatPortSpec(port, portEnd, proto)
					return setStackEgress(c, name, entries, fmt.Sprintf("✔ %s can reach %s %s.", name, to, spec))
				},
			},
			{
				Name:      "rm",
				Usage:     "Remove an added outbound access rule (takes effect live)",
				ArgsUsage: "<stack> <to> <port>[-<port>][/proto]",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 3, "homelab stacks egress rm <stack> <to> <port>[-<port>][/proto]"); err != nil {
						return err
					}
					name, rawTo, rawPort := c.Args().Get(0), c.Args().Get(1), c.Args().Get(2)
					to, err := stacks.ParseEgressTo(rawTo)
					if err != nil {
						return err
					}
					port, portEnd, proto, err := stacks.ParseEgressPortSpec(rawPort)
					if err != nil {
						return err
					}
					cur, err := getStack(c, name)
					if err != nil {
						return err
					}
					drop := &stacks.StackEgressIn{
						To:      to,
						Port:    port,
						PortEnd: portEnd,
						Proto:   stacks.StackEgressProto(proto),
					}
					entries := egressInputs(cur, drop)
					spec := stacks.FormatPortSpec(port, portEnd, proto)
					if len(entries) == len(cur.AddedEgress) {
						return fmt.Errorf("%s has no added outbound access to %s %s", name, to, spec)
					}
					return setStackEgress(c, name, entries, fmt.Sprintf("✔ Removed outbound access to %s %s from %s.", to, spec, name))
				},
			},
		},
	}
}

func egressInputs(s stacks.Stack, drop *stacks.StackEgressIn) []stacks.StackEgressIn {
	out := make([]stacks.StackEgressIn, 0, len(s.AddedEgress))
	for _, e := range s.AddedEgress {
		in := stacks.StackEgressIn{
			To:      e.To,
			Port:    e.Port,
			PortEnd: e.PortEnd,
			Proto:   e.Proto,
		}
		if drop != nil && in == *drop {
			continue
		}
		out = append(out, in)
	}
	return out
}

func setStackEgress(c *cli.Context, name string, entries []stacks.StackEgressIn, msg string) error {
	s, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/egress"), stacks.StackEgressSet{Egress: entries})
	if err != nil {
		return err
	}
	return emit(c, s, msg)
}

func printStackEgress(s stacks.Stack) {
	if len(s.AddedEgress) == 0 {
		fmt.Println("No added outbound access.")
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TO\tPORTS\tADDRESSES\tNOTES")
	for _, e := range s.AddedEgress {
		ports := stacks.FormatPortSpec(e.Port, e.PortEnd, string(e.Proto))
		addrs := "-"
		if len(e.Addresses) > 0 {
			addrs = strings.Join(e.Addresses, ", ")
		}
		notes := ""
		if e.Idle {
			notes = "idle: " + idleReasonLabel(e.IdleReasonCode, "", "")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", e.To, ports, addrs, notes)
	}
	_ = w.Flush()
}

// stackIDsCmd lists and pins the host's ids for the names stacks declare.
func stackIDsCmd() *cli.Command {
	list := func(c *cli.Context, l *stacks.StackIDList) error {
		if jsonFlag(c) {
			return printJSON(l)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "NAME\tID")
		for _, e := range l.IDs {
			fmt.Fprintf(w, "%s\t%d\n", e.Name, e.ID)
		}
		fmt.Fprintf(w, "(%d of %d to %d in use)\n", len(l.IDs), l.Min, l.Max)
		return w.Flush()
	}
	return &cli.Command{
		Name:  "ids",
		Usage: "This host's ids for the users and groups its stacks declare (2000 to 2099)",
		Action: func(c *cli.Context) error {
			l, err := call[stacks.StackIDList](c.Context, http.MethodGet, "/stacks-ids", nil)
			if err != nil {
				return err
			}
			return list(c, l)
		},
		Subcommands: []*cli.Command{{
			Name:      "set",
			Usage:     "Pin a name's id; existing directories keep their current id",
			ArgsUsage: "<name> <id>",
			Action: func(c *cli.Context) error {
				if err := requireArgs(c, 2, "homelab stacks ids set <name> <id>"); err != nil {
					return err
				}
				id, err := strconv.ParseInt(c.Args().Get(1), 10, 64)
				if err != nil {
					return fmt.Errorf("%q is not a number", c.Args().Get(1))
				}
				l, err := call[stacks.StackIDList](c.Context, http.MethodPut, "/stacks-ids/"+url.PathEscape(c.Args().Get(0)), stacks.StackIDSet{ID: id})
				if err != nil {
					return err
				}
				return list(c, l)
			},
		}},
	}
}

func stackVarCmd() *cli.Command {
	return &cli.Command{
		Name:  "var",
		Usage: "Set, remove and list a stack's variables (the env, secret and path values its manifest declares, and your own)",
		Subcommands: []*cli.Command{
			{
				Name:      "list",
				Usage:     "List a stack's variables; secret values are never shown",
				ArgsUsage: "<stack>",
				Action:    listStackField("var", func(s stacks.Stack) any { return s.Variables }, printStackVars),
			},
			{
				Name:      "set",
				Usage:     "Set a variable; the stack sees it at once, a service on its next restart; a path (an existing host directory) on the stack's next restart",
				ArgsUsage: "<stack> <NAME>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "secret", Usage: "make the variable write-only (declared secrets always are; declared env and path ones cannot be)"},
					&cli.BoolFlag{Name: "value-stdin", Usage: "read the value from stdin"},
					&cli.BoolFlag{Name: "read-only", Usage: "bind a path read-only although the manifest asks for read-write; without a new value it keeps the directory"},
					&cli.BoolFlag{Name: "writable", Usage: "bind a path as its manifest says again"},
				},
				Action: func(c *cli.Context) error {
					args, flags := argsAndBools(c, "secret", "value-stdin", "read-only", "writable")
					if len(args) < 2 {
						return fmt.Errorf("usage: homelab stacks var set <stack> <NAME> [--secret] [--read-only|--writable] --value-stdin")
					}
					name, v := args[0], args[1]
					if flags["read-only"] && flags["writable"] {
						return fmt.Errorf("give --read-only or --writable, not both")
					}
					mode := flags["read-only"] || flags["writable"]
					var val string
					var err error
					if mode && !flags["value-stdin"] {
						// Only the mode changes: keep the folder.
						s, err := getStack(c, name)
						if err != nil {
							return err
						}
						if val = stackVarValue(&s, v); val == v {
							return fmt.Errorf("%s has no directory set; give one with --value-stdin", v)
						}
					} else if val, err = readSecretFor(name+" "+v, flags["value-stdin"]); err != nil {
						return err
					}
					body := stacks.StackVariableSet{Value: val}
					if flags["secret"] {
						t := true
						body.Secret = &t
					}
					if mode {
						ro := flags["read-only"]
						body.ReadOnly = &ro
					}
					s, err := call[stacks.Stack](c.Context, http.MethodPut, stackVarPath(name, v), body)
					if err != nil {
						return err
					}
					msg := fmt.Sprintf("✔ %s set on %s; restart the services that use it.", v, name)
					if s != nil && s.RestartNeeded {
						msg = fmt.Sprintf("✔ %s set on %s; restart the stack to apply it: homelab stacks restart %s", v, name, name)
					}
					return emit(c, s, msg)
				},
			},
			{
				Name:      "rm",
				Usage:     "Remove a variable, declared or not",
				ArgsUsage: "<stack> <NAME>",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 2, "homelab stacks var rm <stack> <NAME>"); err != nil {
						return err
					}
					name, v := c.Args().Get(0), c.Args().Get(1)
					s, err := call[stacks.Stack](c.Context, http.MethodDelete, stackVarPath(name, v), nil)
					if err != nil {
						return err
					}
					return emit(c, s, fmt.Sprintf("✔ %s removed from %s.", v, name))
				},
			},
			{
				Name:      "reseal",
				Usage:     "Re-seal a stack's variables with a previous host's age key",
				ArgsUsage: "<stack>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "age-key-file", Usage: "Previous host's age key file (keys.txt)"},
					&cli.BoolFlag{Name: "age-key-stdin", Usage: "Read the previous host's age key from stdin"},
				},
				Action: func(c *cli.Context) error {
					args, ageKey, err := readAgeKeyFlag(c, true)
					if err != nil {
						return err
					}
					if len(args) != 1 {
						return fmt.Errorf("usage: homelab stacks var reseal <stack> (--age-key-file <path> | --age-key-stdin)")
					}
					name := args[0]
					s, err := call[stacks.Stack](c.Context, http.MethodPost, stackPath(name, "/variables/reseal"), stacks.StackVariablesReseal{AgeKey: ageKey})
					if err != nil {
						return err
					}
					return emit(c, s, fmt.Sprintf("✔ Variables re-sealed for %s.", name))
				},
			},
		},
	}
}

func stackVarPath(name, v string) string {
	return stackPath(name, "/variables/"+url.PathEscape(v))
}

// printStackVars prints a stack's variables as a table. A secret shows
// only whether it is set; a value from the manifest's default is marked so.
func printStackVars(s stacks.Stack) {
	if s.VariablesError != "" {
		printVarsError(s)
	}
	if len(s.Variables) == 0 {
		if s.VariablesError == "" {
			fmt.Println("No variables.")
		}
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tKIND\tREQUIRED\tVALUE\tNOTES")
	for _, v := range s.Variables {
		required := "no"
		switch {
		case !v.Declared:
			required = "-"
		case v.Required:
			required = "yes"
		}
		value := "(not set)"
		switch {
		case v.Secret && v.Set:
			value = "(set)"
		case v.Set:
			value = shownValue(v.Value, v.InEnv || v.Kind == stacks.StackVariableKindPath)
		case v.Source == stacks.StackVariableSourceDefault && v.Default != nil:
			value = shownValue(*v.Default, v.InEnv || v.Kind == stacks.StackVariableKindPath) + " (default)"
		}
		var notes []string
		if !v.Declared {
			notes = append(notes, "not declared")
		}
		if v.Kind == stacks.StackVariableKindPath {
			mode := "read-write"
			if v.ReadOnly != nil && *v.ReadOnly {
				mode = "read-only"
			}
			if v.ReadOnlyByOperator {
				mode = "read-only (set by you)"
			}
			notes = append(notes, "at "+v.Mount+", "+mode)
		} else if v.Source != stacks.StackVariableSourceUnset && !v.InEnv {
			notes = append(notes, "file only")
		}
		if v.Description != "" {
			notes = append(notes, v.Description)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", v.Name, v.Kind, required, value, strings.Join(notes, "; "))
	}
	_ = w.Flush()
}

// shownValue is a plain value as the table prints it: quoted when it is not
// one safe line, and cut at 40 characters.
func shownValue(value string, plain bool) string {
	if !plain || len(value) > 40 {
		value = strconv.Quote(value)
		if r := []rune(value); len(r) > 40 {
			value = string(r[:37]) + "…"
		}
	}
	return value
}

// stackOpPoll is how often a running operation is read; tests shorten it.
var stackOpPoll = 2 * time.Second

// stackOpCmd is one of start, stop, update and rollback. The daemon runs
// them in the background, so the command starts one and follows it to its
// end, printing each phase. It fails when the operation does. body, when
// not nil, gives the request body.
func stackOpCmd(verb, usage string, body func(*cli.Context) any) *cli.Command {
	multi := verb == "start" || verb == "restart" || verb == "update"
	argsUsage := "<name>"
	if multi {
		argsUsage = "<name> [name...]"
	}
	return &cli.Command{
		Name:      verb,
		Usage:     usage,
		ArgsUsage: argsUsage,
		Action: func(c *cli.Context) error {
			if c.NArg() < 1 {
				return fmt.Errorf("usage: homelab stacks %s %s", verb, argsUsage)
			}
			if multi && c.NArg() > 1 {
				return runBulkStackOp(c, verb, c.Args().Slice())
			}
			if err := requireArgs(c, 1, "homelab stacks "+verb+" <name>"); err != nil {
				return err
			}
			var in any
			if body != nil {
				in = body(c)
			}
			return runStackOp(c, verb, c.Args().First(), in)
		},
	}
}

func runBulkStackOp(c *cli.Context, verb string, names []string) error {
	req := stacks.StackBulkRequest{Stacks: names}
	if verb == "update" {
		res, err := call[stacks.StackUpdateAll](c.Context, http.MethodPost, "/stacks-update", req)
		if err != nil {
			return err
		}
		if res != nil && res.JobId != nil {
			return emit(c, res, fmt.Sprintf("Job #%d queued (%d stacks). Follow with: homelab jobs follow %d", *res.JobId, len(res.Queued), *res.JobId))
		}
		return emit(c, res, fmt.Sprintf("Queued %d stacks for update.", len(res.Queued)))
	}
	res, err := call[stacks.StackBulkResult](c.Context, http.MethodPost, "/stacks-"+verb, req)
	if err != nil {
		return err
	}
	if res != nil && res.JobId != nil {
		return emit(c, res, fmt.Sprintf("Job #%d queued (%d stacks). Follow with: homelab jobs follow %d", *res.JobId, len(res.Stacks), *res.JobId))
	}
	return emit(c, res, fmt.Sprintf("Queued %d stacks.", len(res.Stacks)))
}

func runStackOp(c *cli.Context, verb, name string, in any) error {
	s, err := call[stacks.Stack](c.Context, http.MethodPost, stackPath(name, "/"+verb), in)
	if err != nil {
		return err
	}
	if s == nil || s.Operation == nil {
		return errors.New("the daemon did not report the operation it started")
	}
	started, phase := s.Operation.StartedAt, ""
	for {
		op := s.Operation
		if op == nil || !op.StartedAt.Equal(started) {
			return fmt.Errorf("lost track of the %s: the daemon restarted or another operation replaced it", verb)
		}
		if op.Phase != phase && !jsonFlag(c) {
			phase = op.Phase
			// The step it is on, as "2/4", when the operation has steps.
			if i := slices.Index(op.Steps, op.Step); i >= 0 {
				fmt.Fprintf(os.Stderr, "  %d/%d %s\n", i+1, len(op.Steps), phase)
			} else {
				fmt.Fprintf(os.Stderr, "  %s\n", phase)
			}
		}
		if op.FinishedAt != nil {
			break
		}
		time.Sleep(stackOpPoll)
		next, err := getStack(c, name)
		if err != nil {
			return err
		}
		s = &next
	}
	if jsonFlag(c) {
		if err := printJSON(s); err != nil {
			return err
		}
	}
	if e := s.Operation.Error; e != "" {
		return fmt.Errorf("%s %s: %s", verb, name, e)
	}
	if !jsonFlag(c) {
		fmt.Printf("✔ %s: %s.\n", name, s.Operation.Phase)
	}
	return nil
}

// stackFreezeCmd freezes or thaws a stack. Both answer at once.
func stackFreezeCmd(verb, usage string) *cli.Command {
	return &cli.Command{
		Name:      verb,
		Usage:     usage,
		ArgsUsage: "<name>",
		Action: func(c *cli.Context) error {
			if err := requireArgs(c, 1, "homelab stacks "+verb+" <name>"); err != nil {
				return err
			}
			s, err := call[stacks.Stack](c.Context, http.MethodPost, stackPath(c.Args().First(), "/"+verb), nil)
			if err != nil {
				return err
			}
			return emit(c, s, fmt.Sprintf("✔ %s is %s.", s.Name, stackState(*s)))
		},
	}
}

func stackPreviousCopyCmd() *cli.Command {
	return &cli.Command{
		Name:  "previous-copy",
		Usage: "Manage a stack's previous state copy (<name>.old) kept after a backup restore",
		Subcommands: []*cli.Command{
			{
				Name:      "swap",
				Usage:     "Swap the stack's current state with its previous copy",
				ArgsUsage: "<stack>",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab stacks previous-copy swap <stack>"); err != nil {
						return err
					}
					name := c.Args().First()
					s, err := call[stacks.Stack](c.Context, http.MethodPost, stackPath(name, "/previous-copy/swap"), nil)
					if err != nil {
						return err
					}
					return emit(c, s, fmt.Sprintf("✔ Swapped %s back to its previous copy.", name))
				},
			},
			{
				Name:      "rm",
				Aliases:   []string{"remove"},
				Usage:     "Remove the stack's previous state copy",
				ArgsUsage: "<stack>",
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab stacks previous-copy rm <stack>"); err != nil {
						return err
					}
					name := c.Args().First()
					s, err := call[stacks.Stack](c.Context, http.MethodDelete, stackPath(name, "/previous-copy"), nil)
					if err != nil {
						return err
					}
					return emit(c, s, fmt.Sprintf("✔ Removed previous copy of %s.", name))
				},
			},
		},
	}
}

func stackState(s stacks.Stack) string {
	if s.Invalid != nil {
		return "invalid"
	}
	if s.AppData != nil && !s.Running {
		switch s.AppData.State {
		case stacks.AppDataWaiting:
			if s.AppData.Array != "" {
				return "waiting for " + s.AppData.Array
			}
			return "waiting"
		case stacks.AppDataReadOnly:
			if s.AppData.Array != "" {
				return "stopped (" + s.AppData.Array + " read-only)"
			}
			return "stopped (read-only)"
		case stacks.AppDataMissing:
			return "state missing"
		}
	}
	if s.Frozen {
		return "frozen"
	}
	if s.Running {
		return "running"
	}
	return "stopped"
}

// stackRuns is the commit of the generation in use.
func stackRuns(s stacks.Stack) string {
	for _, g := range s.Generations {
		if g.Id == s.Generation {
			return shortRev(g.Rev)
		}
	}
	return "-"
}

func getStack(c *cli.Context, name string) (stacks.Stack, error) {
	s, err := call[stacks.Stack](c.Context, http.MethodGet, stackPath(name, ""), nil)
	if err != nil {
		return stacks.Stack{}, err
	}
	return *s, nil
}

// stackPath is the path of a stack, or of one of its actions (suffix
// "/start" and so on).
func stackPath(name, suffix string) string {
	return "/stacks/" + url.PathEscape(name) + suffix
}

func shortRev(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}

func formatUpdateReasons(reasons []stacks.StackUpdateReason) string {
	hasDef := slices.Contains(reasons, stacks.UpdateReasonDefinition)
	hasPkg := slices.Contains(reasons, stacks.UpdateReasonPackages)
	hasApp := slices.Contains(reasons, stacks.UpdateReasonApp)
	hasDeps := slices.Contains(reasons, stacks.UpdateReasonDependencies)
	hasOwn := slices.Contains(reasons, stacks.UpdateReasonOwners)
	switch {
	case hasDef && hasApp:
		return "stack definition + app update"
	case hasDef && hasPkg:
		return "stack definition + package update"
	case hasDef:
		return "stack definition update"
	case hasApp:
		return "app update"
	case hasPkg:
		return "package update"
	case hasDeps:
		return "dependencies"
	case hasOwn:
		return "rebuild needed"
	default:
		return "update ready"
	}
}

// stackWaiting says what the stack is waiting for, if anything.
func stackWaiting(s stacks.Stack) string {
	switch {
	case s.Approved == nil:
		return "first approval"
	case s.UpdateState == stacks.NeedsApproval || (s.UpdateState == "" && s.Approved.Rev != s.Fetched.Rev):
		var parts []string
		if len(s.NewGrants) > 0 {
			parts = append(parts, fmt.Sprintf("%d new grant(s)", len(s.NewGrants)))
		}
		if len(s.NewServices) > 0 {
			parts = append(parts, fmt.Sprintf("%d new service(s)", len(s.NewServices)))
		}
		if len(parts) == 0 {
			parts = append(parts, "needs approval")
		}
		if slices.Contains(s.UpdateReasons, stacks.UpdateReasonPackages) {
			parts = append(parts, "package update")
		}
		return strings.Join(parts, ", ")
	case s.UpdateState == stacks.CommitsAvailable:
		return formatUpdateReasons(s.UpdateReasons)
	default:
		return "-"
	}
}

func printStack(c *cli.Context, s stacks.Stack) error {
	if jsonFlag(c) {
		return printJSON(s)
	}
	fmt.Printf("Stack:    %s\n", s.Name)
	if s.Label != "" {
		fmt.Printf("Label:    %s\n", s.Label)
	}
	fmt.Printf("Source:   %s\n", s.Source)
	if s.Approved != nil {
		fmt.Printf("Approved: %s\n", s.Approved.Rev)
	} else {
		fmt.Println("Approved: nothing yet")
	}
	fmt.Printf("Fetched:  %s\n", s.Fetched.Rev)
	if s.NixpkgsRev != "" {
		spec := s.Nixpkgs
		if spec == "" && s.Approved != nil {
			spec = s.Approved.Manifest.Nixpkgs + " (recommended)"
		}
		fmt.Printf("Nixpkgs:  %s, %s\n", spec, s.NixpkgsRev)
	}
	fmt.Printf("State:    %s\n", stackState(s))
	if s.AppData != nil {
		switch s.AppData.State {
		case stacks.AppDataWaiting:
			fmt.Printf("App data: waiting for %s (%s)\n", s.AppData.Array, s.AppData.MountPath)
		case stacks.AppDataReadOnly:
			fmt.Printf("App data: %s (%s is read-only)\n", s.AppData.Path, s.AppData.Array)
		case stacks.AppDataMissing:
			fmt.Println("App data: missing")
		default:
			if s.AppData.OnSystem {
				fmt.Printf("App data: %s (system disk)\n", s.AppData.Path)
			} else if s.AppData.Path != "" {
				fmt.Printf("App data: %s\n", s.AppData.Path)
			}
		}
	}
	if s.PreviousCopy != nil {
		fmt.Printf("Previous: %s, %s (%s)\n",
			s.PreviousCopy.CreatedAt.Local().Format("2006-01-02 15:04"),
			fmtBytes(s.PreviousCopy.SizeBytes),
			s.PreviousCopy.Path)
	}
	if s.Invalid != nil {
		fmt.Printf("Invalid:  %s\n", invalidText(*s.Invalid))
	}
	if len(s.AppVersions) > 0 {
		apps := make([]string, len(s.AppVersions))
		for i, a := range s.AppVersions {
			apps[i] = a.Name + " " + a.Version
		}
		fmt.Printf("Runs:     %s\n", strings.Join(apps, ", "))
	}
	if s.Generation > 0 && s.UpdateState != "" && s.UpdateState != stacks.UpToDate {
		switch s.UpdateState {
		case stacks.NeedsApproval:
			fmt.Printf("Update:   %s (homelab stacks approve %s %s)\n", stackWaiting(s), s.Name, s.Fetched.Rev)
		case stacks.CommitsAvailable:
			fmt.Printf("Update:   %s (homelab stacks update %s)\n", formatUpdateReasons(s.UpdateReasons), s.Name)
		}
		for _, a := range s.AppUpdates {
			fmt.Printf("          %s %s → %s\n", stacks.AppName(a.Package), a.From, a.To)
		}
		if s.DependenciesSince != nil {
			fmt.Printf("          dependencies waiting since %s\n", s.DependenciesSince.Local().Format("2006-01-02"))
		}
	}
	fmt.Printf("Quiet:    %s\n", quietWords(s.QuietUpdates))
	if s.Autostart {
		fmt.Println("Autostart: enabled")
	} else {
		fmt.Println("Autostart: disabled")
	}
	if s.Address != "" {
		fmt.Printf("Address:  %s\n", s.Address)
	}
	if len(s.DisabledServices) > 0 {
		fmt.Printf("Disabled: %s\n", formatServiceList(stackServices(s), s.DisabledServices))
	}
	if s.UpdateBlocker != nil {
		fmt.Printf("Blocked:  enable %s before updating\n", strings.Join(s.UpdateBlocker.Disabled, ", "))
	}
	if len(s.DeclinedGrants) > 0 {
		fmt.Printf("Declined: %s\n", strings.Join(s.DeclinedGrants, ", "))
	}
	if s.Approved != nil {
		var granted []string
		for _, g := range s.Approved.Grants {
			if g.Kind == stacks.StackGrantKindAPI && !slices.Contains(s.DeclinedGrants, g.Key) {
				granted = append(granted, g.Subject)
			}
		}
		if len(granted) > 0 {
			fmt.Printf("API:      %s (on %s port %d)\n", strings.Join(granted, ", "), stackHostAddr(s.Address), stacks.APIPort)
		} else {
			fmt.Println("API:      none")
		}
	}
	if len(s.Variables) > 0 || s.VariablesError != "" {
		fmt.Println("\nVariables:")
		printStackVars(s)
		if !s.VariablesReady && s.VariablesError == "" {
			fmt.Printf("Fill in the missing values with: homelab stacks var set %s <NAME> --value-stdin\n", s.Name)
		}
	}
	if len(s.Network.Nodes) > 0 {
		fmt.Println("\nNetwork:")
		printStackNetwork(s.Network)
	}
	if len(s.IdleGrants) > 0 {
		fmt.Println("\nOpen nothing now:")
		for _, g := range s.IdleGrants {
			fields := ""
			if len(g.Fields) > 0 {
				fields = " (" + formatGrantFieldsInline(g.Kind, g.Fields) + ")"
			}
			why := g.Reason
			if why == "" {
				why = string(g.ReasonCode)
			}
			fmt.Printf("  %s %s%s: %s\n", g.Kind, g.Subject, fields, why)
		}
	}
	if s.RestartNeeded {
		fmt.Printf("\nRestart needed: the container runs with other paths than its values give now. Apply them with: homelab stacks restart %s\n", s.Name)
	}
	if len(s.Generations) > 0 {
		fmt.Println("\nGenerations:")
		for _, g := range s.Generations {
			mark := ""
			switch {
			case g.Id == s.Generation:
				mark = "  (current)"
			case g.Failed:
				mark = "  (failed)"
			}
			fmt.Printf("  %-4d %s  built %s%s\n", g.Id, shortRev(g.Rev), g.BuiltAt.Local().Format("2006-01-02 15:04"), mark)
		}
	}
	if op := s.Operation; op != nil {
		switch {
		case op.FinishedAt == nil:
			fmt.Printf("\nRunning %s: %s\n", op.Kind, op.Phase)
		case op.Error != "":
			fmt.Printf("\nLast %s failed: %s\n", op.Kind, op.Error)
		}
	}
	if s.Approved != nil && s.Approved.Rev == s.Fetched.Rev {
		return nil
	}
	if s.Approved == nil && len(s.Fetched.Services) > 0 {
		fmt.Println("\nServices:")
		printPendingServices(s.Fetched.Services)
	} else if len(s.NewServices) > 0 {
		fmt.Println("\nNew services in the fetched commit:")
		printPendingServices(s.NewServices)
	}
	if len(s.NewGrants) == 0 && len(s.GrantChanges) == 0 && len(s.NewServices) == 0 && !(s.Approved == nil && len(s.Fetched.Services) > 0) {
		fmt.Println("\nThe fetched commit asks for nothing that needs approval.")
	} else if len(s.GrantChanges) > 0 {
		fmt.Println("\nThe fetched commit changes access:")
		printGrantChanges(s.GrantChanges)
	} else if len(s.NewGrants) > 0 {
		fmt.Println("\nThe fetched commit asks for:")
		printPendingGrants(s.NewGrants)
	}
	fmt.Printf("\nApprove with: homelab stacks approve %s %s\n", s.Name, shortRev(s.Fetched.Rev))
	if len(s.Fetched.Services) > 1 || len(s.NewServices) > 0 || len(s.NewGrants) > 0 {
		fmt.Println("Pass --disable <service> or --decline <grant-key> to turn any off.")
	}
	return nil
}

// stackHostAddr is the host's address on the stack's network (.1), where
// the stack reaches the stack listener.
func stackHostAddr(stackAddr string) string {
	if i := strings.LastIndexByte(stackAddr, '.'); i > 0 {
		return stackAddr[:i] + ".1"
	}
	return "the host"
}

func printStackNetwork(n stacks.StackNetwork) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, node := range n.Nodes {
		label := node.Label
		if node.Kind == stacks.NetworkStack && node.Stack != "" && node.Stack != label {
			label = fmt.Sprintf("%s (%s)", label, node.Stack)
		}
		if len(node.Outbound) == 0 && len(node.Inbound) == 0 {
			fmt.Fprintf(w, "  %s\tblocked\n", label)
			continue
		}
		var parts []string
		if len(node.Outbound) > 0 {
			parts = append(parts, "out: "+formatNetworkPaths(node.Kind, node.Stack, "out", node.Outbound))
		}
		if len(node.Inbound) > 0 {
			parts = append(parts, "in: "+formatNetworkPaths(node.Kind, node.Stack, "in", node.Inbound))
		}
		fmt.Fprintf(w, "  %s\t%s\n", label, strings.Join(parts, "  |  "))
	}
	_ = w.Flush()
}

func idleReasonLabel(code stacks.StackIdleReasonCode, variable, peer string) string {
	switch code {
	case stacks.IdleReasonNoLAN:
		return "no LAN subnet"
	case stacks.IdleReasonVPNOff:
		return "VPN off"
	case stacks.IdleReasonNoTailnet:
		return "no tailnet"
	case stacks.IdleReasonVariableUnset:
		if variable != "" {
			return variable + " unset"
		}
		return "variable unset"
	case stacks.IdleReasonVariableInvalid:
		if variable != "" {
			return variable + " invalid"
		}
		return "variable invalid"
	case stacks.IdleReasonStackStopped:
		if peer != "" {
			return peer + " stopped"
		}
		return "stopped"
	case stacks.IdleReasonStackFrozen:
		if peer != "" {
			return peer + " frozen"
		}
		return "frozen"
	default:
		return string(code)
	}
}

func formatNetworkPath(kind stacks.StackNetworkKind, dir string, p stacks.StackNetworkPath) string {
	if p.Protocol == "all" {
		if kind == stacks.NetworkInternet && dir == "out" {
			return "IPv4"
		}
		return "all ports"
	}
	if p.Protocol == "https" && p.Hostname != "" {
		if p.TargetPort > 0 {
			return fmt.Sprintf("%s -> :%d", p.Hostname, p.TargetPort)
		}
		return p.Hostname
	}
	portSpec := stacks.FormatPortSpec(p.Port, p.PortEnd, p.Protocol)
	if kind == stacks.NetworkReverseProxy && dir == "out" && p.Source == stacks.NetworkSourceBuiltin {
		return portSpec + " (Caddy)"
	}
	if len(p.Scopes) > 0 {
		return fmt.Sprintf("%s (API: %s)", portSpec, strings.Join(p.Scopes, ", "))
	}
	if dir == "in" && p.TargetPort > 0 {
		s := fmt.Sprintf("%s -> :%d", portSpec, p.TargetPort)
		if len(p.Addresses) > 0 {
			return s + " " + strings.Join(p.Addresses, ", ")
		}
		return s
	}
	if p.Target != "" {
		return p.Target + " " + portSpec
	}
	if len(p.Addresses) > 0 && kind != stacks.NetworkHost {
		return strings.Join(p.Addresses, ", ") + " " + portSpec
	}
	return portSpec
}

func formatNetworkPaths(kind stacks.StackNetworkKind, peer, dir string, paths []stacks.StackNetworkPath) string {
	parts := make([]string, len(paths))
	for i, p := range paths {
		s := formatNetworkPath(kind, dir, p)
		if p.Source == stacks.NetworkSourceAdded {
			s += " (added)"
		}
		if p.Idle && p.IdleReasonCode != "" {
			s += fmt.Sprintf(" [idle: %s]", idleReasonLabel(p.IdleReasonCode, p.IdleVariable, peer))
		}
		parts[i] = s
	}
	return strings.Join(parts, ", ")
}

// withFlags adds flags to a command.
func withFlags(c *cli.Command, flags ...cli.Flag) *cli.Command {
	c.Flags = append(c.Flags, flags...)
	return c
}

// quietWords says what a stack's quiet_updates does.
func quietWords(v stacks.StackQuietUpdates) string {
	switch v {
	case stacks.QuietOn:
		return "dependency-only updates are applied at night"
	case stacks.QuietOff:
		return "every update waits for you"
	}
	return "the host's setting (homelab stacks settings)"
}

// stackSettingsCmd is `homelab stacks settings`: the host's settings for
// every stack.
func stackSettingsCmd() *cli.Command {
	show := func(c *cli.Context, v *stacks.StackSettings) error {
		if jsonFlag(c) {
			return printJSON(v)
		}
		fmt.Printf("Quiet updates: %s\n", v.QuietUpdates)
		return nil
	}
	return &cli.Command{
		Name:      "settings",
		Usage:     "Show or change the host's settings for every stack",
		ArgsUsage: "[quiet-updates off|dependencies]",
		Description: "quiet-updates dependencies applies a running stack's dependency-only update at night, at most once a week per stack " +
			"and one stack at a time; an app version change always waits. A stack's own setting (homelab stacks quiet-updates) overrides it.",
		Action: func(c *cli.Context) error {
			if c.NArg() == 0 {
				v, err := call[stacks.StackSettings](c.Context, http.MethodGet, "/stacks-settings", nil)
				if err != nil {
					return err
				}
				return show(c, v)
			}
			if c.NArg() != 2 || c.Args().First() != "quiet-updates" {
				return fmt.Errorf("usage: homelab stacks settings [quiet-updates off|dependencies]")
			}
			v, err := call[stacks.StackSettings](c.Context, http.MethodPut, "/stacks-settings",
				stacks.StackSettings{QuietUpdates: c.Args().Get(1)})
			if err != nil {
				return err
			}
			return show(c, v)
		},
	}
}

// invalidText words why the host cannot read an invalid stack's manifest.
func invalidText(v stacks.StackInvalid) string {
	if v.Code == stacks.CodeManifestTooNew {
		need := "a newer manifest version"
		if v.DeclaredVersion != "" {
			need = "manifest version " + v.DeclaredVersion
		}
		return fmt.Sprintf("its manifest needs %s and this host reads %s; update the host, or remove the stack", need, v.ReadableVersion)
	}
	return "its stored manifest cannot be read; remove the stack and add it again"
}

func patchStack(c *cli.Context, name string, patch stacks.StackPatch) error {
	s, err := call[stacks.Stack](c.Context, http.MethodPatch, stackPath(name, ""), patch)
	if err != nil {
		return err
	}
	return printStack(c, *s)
}

func listStackField(cmd string, pick func(stacks.Stack) any, show func(stacks.Stack)) cli.ActionFunc {
	return func(c *cli.Context) error {
		if err := requireArgs(c, 1, "homelab stacks "+cmd+" list <stack>"); err != nil {
			return err
		}
		s, err := getStack(c, c.Args().First())
		if err != nil {
			return err
		}
		if jsonFlag(c) {
			return printJSON(pick(s))
		}
		show(s)
		return nil
	}
}

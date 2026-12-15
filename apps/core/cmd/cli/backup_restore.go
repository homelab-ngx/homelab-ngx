package main

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/backups"
)

var restorePoll = 2 * time.Second

func restoreCmd() *cli.Command {
	return &cli.Command{
		Name:      "restore",
		Usage:     "Restore one, several or all stacks from a restic destination (flags go before the destination)",
		ArgsUsage: "<destination>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "server", Usage: "server id or name in the repository (optional when only one server is present)"},
			&cli.StringSliceFlag{Name: "stack", Usage: "stack to restore, optionally pinning a snapshot as <stack>@<snapshot> (repeatable)"},
			&cli.BoolFlag{Name: "all", Usage: "restore all stacks of the selected server at their latest snapshot"},
			&cli.StringSliceFlag{Name: "target", Usage: "override a directory target as <stack>:<key>=<path> (repeatable)"},
			&cli.StringSliceFlag{Name: "skip", Usage: "skip restoring a directory as <stack>:<key> (repeatable)"},
			&cli.BoolFlag{Name: "restore-settings", Usage: "for installed stacks, also restore variables, links, added directories, and outbound access"},
			&cli.BoolFlag{Name: "restore-version", Usage: "for installed stacks, also restore the stack commit and nixpkgs revision"},
			&cli.BoolFlag{Name: "plan", Usage: "show the directory checklist, sizes, and compatibility checks without restoring"},
			&cli.BoolFlag{Name: "no-wait", Usage: "start the restore and return without waiting for it to finish"},
		},
		Action: func(c *cli.Context) error {
			if err := requireArgs(c, 1, "homelab backup restore [flags] <destination>"); err != nil {
				return err
			}
			all := c.Bool("all")
			stackFlags := c.StringSlice("stack")
			if !all && len(stackFlags) == 0 {
				return fmt.Errorf("pick at least one --stack <name[@snapshot]> or pass --all")
			}
			d, err := destinationByRef(c, c.Args().First())
			if err != nil {
				return err
			}
			if d.Kind != backups.KindRestic {
				return fmt.Errorf("destination %q (%s) cannot be restored; only restic destinations can be restored", d.Name, d.Kind)
			}
			serverID, err := resolveRestoreServerID(d, c.String("server"))
			if err != nil {
				return err
			}
			selections, err := parseRestoreStacks(stackFlags)
			if err != nil {
				return err
			}

			if c.Bool("plan") {
				plan, err := call[backups.RestorePlan](c.Context, http.MethodPost, destPath(d.Id, "/restore-plan"), backups.RestorePlanInput{
					ServerId:  serverID,
					AllStacks: all,
					Stacks:    selections,
				})
				if err != nil {
					return err
				}
				if jsonFlag(c) {
					return printJSON(plan)
				}
				return printRestorePlan(*plan)
			}

			overrides, err := parseRestoreFolderOverrides(c.StringSlice("target"), c.StringSlice("skip"))
			if err != nil {
				return err
			}
			restoreSettings := c.Bool("restore-settings")
			restoreVersion := c.Bool("restore-version")
			reqs := make([]backups.RestoreStackRequest, 0, len(selections))
			seen := map[string]bool{}
			for _, sel := range selections {
				seen[sel.Stack] = true
				reqs = append(reqs, backups.RestoreStackRequest{
					Stack:           sel.Stack,
					SnapshotId:      sel.SnapshotId,
					RestoreSettings: restoreSettings,
					RestoreVersion:  restoreVersion,
					Folders:         overrides[sel.Stack],
				})
			}
			// Carry folder overrides for stacks selected via --all too.
			for stackName, ovs := range overrides {
				if seen[stackName] {
					continue
				}
				if !all {
					return fmt.Errorf("directory override for %q does not match any --stack", stackName)
				}
				reqs = append(reqs, backups.RestoreStackRequest{
					Stack:   stackName,
					Folders: ovs,
				})
			}

			op, err := call[backups.BackupRestoreOperation](c.Context, http.MethodPost, destPath(d.Id, "/restore"), backups.RestoreStartInput{
				ServerId:  serverID,
				AllStacks: all,
				Stacks:    reqs,
			})
			if err != nil {
				return err
			}
			if c.Bool("no-wait") {
				return emit(c, op, fmt.Sprintf("Started restore %d from %s (%d stack(s)). Follow it: homelab backup restore-status %d --watch",
					op.Id, d.Name, len(op.Stacks), op.Id))
			}
			return followRestore(c, op.Id)
		},
	}
}

func restoreStatusCmd() *cli.Command {
	return &cli.Command{
		Name:      "restore-status",
		Usage:     "Show the status of a backup restore operation",
		ArgsUsage: "[id]",
		Flags:     []cli.Flag{&cli.BoolFlag{Name: "watch", Usage: "follow the restore until it finishes"}},
		Action: func(c *cli.Context) error {
			args, flags := argsAndBools(c, "watch")
			var id int64
			if len(args) > 1 {
				return fmt.Errorf("usage: homelab backup restore-status [id] [--watch]")
			}
			if len(args) == 1 {
				parsed, err := strconv.ParseInt(args[0], 10, 64)
				if err != nil || parsed <= 0 {
					return fmt.Errorf("invalid restore id %q", args[0])
				}
				id = parsed
			} else {
				list, err := call[[]backups.BackupRestoreOperation](c.Context, http.MethodGet, "/backup-restores", nil)
				if err != nil {
					return err
				}
				if len(*list) == 0 {
					if jsonFlag(c) {
						return printJSON(list)
					}
					fmt.Fprintln(os.Stdout, "No backup restore operations.")
					return nil
				}
				id = (*list)[0].Id
			}
			if flags["watch"] {
				return followRestore(c, id)
			}
			op, err := call[backups.BackupRestoreOperation](c.Context, http.MethodGet, fmt.Sprintf("/backup-restores/%d", id), nil)
			if err != nil {
				return err
			}
			if jsonFlag(c) {
				return printJSON(op)
			}
			return printRestoreOp(*op)
		},
	}
}

func restoreCancelCmd() *cli.Command {
	return &cli.Command{
		Name:      "restore-cancel",
		Usage:     "Stop a running backup restore operation",
		ArgsUsage: "<id>",
		Action: func(c *cli.Context) error {
			if err := requireArgs(c, 1, "homelab backup restore-cancel <id>"); err != nil {
				return err
			}
			id, err := strconv.ParseInt(c.Args().First(), 10, 64)
			if err != nil || id <= 0 {
				return fmt.Errorf("invalid restore id %q", c.Args().First())
			}
			if err := send(c.Context, http.MethodPost, fmt.Sprintf("/backup-restores/%d/cancel", id), nil); err != nil {
				return err
			}
			return emit(c, map[string]any{"cancelled": id}, fmt.Sprintf("Stopped restore %d", id))
		},
	}
}

func resolveRestoreServerID(d backups.Destination, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		if d.Summary != nil && len(d.Summary.Servers) == 1 {
			return d.Summary.Servers[0].ServerId, nil
		}
		return "", nil
	}
	if d.Summary != nil {
		for _, srv := range d.Summary.Servers {
			if srv.ServerId == ref {
				return srv.ServerId, nil
			}
		}
		var matches []string
		for _, srv := range d.Summary.Servers {
			if srv.ServerName == ref {
				matches = append(matches, srv.ServerId)
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			return "", fmt.Errorf("server name %q matches multiple servers in %s; pass the server id", ref, d.Name)
		}
	}
	return ref, nil
}

func parseRestoreStacks(raw []string) ([]backups.RestoreStackSelection, error) {
	out := make([]backups.RestoreStackSelection, 0, len(raw))
	seen := map[string]bool{}
	for _, entry := range raw {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		stack, snap, _ := strings.Cut(entry, "@")
		stack = strings.TrimSpace(stack)
		snap = strings.TrimSpace(snap)
		if stack == "" {
			return nil, fmt.Errorf("invalid --stack %q: expected <stack> or <stack>@<snapshot>", entry)
		}
		if seen[stack] {
			return nil, fmt.Errorf("stack %q listed more than once", stack)
		}
		seen[stack] = true
		out = append(out, backups.RestoreStackSelection{Stack: stack, SnapshotId: snap})
	}
	return out, nil
}

func parseRestoreFolderOverrides(targets, skips []string) (map[string][]backups.RestoreFolderOverride, error) {
	byStack := map[string]map[string]*backups.RestoreFolderOverride{}
	ensure := func(stack, key string) *backups.RestoreFolderOverride {
		if byStack[stack] == nil {
			byStack[stack] = map[string]*backups.RestoreFolderOverride{}
		}
		ov := byStack[stack][key]
		if ov == nil {
			ov = &backups.RestoreFolderOverride{Key: key}
			byStack[stack][key] = ov
		}
		return ov
	}
	for _, raw := range targets {
		left, targetPath, ok := strings.Cut(raw, "=")
		if !ok || strings.TrimSpace(targetPath) == "" {
			return nil, fmt.Errorf("invalid --target %q: expected <stack>:<key>=<path>", raw)
		}
		stack, key, ok := strings.Cut(left, ":")
		stack, key = strings.TrimSpace(stack), strings.TrimSpace(key)
		if !ok || stack == "" || key == "" {
			return nil, fmt.Errorf("invalid --target %q: expected <stack>:<key>=<path>", raw)
		}
		ensure(stack, key).Target = strings.TrimSpace(targetPath)
	}
	for _, raw := range skips {
		stack, key, ok := strings.Cut(raw, ":")
		stack, key = strings.TrimSpace(stack), strings.TrimSpace(key)
		if !ok || stack == "" || key == "" {
			return nil, fmt.Errorf("invalid --skip %q: expected <stack>:<key>", raw)
		}
		ensure(stack, key).Skip = true
	}
	out := make(map[string][]backups.RestoreFolderOverride, len(byStack))
	for stack, m := range byStack {
		for _, ov := range m {
			out[stack] = append(out[stack], *ov)
		}
	}
	return out, nil
}

func printRestorePlan(p backups.RestorePlan) error {
	fmt.Fprintf(os.Stdout, "Destination: %s\n", p.DestinationName)
	if p.ServerId != "" {
		fmt.Fprintf(os.Stdout, "Server: %s\n", p.ServerId)
	}
	if len(p.Arrays) > 0 {
		fmt.Fprintf(os.Stdout, "Mounted arrays: %s\n", strings.Join(p.Arrays, ", "))
	}
	for _, st := range p.Stacks {
		snap := st.ShortId
		if snap == "" {
			snap = st.SnapshotId
		}
		mode := "install"
		if st.Installed {
			mode = "installed"
		}
		fmt.Fprintf(os.Stdout, "\nStack %s (%s, snapshot %s, Live Extension %s)\n", st.Stack, mode, dash(snap), dash(st.CoreVersion))
		if st.Installed && st.NewerCommit {
			fmt.Fprintln(os.Stdout, "  Note: snapshot is from a newer commit than installed (pass --restore-version to restore it)")
		}
		if st.Error != "" {
			fmt.Fprintf(os.Stdout, "  Blocked: %s\n", st.Error)
		}
		if len(st.Folders) == 0 {
			fmt.Fprintln(os.Stdout, "  No data directories.")
			continue
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "  DIRECTORY\tKIND\tSIZE\tTARGET\tSTATUS")
		for _, f := range st.Folders {
			status := "ok"
			if f.MissingArray {
				status = "missing array " + f.MissingArrayPath
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\n", f.Key, f.Kind, fmtBytes(f.SizeBytes), dash(f.DefaultTarget), status)
		}
		_ = w.Flush()
	}
	return nil
}

func printRestoreOp(op backups.BackupRestoreOperation) error {
	fmt.Fprintf(os.Stdout, "Restore %d from %s: %s\n", op.Id, op.DestinationName, op.Result)
	if op.Error != "" {
		fmt.Fprintf(os.Stdout, "Error: %s\n", op.Error)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "STACK\tSNAPSHOT\tRESULT\tPHASE\tERROR")
	for _, st := range op.Stacks {
		snap := st.SnapshotId
		if len(snap) > 8 {
			snap = snap[:8]
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", st.Stack, dash(snap), st.Result, dash(string(st.Phase)), dash(st.Error))
	}
	return w.Flush()
}

func followRestore(c *cli.Context, id int64) error {
	lastLine := map[string]string{}
	for {
		op, err := call[backups.BackupRestoreOperation](c.Context, http.MethodGet, fmt.Sprintf("/backup-restores/%d", id), nil)
		if err != nil {
			return err
		}
		if !jsonFlag(c) {
			for _, st := range op.Stacks {
				line := restoreStackLine(st)
				if lastLine[st.Stack] != line {
					fmt.Fprintln(os.Stdout, line)
					lastLine[st.Stack] = line
				}
			}
		}
		if op.Result != backups.RestoreResultRunning {
			if jsonFlag(c) {
				if err := printJSON(op); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(os.Stdout, "Restore %d finished: %s\n", op.Id, op.Result)
			}
			if op.Result != backups.RestoreResultSuccess {
				if op.Error != "" {
					return fmt.Errorf("%s", op.Error)
				}
				return fmt.Errorf("restore %d ended with %s", op.Id, op.Result)
			}
			return nil
		}
		select {
		case <-c.Context.Done():
			return c.Context.Err()
		case <-time.After(restorePoll):
		}
	}
}

func restoreStackLine(st backups.BackupRestoreStackItem) string {
	switch st.Result {
	case backups.RestoreItemRunning:
		if st.Progress != nil && st.Progress.BytesTotal > 0 {
			pct := int(float64(st.Progress.BytesDone) * 100 / float64(st.Progress.BytesTotal))
			return fmt.Sprintf("%s: %s (%s, %s / %s, %d%%)",
				st.Stack, st.Phase, st.Progress.Folder, fmtBytes(st.Progress.BytesDone), fmtBytes(st.Progress.BytesTotal), pct)
		}
		return fmt.Sprintf("%s: %s", st.Stack, st.Phase)
	case backups.RestoreItemFailure:
		return fmt.Sprintf("%s: failed (%s)", st.Stack, st.Error)
	case backups.RestoreItemSuccess:
		if st.PreviousCopyPath != "" {
			return fmt.Sprintf("%s: success (previous copy kept at %s)", st.Stack, st.PreviousCopyPath)
		}
		return fmt.Sprintf("%s: %s", st.Stack, st.Result)
	default:
		return fmt.Sprintf("%s: %s", st.Stack, st.Result)
	}
}

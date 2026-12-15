package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/backups"
)

// backupID resolves a backup given by name or id.
func backupID(c *cli.Context, ref string) (int64, error) {
	list, err := call[[]backups.Backup](c.Context, http.MethodGet, "/backups", nil)
	if err != nil {
		return 0, err
	}
	for _, b := range *list {
		if b.Name == ref || strconv.FormatInt(b.Id, 10) == ref {
			return b.Id, nil
		}
	}
	return 0, fmt.Errorf("no backup named %q (see: homelab backup status)", ref)
}

// destinationByRef resolves a destination given by name or id.
func destinationByRef(c *cli.Context, ref string) (backups.Destination, error) {
	list, err := call[[]backups.Destination](c.Context, http.MethodGet, "/backup-destinations", nil)
	if err != nil {
		return backups.Destination{}, err
	}
	for _, d := range *list {
		if d.Name == ref || strconv.FormatInt(d.Id, 10) == ref {
			return d, nil
		}
	}
	return backups.Destination{}, fmt.Errorf("no destination named %q (see: homelab backup dest list)", ref)
}

func backupPath(id int64, suffix string) string { return fmt.Sprintf("/backups/%d%s", id, suffix) }
func destPath(id int64, suffix string) string {
	return fmt.Sprintf("/backup-destinations/%d%s", id, suffix)
}

var destCheckPoll = 2 * time.Second

func backupCmd() *cli.Command {
	// one resolves the first argument to a backup and calls fn with its id.
	one := func(usage string, fn func(c *cli.Context, id int64, ref string) error) cli.ActionFunc {
		return func(c *cli.Context) error {
			if err := requireArgs(c, 1, usage); err != nil {
				return err
			}
			id, err := backupID(c, c.Args().First())
			if err != nil {
				return err
			}
			return fn(c, id, c.Args().First())
		}
	}
	enabledAction := func(enabled bool) cli.ActionFunc {
		verb := "Enabled"
		if !enabled {
			verb = "Disabled"
		}
		return one("homelab backup "+strings.ToLower(verb[:len(verb)-1])+" <backup>", func(c *cli.Context, id int64, ref string) error {
			b, err := call[backups.Backup](c.Context, http.MethodPatch, backupPath(id, ""), backups.BackupPatch{Enabled: &enabled})
			if err != nil {
				return err
			}
			return emit(c, b, verb+" backup "+ref)
		})
	}
	return &cli.Command{
		Name:  "backup",
		Usage: "Run and inspect backups and their destinations",
		Subcommands: []*cli.Command{
			{
				Name:  "status",
				Usage: "List the backups with their last and next run",
				Action: func(c *cli.Context) error {
					list, err := call[[]backups.Backup](c.Context, http.MethodGet, "/backups", nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) || len(*list) == 0 {
						return printJSON(list)
					}
					w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
					fmt.Fprintln(w, "NAME\tENABLED\tSCHEDULE\tLAST RESULT\tLAST RUN\tNEXT RUN")
					for _, b := range *list {
						result, last := "-", "-"
						if b.LastRun != nil {
							result, last = string(b.LastRun.Result), b.LastRun.StartedAt.Local().Format(time.RFC3339)
						}
						if b.Overdue {
							result += " (overdue)"
						}
						fmt.Fprintf(w, "%s\t%v\t%s\t%s\t%s\t%s\n", b.Name, b.Enabled, dash(b.Schedule), result, last, fmtTime(b.NextRun))
					}
					return w.Flush()
				},
			},
			{Name: "show", Usage: "Show one backup: sources, destinations, settings", ArgsUsage: "<backup>",
				Action: one("homelab backup show <backup>", func(c *cli.Context, id int64, _ string) error {
					b, err := call[backups.Backup](c.Context, http.MethodGet, backupPath(id, ""), nil)
					if err != nil {
						return err
					}
					return printJSON(b)
				})},
			{
				Name: "add", Usage: "Create a backup (flags go before the name)", ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "schedule", Usage: "5-field cron expression; empty runs manually only"},
					&cli.BoolFlag{Name: "disabled", Usage: "create the backup disabled"},
					&cli.StringSliceFlag{Name: "dest", Usage: "destination name or id (repeatable)"},
					&cli.StringSliceFlag{Name: "stack", Usage: "include a stack (repeatable)"},
					&cli.StringSliceFlag{Name: "skip-folder", Usage: "skip a recommended directory of an included stack as <stack>:<key> (repeatable)"},
					&cli.StringSliceFlag{Name: "path", Usage: "include a custom host directory (repeatable)"},
					&cli.BoolFlag{Name: "server", Usage: "include Server Settings"},
					&cli.StringFlag{Name: "bwlimit", Usage: "upload limit, e.g. 4M"},
					&cli.IntFlag{Name: "transfers", Usage: "parallel transfers; 0 keeps the tool's default"},
					&cli.StringFlag{Name: "healthcheck", Usage: "healthcheck ping URL or check id"},
				},
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab backup add [flags] <name>"); err != nil {
						return err
					}
					destIDs, err := resolveDestIDs(c, c.StringSlice("dest"))
					if err != nil {
						return err
					}
					sources, err := buildSourcesFromFlags(c.Bool("server"), c.StringSlice("stack"), c.StringSlice("skip-folder"), c.StringSlice("path"))
					if err != nil {
						return err
					}
					enabled := !c.Bool("disabled")
					in := backups.BackupInput{
						Name:           c.Args().First(),
						Enabled:        &enabled,
						Schedule:       c.String("schedule"),
						Bwlimit:        c.String("bwlimit"),
						Transfers:      c.Int("transfers"),
						HealthcheckUrl: c.String("healthcheck"),
						Sources:        sources,
						DestinationIds: destIDs,
					}
					b, err := call[backups.Backup](c.Context, http.MethodPost, "/backups", in)
					if err != nil {
						return err
					}
					return emit(c, b, "Created backup "+b.Name)
				},
			},
			{
				Name: "set", Usage: "Change a backup's settings, destinations or sources (flags go before the name)", ArgsUsage: "<backup>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "name", Usage: "rename the backup"},
					&cli.StringFlag{Name: "schedule", Usage: "5-field cron expression; empty runs manually only"},
					&cli.StringSliceFlag{Name: "dest", Usage: "replace destinations with these names or ids (repeatable)"},
					&cli.StringSliceFlag{Name: "add-stack", Usage: "add a stack source (repeatable)"},
					&cli.StringSliceFlag{Name: "rm-stack", Usage: "remove a stack source (repeatable)"},
					&cli.StringSliceFlag{Name: "skip-folder", Usage: "skip a recommended directory as <stack>:<key> (repeatable)"},
					&cli.StringSliceFlag{Name: "unskip-folder", Usage: "stop skipping a recommended directory as <stack>:<key> (repeatable)"},
					&cli.StringSliceFlag{Name: "add-path", Usage: "add a custom host directory (repeatable)"},
					&cli.StringSliceFlag{Name: "rm-path", Usage: "remove a custom host directory (repeatable)"},
					&cli.BoolFlag{Name: "server", Usage: "include (--server) or remove (--server=false) Server Settings"},
					&cli.StringFlag{Name: "bwlimit", Usage: "upload limit, e.g. 4M"},
					&cli.IntFlag{Name: "transfers", Usage: "parallel transfers; 0 keeps the tool's default"},
					&cli.StringFlag{Name: "healthcheck", Usage: "healthcheck ping URL or check id"},
				},
				Action: one("homelab backup set [flags] <backup>", func(c *cli.Context, id int64, _ string) error {
					var patch backups.BackupPatch
					if c.IsSet("name") {
						v := c.String("name")
						patch.Name = &v
					}
					if c.IsSet("schedule") {
						v := c.String("schedule")
						patch.Schedule = &v
					}
					if c.IsSet("bwlimit") {
						v := c.String("bwlimit")
						patch.Bwlimit = &v
					}
					if c.IsSet("transfers") {
						v := c.Int("transfers")
						patch.Transfers = &v
					}
					if c.IsSet("healthcheck") {
						v := c.String("healthcheck")
						patch.HealthcheckUrl = &v
					}
					if c.IsSet("dest") {
						destIDs, err := resolveDestIDs(c, c.StringSlice("dest"))
						if err != nil {
							return err
						}
						patch.DestinationIds = &destIDs
					}
					editSources := c.IsSet("add-stack") || c.IsSet("rm-stack") ||
						c.IsSet("skip-folder") || c.IsSet("unskip-folder") ||
						c.IsSet("add-path") || c.IsSet("rm-path") || c.IsSet("server")
					if editSources {
						cur, err := call[backups.Backup](c.Context, http.MethodGet, backupPath(id, ""), nil)
						if err != nil {
							return err
						}
						var serverOpt *bool
						if c.IsSet("server") {
							v := c.Bool("server")
							serverOpt = &v
						}
						next, err := applySourceEdits(cur.Sources, sourceEdits{
							addStacks:     c.StringSlice("add-stack"),
							rmStacks:      c.StringSlice("rm-stack"),
							skipFolders:   c.StringSlice("skip-folder"),
							unskipFolders: c.StringSlice("unskip-folder"),
							addPaths:      c.StringSlice("add-path"),
							rmPaths:       c.StringSlice("rm-path"),
							server:        serverOpt,
						})
						if err != nil {
							return err
						}
						patch.Sources = &next
					}
					b, err := call[backups.Backup](c.Context, http.MethodPatch, backupPath(id, ""), patch)
					if err != nil {
						return err
					}
					return emit(c, b, "Updated backup "+b.Name)
				}),
			},
			{Name: "rm", Usage: "Delete a backup configuration; existing snapshots and copies at destinations are retained", ArgsUsage: "<backup>",
				Action: one("homelab backup rm <backup>", func(c *cli.Context, id int64, ref string) error {
					if err := send(c.Context, http.MethodDelete, backupPath(id, ""), nil); err != nil {
						return err
					}
					return emit(c, nil, "Deleted backup "+ref)
				})},
			{Name: "run", Usage: "Start a backup now", ArgsUsage: "<backup>",
				Action: one("homelab backup run <backup>", func(c *cli.Context, id int64, ref string) error {
					started, err := call[backups.BackupRunStarted](c.Context, http.MethodPost, backupPath(id, "/run"), nil)
					if err != nil {
						return err
					}
					if started.RunId == 0 && started.JobId != nil {
						return emit(c, started, fmt.Sprintf("Queued backup %s (job %d). Follow it: homelab jobs follow %d",
							ref, *started.JobId, *started.JobId))
					}
					return emit(c, started, fmt.Sprintf("Started backup %s (run %d). Follow it: homelab backup run-show %d --watch",
						ref, started.RunId, started.RunId))
				})},
			{Name: "cancel", Usage: "Stop a running backup or preview; files already copied at the destination are retained", ArgsUsage: "<backup>",
				Action: one("homelab backup cancel <backup>", func(c *cli.Context, id int64, ref string) error {
					if err := send(c.Context, http.MethodPost, backupPath(id, "/cancel"), nil); err != nil {
						return err
					}
					return emit(c, map[string]any{"cancelled": ref}, "Stopped backup "+ref)
				})},
			{Name: "preview", Usage: "Compare a backup with its destinations and copy nothing (S3 only)", ArgsUsage: "<backup>",
				Action: one("homelab backup preview <backup>", func(c *cli.Context, id int64, ref string) error {
					if err := send(c.Context, http.MethodPost, backupPath(id, "/preview"), nil); err != nil {
						return err
					}
					return emit(c, map[string]any{"previewing": ref},
						fmt.Sprintf("Started a preview of %s. Follow it: homelab backup preview-show %s --watch", ref, ref))
				})},
			{
				Name: "preview-show", Usage: "Show a backup's newest preview: what a run would do per directory", ArgsUsage: "<backup>",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "watch", Usage: "follow the preview until it ends"}},
				Action: func(c *cli.Context) error {
					args, flags := argsAndBools(c, "watch")
					if len(args) < 1 {
						return fmt.Errorf("usage: homelab backup preview-show <backup> [--watch]")
					}
					id, err := backupID(c, args[0])
					if err != nil {
						return err
					}
					for {
						p, err := call[backups.BackupPreview](c.Context, http.MethodGet, backupPath(id, "/preview"), nil)
						if err != nil {
							return err
						}
						if !flags["watch"] || p.Result != backups.BackupRunResultRunning {
							if jsonFlag(c) {
								return printJSON(p)
							}
							return printPreview(args[0], *p)
						}
						if !jsonFlag(c) {
							fmt.Fprintln(os.Stdout, previewLine(*p))
						}
						select {
						case <-c.Context.Done():
							return c.Context.Err()
						case <-time.After(3 * time.Second):
						}
					}
				},
			},
			{Name: "enable", Usage: "Enable a backup", ArgsUsage: "<backup>", Action: enabledAction(true)},
			{Name: "disable", Usage: "Disable a backup", ArgsUsage: "<backup>", Action: enabledAction(false)},
			{Name: "logs", Usage: "Show the recent journal lines of a backup's runs", ArgsUsage: "<backup>",
				Action: one("homelab backup logs <backup>", func(c *cli.Context, id int64, _ string) error {
					logs, err := call[backups.Logs](c.Context, http.MethodGet, backupPath(id, "/logs"), nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(logs)
					}
					fmt.Fprintln(os.Stdout, logs.Logs)
					return nil
				})},
			{Name: "runs", Usage: "List a backup's runs, newest first", ArgsUsage: "<backup>",
				Flags: []cli.Flag{&cli.IntFlag{Name: "limit", Value: 20, Usage: "how many runs"}},
				Action: one("homelab backup runs <backup>", func(c *cli.Context, id int64, _ string) error {
					runs, err := call[[]backups.BackupRun](c.Context, http.MethodGet,
						backupPath(id, "/runs?limit="+strconv.Itoa(c.Int("limit"))), nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) || len(*runs) == 0 {
						return printJSON(runs)
					}
					w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
					fmt.Fprintln(w, "RUN\tSTARTED\tTOOK\tRESULT\tFILES\tSIZE\tERROR")
					for _, r := range *runs {
						fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\t%s\t%s\n", r.Id, r.StartedAt.Local().Format(time.RFC3339),
							took(r.StartedAt, r.FinishedAt), r.Result, r.Files, fmtBytes(r.Bytes), r.Error)
					}
					return w.Flush()
				})},
			{
				Name: "run-show", Usage: "Show one run: its result per destination and directory", ArgsUsage: "<run>",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "watch", Usage: "follow the run until it ends"}},
				Action: func(c *cli.Context) error {
					args, flags := argsAndBools(c, "watch")
					if len(args) < 1 {
						return fmt.Errorf("usage: homelab backup run-show <run> [--watch]")
					}
					runID, err := strconv.ParseInt(args[0], 10, 64)
					if err != nil {
						return fmt.Errorf("a run is a number (see: homelab backup runs <backup>)")
					}
					for {
						d, err := call[backups.BackupRunDetail](c.Context, http.MethodGet, fmt.Sprintf("/backup-runs/%d", runID), nil)
						if err != nil {
							return err
						}
						running := d.Result == backups.BackupRunResultRunning
						if !flags["watch"] || !running {
							if jsonFlag(c) {
								return printJSON(d)
							}
							return printRun(*d)
						}
						if !jsonFlag(c) {
							fmt.Fprintln(os.Stdout, progressLine(*d))
						}
						select {
						case <-c.Context.Done():
							return c.Context.Err()
						case <-time.After(3 * time.Second):
						}
					}
				},
			},
			{
				Name:  "coverage",
				Usage: "List every installed stack and the backups that include it",
				Action: func(c *cli.Context) error {
					cov, err := call[backups.Coverage](c.Context, http.MethodGet, "/backup-coverage", nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) || len(cov.Stacks) == 0 {
						return printJSON(cov)
					}
					w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
					fmt.Fprintln(w, "STACK\tSTATE\tBACKED UP BY\tDIRECTORIES")
					for _, st := range cov.Stacks {
						state := "stopped"
						if st.Running {
							state = "running"
						}
						by := "not backed up"
						if len(st.CoveredBy) > 0 {
							by = strings.Join(st.CoveredBy, ", ")
						} else if st.Ignored {
							by = "ignored"
						}
						labels := make([]string, 0, len(st.Folders))
						for _, f := range st.Folders {
							labels = append(labels, f.Label)
						}
						fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", st.Stack, state, by, dash(strings.Join(labels, ", ")))
					}
					return w.Flush()
				},
			},
			browseCmd(),
			restoreSettingsCmd(),
			destCmd(),
			restoreCmd(),
			restoreStatusCmd(),
			restoreCancelCmd(),
		},
	}
}

func destCmd() *cli.Command {
	settings := []cli.Flag{
		&cli.StringFlag{Name: "name", Usage: "rename the destination"},
		&cli.StringFlag{Name: "endpoint", Usage: "s3: the provider's endpoint URL"},
		&cli.StringFlag{Name: "region", Usage: "s3: region"},
		&cli.StringFlag{Name: "bucket", Usage: "s3: bucket"},
		&cli.StringFlag{Name: "prefix", Usage: "s3: directory prefix inside the bucket"},
		&cli.StringFlag{Name: "access-key-id", Usage: "s3: access key id"},
		&cli.StringFlag{Name: "repository", Usage: "restic: the repository"},
		&cli.BoolFlag{Name: "delete-removed", Usage: "s3: also remove files that are gone on the host"},
		&cli.IntFlag{Name: "keep-daily", Usage: "restic: daily snapshots to keep"},
		&cli.IntFlag{Name: "keep-weekly", Usage: "restic: weekly snapshots to keep"},
		&cli.IntFlag{Name: "keep-monthly", Usage: "restic: monthly snapshots to keep"},
		&cli.IntFlag{Name: "keep-yearly", Usage: "restic: yearly snapshots to keep"},
		&cli.BoolFlag{Name: "value-stdin", Usage: "read the secret from stdin: s3 the secret access key; " +
			"restic KEY=value lines (a recovery kit or RESTIC_PASSWORD + backend credentials; with --new, a RESTIC_PASSWORD line " +
			"chooses the new repository's password, else the server generates one)"},
	}
	// overlay applies the flags that were given onto in.
	overlay := func(c *cli.Context, in *backups.DestinationInput) error {
		if c.IsSet("name") {
			in.Name = c.String("name")
		}
		if c.IsSet("delete-removed") {
			in.DeleteRemoved = c.Bool("delete-removed")
		}
		for flag, dst := range map[string]*int{
			"keep-daily": &in.Keep.Daily, "keep-weekly": &in.Keep.Weekly,
			"keep-monthly": &in.Keep.Monthly, "keep-yearly": &in.Keep.Yearly,
		} {
			if c.IsSet(flag) {
				*dst = c.Int(flag)
			}
		}
		secret := ""
		if c.Bool("value-stdin") {
			b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			if err != nil {
				return err
			}
			secret = string(b)
		}
		switch in.Kind {
		case backups.KindS3:
			if in.S3 == nil {
				in.S3 = &backups.S3Input{}
			}
			for flag, dst := range map[string]*string{
				"endpoint": &in.S3.Endpoint, "region": &in.S3.Region, "bucket": &in.S3.Bucket,
				"prefix": &in.S3.Prefix, "access-key-id": &in.S3.AccessKeyId,
			} {
				if c.IsSet(flag) {
					*dst = c.String(flag)
				}
			}
			in.S3.SecretAccessKey = strings.TrimSpace(secret)
		case backups.KindRestic:
			if in.Restic == nil {
				in.Restic = &backups.ResticInput{}
			}
			if c.IsSet("repository") {
				in.Restic.Repository = c.String("repository")
			}
			if secret != "" {
				env := map[string]string{}
				sc := bufio.NewScanner(strings.NewReader(secret))
				for sc.Scan() {
					line := strings.TrimSpace(sc.Text())
					if line == "" || strings.HasPrefix(line, "#") {
						continue
					}
					k, v, ok := strings.Cut(line, "=")
					if !ok {
						return fmt.Errorf("stdin: expected KEY=value lines")
					}
					switch k {
					case "RESTIC_REPOSITORY":
						if in.Restic.Repository == "" {
							in.Restic.Repository = v
						}
					case "RESTIC_PASSWORD":
						in.Restic.Password = v
					default:
						env[k] = v
					}
				}
				in.Restic.Env = &env
			}
		default:
			return fmt.Errorf("--kind is restic or s3")
		}
		return nil
	}
	one := func(usage string, fn func(c *cli.Context, d backups.Destination) error) cli.ActionFunc {
		return func(c *cli.Context) error {
			if err := requireArgs(c, 1, usage); err != nil {
				return err
			}
			d, err := destinationByRef(c, c.Args().First())
			if err != nil {
				return err
			}
			return fn(c, d)
		}
	}
	return &cli.Command{
		Name:  "dest",
		Usage: "Manage backup destinations",
		Subcommands: []*cli.Command{
			{
				Name:  "list",
				Usage: "List the destinations",
				Action: func(c *cli.Context) error {
					list, err := call[[]backups.Destination](c.Context, http.MethodGet, "/backup-destinations", nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) || len(*list) == 0 {
						return printJSON(list)
					}
					w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
					fmt.Fprintln(w, "NAME\tKIND\tWHERE\tSUMMARY\tLAST CHECK\tUSED BY")
					for _, d := range *list {
						fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", d.Name, destKindLabel(d.Kind), destWhere(d), destSummaryOneLine(d), destLastCheck(d), dash(strings.Join(d.UsedBy, ", ")))
					}
					return w.Flush()
				},
			},
			{
				Name: "add", Usage: "Add a destination (flags go before the name)", ArgsUsage: "<name>",
				Flags: append([]cli.Flag{
					&cli.StringFlag{Name: "kind", Value: "restic", Usage: "restic or s3 (s3 cannot be restored)"},
					&cli.BoolFlag{Name: "new", Usage: "restic: initialize a new empty repository (format 2)"},
					&cli.BoolFlag{Name: "existing", Usage: "restic: add an existing homelab-ngx backup repository"},
					&cli.BoolFlag{Name: "yes", Usage: "save an existing repository without prompting after showing its summary"},
					&cli.StringFlag{Name: "kit-out", Usage: "restic --new: write the recovery kit to this file (mode 0600)"},
				}, settings[1:]...),
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab backup dest add [--new|--existing] [--kind restic|s3] [flags] <name>"); err != nil {
						return err
					}
					in := backups.DestinationInput{Name: c.Args().First(), Kind: backups.DestinationKind(c.String("kind"))}
					if err := overlay(c, &in); err != nil {
						return err
					}
					switch in.Kind {
					case backups.KindRestic:
						isNew, isExisting := c.Bool("new"), c.Bool("existing")
						if isNew == isExisting {
							return fmt.Errorf("pass either --new or --existing for a restic destination")
						}
						if isNew {
							in.Restic.Intent = backups.IntentNew
						} else {
							in.Restic.Intent = backups.IntentExisting
						}
					case backups.KindS3:
						if c.Bool("new") || c.Bool("existing") {
							return fmt.Errorf("--new and --existing apply to restic destinations only (s3 cannot be restored)")
						}
					}
					if in.Kind == backups.KindRestic && in.Restic.Intent == backups.IntentExisting {
						probe, err := call[backups.DestinationProbe](c.Context, http.MethodPost, "/backup-destinations/probe",
							backups.DestinationProbeInput{Kind: backups.KindRestic, Restic: in.Restic})
						if err != nil {
							return err
						}
						if !probe.Ok {
							return fmt.Errorf("%s", probe.Detail)
						}
						if !jsonFlag(c) && probe.Summary != nil {
							fmt.Fprintf(os.Stdout, "Found backups in %s:\n", in.Restic.Repository)
							for _, srv := range probe.Summary.Servers {
								fmt.Fprintf(os.Stdout, "  %s\n", formatServerSummary(srv, time.Now()))
							}
							if !c.Bool("yes") && !c.Bool("value-stdin") && stdinIsTTY() {
								fmt.Fprintf(os.Stdout, "Add destination %q? [y/N]: ", in.Name)
								line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
								ans := strings.ToLower(strings.TrimSpace(line))
								if ans != "y" && ans != "yes" {
									return fmt.Errorf("canceled")
								}
							}
						}
					}
					created, err := call[backups.DestinationCreated](c.Context, http.MethodPost, "/backup-destinations", in)
					if err != nil {
						return err
					}
					kit := created.RecoveryKit
					if kitOut := c.String("kit-out"); kitOut != "" && kit != "" {
						if err := os.WriteFile(kitOut, []byte(kit), 0o600); err != nil {
							return fmt.Errorf("destination %s was added, but writing recovery kit to %s failed: %w", in.Name, kitOut, err)
						}
					}
					human := "Added destination " + in.Name
					if in.Kind == backups.KindS3 {
						human += " (s3, cannot be restored)"
					}
					if kit != "" {
						if kitOut := c.String("kit-out"); kitOut != "" {
							human += "\n\nRecovery kit saved to " + kitOut
						} else {
							human += "\n\nRecovery kit (save somewhere off this host):\n\n" + strings.TrimRight(kit, "\n")
						}
						human += "\n\nThen confirm it: homelab backup dest confirm " + in.Name
					} else if created.GeneratedPassword != "" {
						human += "\n\nRepository password (shown once, save it somewhere off this host):\n\n  " + created.GeneratedPassword +
							"\n\nThen confirm it: homelab backup dest confirm " + in.Name
					}
					return emit(c, created, human)
				},
			},
			{
				Name: "set", Usage: "Change a destination's settings; what is not given stays (flags go before the name)", ArgsUsage: "<destination>",
				Flags: settings,
				Action: one("homelab backup dest set [flags] <destination>", func(c *cli.Context, d backups.Destination) error {
					in := backups.DestinationInput{Name: d.Name, Kind: d.Kind, DeleteRemoved: d.DeleteRemoved, Keep: d.Keep}
					if d.S3 != nil {
						in.S3 = &backups.S3Input{Endpoint: d.S3.Endpoint, Region: d.S3.Region, Bucket: d.S3.Bucket,
							Prefix: d.S3.Prefix, AccessKeyId: d.S3.AccessKeyId}
					}
					if d.Restic != nil {
						in.Restic = &backups.ResticInput{Repository: d.Restic.Repository}
					}
					if err := overlay(c, &in); err != nil {
						return err
					}
					if in.Restic != nil && in.Restic.Password != "" {
						return fmt.Errorf("leave RESTIC_PASSWORD out; change a repository's password with: homelab backup dest password %s", d.Name)
					}
					out, err := call[backups.Destination](c.Context, http.MethodPut, destPath(d.Id, ""), in)
					if err != nil {
						return err
					}
					return emit(c, out, "Updated destination "+out.Name)
				}),
			},
			{Name: "rm", Usage: "Remove an unused destination; existing snapshots and copies there are retained", ArgsUsage: "<destination>",
				Action: one("homelab backup dest rm <destination>", func(c *cli.Context, d backups.Destination) error {
					if err := send(c.Context, http.MethodDelete, destPath(d.Id, ""), nil); err != nil {
						return err
					}
					return emit(c, nil, "Removed destination "+d.Name)
				})},
			{Name: "test", Usage: "Try a destination without copying anything", ArgsUsage: "<destination>",
				Action: one("homelab backup dest test <destination>", func(c *cli.Context, d backups.Destination) error {
					res, err := call[backups.DestinationTest](c.Context, http.MethodPost, destPath(d.Id, "/test"), nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(res)
					}
					if !res.Ok {
						return fmt.Errorf("%s did not answer: %s", d.Name, res.Detail)
					}
					fmt.Fprintln(os.Stdout, res.Detail)
					return nil
				})},
			{
				Name: "check", Usage: "Verify a restic destination's repository (reads 5% of its data)", ArgsUsage: "<destination>",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "no-wait", Usage: "start the check and return without waiting for it to finish"}},
				Action: func(c *cli.Context) error {
					args, flags := argsAndBools(c, "no-wait")
					if len(args) < 1 {
						return fmt.Errorf("usage: homelab backup dest check <destination> [--no-wait]")
					}
					d, err := destinationByRef(c, args[0])
					if err != nil {
						return err
					}
					started, err := call[backups.DestinationCheck](c.Context, http.MethodPost, destPath(d.Id, "/check"), nil)
					if err != nil {
						return err
					}
					if flags["no-wait"] {
						return emit(c, started, fmt.Sprintf("Started repository check of %s.", d.Name))
					}
					return followDestCheck(c, d.Id, d.Name, started.StartedAt)
				},
			},
			{Name: "refresh", Usage: "Refresh a restic destination's cached per-server backup summary", ArgsUsage: "<destination>",
				Action: one("homelab backup dest refresh <destination>", func(c *cli.Context, d backups.Destination) error {
					out, err := call[backups.Destination](c.Context, http.MethodPost, destPath(d.Id, "/refresh"), nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(out)
					}
					if out.Summary == nil || len(out.Summary.Servers) == 0 {
						fmt.Fprintf(os.Stdout, "%s holds no homelab-ngx backups yet.\n", out.Name)
						return nil
					}
					for _, srv := range out.Summary.Servers {
						fmt.Fprintln(os.Stdout, formatServerSummary(srv, time.Now()))
					}
					return nil
				})},
			{Name: "confirm", Usage: "Confirm a restic repository's recovery kit is saved, so runs may use it", ArgsUsage: "<destination>",
				Action: one("homelab backup dest confirm <destination>", func(c *cli.Context, d backups.Destination) error {
					out, err := call[backups.Destination](c.Context, http.MethodPost, destPath(d.Id, "/confirm-password"), nil)
					if err != nil {
						return err
					}
					return emit(c, out, "Confirmed. Backups can now use "+d.Name)
				})},
			{
				Name: "password", ArgsUsage: "<destination>",
				Usage: "Give a restic repository a new password (flags go before the name). " +
					"Adds a restic key for it; the old key stays, so old recovery kits still work",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "password-stdin", Usage: "read the new password from stdin (one line); without it the server generates one"},
					&cli.StringFlag{Name: "kit-out", Usage: "write the new recovery kit to this file (mode 0600)"},
				},
				Action: one("homelab backup dest password [--password-stdin] [--kit-out <file>] <destination>", func(c *cli.Context, d backups.Destination) error {
					if d.Kind != backups.KindRestic {
						return fmt.Errorf("%s is not a restic destination; only a restic destination has a password", d.Name)
					}
					req := backups.PasswordChangeRequest{Confirm: d.Name}
					if c.Bool("password-stdin") {
						line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadString('\n')
						if err != nil && err != io.EOF {
							return err
						}
						req.Password = strings.TrimRight(line, "\r\n")
						if req.Password == "" {
							return fmt.Errorf("stdin: no password; leave out --password-stdin to have the server generate one")
						}
					}
					out, err := call[backups.DestinationPasswordChanged](c.Context, http.MethodPost, destPath(d.Id, "/change-password"), req)
					if err != nil {
						return err
					}
					kitOut := c.String("kit-out")
					if kitOut != "" {
						if err := os.WriteFile(kitOut, []byte(out.RecoveryKit), 0o600); err != nil {
							return fmt.Errorf("the password of %s was changed, but writing the recovery kit to %s failed: %w "+
								"(print it with: homelab backup dest reveal --kit %s)", d.Name, kitOut, err, d.Name)
						}
					}
					human := "Changed the password of " + d.Name + ". The old password still opens the repository."
					if kitOut != "" {
						human += "\n\nNew recovery kit saved to " + kitOut
					} else {
						human += "\n\nNew recovery kit (save somewhere off this host):\n\n" + strings.TrimRight(out.RecoveryKit, "\n")
					}
					return emit(c, out, human)
				}),
			},
			{Name: "reveal", Usage: "Print a restic repository's password (or --kit for the full recovery kit)", ArgsUsage: "<destination>",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "kit", Usage: "print the full recovery kit file"}},
				Action: func(c *cli.Context) error {
					args, flags := argsAndBools(c, "kit")
					if len(args) < 1 {
						return fmt.Errorf("usage: homelab backup dest reveal <destination> [--kit]")
					}
					d, err := destinationByRef(c, args[0])
					if err != nil {
						return err
					}
					out, err := call[backups.DestinationPassword](c.Context, http.MethodPost, destPath(d.Id, "/reveal-password"),
						backups.RevealRequest{Confirm: d.Name})
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(out)
					}
					if flags["kit"] {
						fmt.Fprint(os.Stdout, out.RecoveryKit)
						return nil
					}
					fmt.Fprintln(os.Stdout, out.Password)
					return nil
				}},
		},
	}
}

func destLastCheck(d backups.Destination) string {
	if d.LastCheck == nil {
		return "-"
	}
	if d.LastCheck.Result == backups.DestinationCheckRunning {
		return string(d.LastCheck.Result)
	}
	at := d.LastCheck.StartedAt
	if d.LastCheck.FinishedAt != nil {
		at = *d.LastCheck.FinishedAt
	}
	return fmt.Sprintf("%s (%s)", d.LastCheck.Result, at.Local().Format(time.RFC3339))
}

func followDestCheck(c *cli.Context, id int64, name string, started time.Time) error {
	for {
		select {
		case <-c.Context.Done():
			return c.Context.Err()
		case <-time.After(destCheckPoll):
		}
		d, err := destinationByRef(c, strconv.FormatInt(id, 10))
		if err != nil {
			return err
		}
		chk := d.LastCheck
		if chk == nil || !chk.StartedAt.Equal(started) {
			return fmt.Errorf("lost track of the repository check of %s", name)
		}
		if chk.Result == backups.DestinationCheckRunning {
			continue
		}
		if jsonFlag(c) {
			if err := printJSON(chk); err != nil {
				return err
			}
		}
		if chk.Result != backups.DestinationCheckSuccess {
			if chk.Error != "" {
				return fmt.Errorf("%s check %s: %s", name, chk.Result, chk.Error)
			}
			return fmt.Errorf("%s check %s", name, chk.Result)
		}
		if !jsonFlag(c) {
			fmt.Fprintf(os.Stdout, "Repository check of %s passed (took %s).\n", name, took(chk.StartedAt, chk.FinishedAt))
		}
		return nil
	}
}

func destKindLabel(kind backups.DestinationKind) string {
	if kind == backups.KindS3 {
		return "s3 (cannot be restored)"
	}
	return string(kind)
}

func formatServerSummary(s backups.DestinationServerSummary, now time.Time) string {
	stacks := fmt.Sprintf("%d stacks", s.Stacks)
	if s.Stacks == 1 {
		stacks = "1 stack"
	}
	parts := []string{
		fmt.Sprintf("%s: %s", s.ServerName, stacks),
		"last backup " + relAge(s.LastBackup, now),
	}
	if s.CoreVersion != "" {
		parts = append(parts, "Live Extension "+s.CoreVersion)
	}
	return strings.Join(parts, ", ")
}

func destSummaryOneLine(d backups.Destination) string {
	if d.Summary == nil || len(d.Summary.Servers) == 0 {
		return "-"
	}
	now := time.Now()
	parts := make([]string, 0, len(d.Summary.Servers))
	for _, s := range d.Summary.Servers {
		parts = append(parts, formatServerSummary(s, now))
	}
	return strings.Join(parts, "; ")
}

func relAge(t, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	if d < 0 {
		return t.Local().Format(time.RFC3339)
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		m := int(d / time.Minute)
		if m == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", m)
	case d < 24*time.Hour:
		h := int(d / time.Hour)
		if h == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", h)
	default:
		days := int(d / (24 * time.Hour))
		if days == 1 {
			return "1 day ago"
		}
		return fmt.Sprintf("%d days ago", days)
	}
}

func stdinIsTTY() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

func destWhere(d backups.Destination) string {
	switch {
	case d.S3 != nil:
		return strings.TrimSuffix(d.S3.Bucket+"/"+d.S3.Prefix, "/") + " at " + d.S3.Endpoint
	case d.Restic != nil:
		return d.Restic.Repository
	}
	return "-"
}

func resolveDestIDs(c *cli.Context, refs []string) ([]int64, error) {
	ids := make([]int64, 0, len(refs))
	for _, ref := range refs {
		d, err := destinationByRef(c, ref)
		if err != nil {
			return nil, err
		}
		ids = append(ids, d.Id)
	}
	return ids, nil
}

func parseStackFolder(spec string) (stack, key string, err error) {
	stack, key, ok := strings.Cut(spec, ":")
	stack, key = strings.TrimSpace(stack), strings.TrimSpace(key)
	if !ok || stack == "" || key == "" {
		return "", "", fmt.Errorf("expected <stack>:<folder-key>, got %q", spec)
	}
	return stack, key, nil
}

func buildSourcesFromFlags(server bool, stackNames, skipSpecs, paths []string) ([]backups.SourceInput, error) {
	sources := make([]backups.SourceInput, 0, len(stackNames)+len(paths)+1)
	if server {
		sources = append(sources, backups.SourceInput{Kind: backups.SourceServer})
	}
	stackIdx := map[string]int{}
	for _, raw := range stackNames {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, fmt.Errorf("--stack cannot be empty")
		}
		if _, dup := stackIdx[name]; dup {
			continue
		}
		stackIdx[name] = len(sources)
		sources = append(sources, backups.SourceInput{Kind: backups.SourceStack, Stack: name})
	}
	for _, spec := range skipSpecs {
		st, key, err := parseStackFolder(spec)
		if err != nil {
			return nil, err
		}
		idx, ok := stackIdx[st]
		if !ok {
			return nil, fmt.Errorf("--skip-folder %q: stack %q is not included (pass --stack %s)", spec, st, st)
		}
		if !slices.Contains(sources[idx].SkipFolders, key) {
			sources[idx].SkipFolders = append(sources[idx].SkipFolders, key)
		}
	}
	for _, p := range paths {
		sources = append(sources, backups.SourceInput{Kind: backups.SourcePath, Path: p})
	}
	return sources, nil
}

type sourceEdits struct {
	addStacks     []string
	rmStacks      []string
	skipFolders   []string
	unskipFolders []string
	addPaths      []string
	rmPaths       []string
	server        *bool
}

func sourceInputsOf(cur []backups.Source) []backups.SourceInput {
	out := make([]backups.SourceInput, 0, len(cur))
	for _, s := range cur {
		in := backups.SourceInput{
			Kind:        s.Kind,
			Stack:       s.Stack,
			SkipFolders: slices.Clone(s.SkipFolders),
			Path:        s.Path,
			RemotePath:  s.RemotePath,
			Excludes:    slices.Clone(s.Excludes),
			SizeOnly:    s.SizeOnly,
		}
		out = append(out, in)
	}
	return out
}

func applySourceEdits(cur []backups.Source, e sourceEdits) ([]backups.SourceInput, error) {
	out := sourceInputsOf(cur)
	if e.server != nil {
		if *e.server {
			if !slices.ContainsFunc(out, func(s backups.SourceInput) bool { return s.Kind == backups.SourceServer }) {
				out = append([]backups.SourceInput{{Kind: backups.SourceServer}}, out...)
			}
		} else {
			out = slices.DeleteFunc(out, func(s backups.SourceInput) bool { return s.Kind == backups.SourceServer })
		}
	}
	for _, raw := range e.rmStacks {
		name := strings.TrimSpace(raw)
		out = slices.DeleteFunc(out, func(s backups.SourceInput) bool { return s.Kind == backups.SourceStack && s.Stack == name })
	}
	for _, raw := range e.addStacks {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, fmt.Errorf("--add-stack cannot be empty")
		}
		if !slices.ContainsFunc(out, func(s backups.SourceInput) bool { return s.Kind == backups.SourceStack && s.Stack == name }) {
			out = append(out, backups.SourceInput{Kind: backups.SourceStack, Stack: name})
		}
	}
	for _, spec := range e.skipFolders {
		st, key, err := parseStackFolder(spec)
		if err != nil {
			return nil, err
		}
		idx := slices.IndexFunc(out, func(s backups.SourceInput) bool { return s.Kind == backups.SourceStack && s.Stack == st })
		if idx < 0 {
			return nil, fmt.Errorf("--skip-folder %q: stack %q is not in this backup", spec, st)
		}
		if !slices.Contains(out[idx].SkipFolders, key) {
			out[idx].SkipFolders = append(out[idx].SkipFolders, key)
		}
	}
	for _, spec := range e.unskipFolders {
		st, key, err := parseStackFolder(spec)
		if err != nil {
			return nil, err
		}
		idx := slices.IndexFunc(out, func(s backups.SourceInput) bool { return s.Kind == backups.SourceStack && s.Stack == st })
		if idx < 0 {
			return nil, fmt.Errorf("--unskip-folder %q: stack %q is not in this backup", spec, st)
		}
		out[idx].SkipFolders = slices.DeleteFunc(out[idx].SkipFolders, func(k string) bool { return k == key })
	}
	for _, raw := range e.rmPaths {
		p := strings.TrimSpace(raw)
		out = slices.DeleteFunc(out, func(s backups.SourceInput) bool { return s.Kind == backups.SourcePath && s.Path == p })
	}
	for _, raw := range e.addPaths {
		p := strings.TrimSpace(raw)
		if p == "" {
			return nil, fmt.Errorf("--add-path cannot be empty")
		}
		if !slices.ContainsFunc(out, func(s backups.SourceInput) bool { return s.Kind == backups.SourcePath && s.Path == p }) {
			out = append(out, backups.SourceInput{Kind: backups.SourcePath, Path: p})
		}
	}
	return out, nil
}

// printRun prints a run's items as a table.
func printRun(d backups.BackupRunDetail) error {
	fmt.Fprintf(os.Stdout, "Run %d of %s: %s", d.Id, d.BackupName, d.Result)
	if d.Error != "" {
		fmt.Fprintf(os.Stdout, " (%s)", d.Error)
	}
	fmt.Fprintf(os.Stdout, "\nStarted %s, took %s, %d files, %s\n\n", d.StartedAt.Local().Format(time.RFC3339),
		took(d.StartedAt, d.FinishedAt), d.Files, fmtBytes(d.Bytes))
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "DESTINATION\tDIRECTORY\tRESULT\tFILES\tSIZE\tTOOK\tDETAIL")
	for _, it := range d.Items {
		label := it.Label
		if it.Kind == "destination" {
			label = "(destination)"
		}
		detail := it.Error
		if detail == "" {
			detail = it.Note
		}
		t := "-"
		if it.StartedAt != nil {
			t = took(*it.StartedAt, it.FinishedAt)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\t%s\n", it.Destination, label, it.Result, it.Files, fmtBytes(it.Bytes), t, detail)
	}
	return w.Flush()
}

// printPreview prints what a run would do, one row per folder and
// destination, then the first paths of each kind.
func printPreview(name string, p backups.BackupPreview) error {
	fmt.Fprintf(os.Stdout, "Preview of %s: %s", name, p.Result)
	if p.Error != "" {
		fmt.Fprintf(os.Stdout, " (%s)", p.Error)
	}
	fmt.Fprintf(os.Stdout, "\nStarted %s, took %s. Nothing was copied or deleted.\n\n",
		p.StartedAt.Local().Format(time.RFC3339), took(p.StartedAt, p.FinishedAt))
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "DESTINATION\tDIRECTORY\tRESULT\tNEW\tCHANGED\tUNCHANGED\tONLY AT DESTINATION\tDETAIL")
	for _, it := range p.Items {
		detail := it.Error
		if detail == "" {
			detail = it.Note
		}
		if it.Kind == "destination" {
			fmt.Fprintf(w, "%s\t(destination)\t%s\t\t\t\t\t%s\n", it.Destination, it.Result, detail)
			continue
		}
		extra := fmt.Sprintf("%d kept", it.Extra)
		if it.Deletes {
			extra = fmt.Sprintf("%d deleted", it.Extra)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d (%s)\t%d (%s)\t%d\t%s\t%s\n", it.Destination, it.Label, it.Result,
			it.New, fmtBytes(it.NewBytes), it.Changed, fmtBytes(it.ChangedBytes), it.Unchanged, extra, detail)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, it := range p.Items {
		for _, s := range []struct {
			what  string
			n     int64
			paths []string
		}{{"new", it.New, it.NewSample}, {"changed", it.Changed, it.ChangedSample}, {"only at the destination", it.Extra, it.ExtraSample}} {
			if len(s.paths) == 0 {
				continue
			}
			fmt.Fprintf(os.Stdout, "\n%s -> %s, %s (%d of %d):\n", it.Label, it.Destination, s.what, len(s.paths), s.n)
			for _, path := range s.paths {
				fmt.Fprintln(os.Stdout, "  "+path)
			}
		}
	}
	return nil
}

// previewLine is one line about a preview in flight.
func previewLine(p backups.BackupPreview) string {
	if p.Progress == nil {
		return "preparing..."
	}
	return fmt.Sprintf("%s -> %s: %d files compared", p.Progress.Folder, p.Progress.Destination, p.Progress.FilesDone)
}

// progressLine is one line about a run in flight.
func progressLine(d backups.BackupRunDetail) string {
	p := d.Progress
	if p == nil {
		return "preparing..."
	}
	line := fmt.Sprintf("%s -> %s: %s", p.Folder, p.Destination, fmtBytes(p.BytesDone))
	if p.BytesTotal > 0 {
		line += fmt.Sprintf(" of %s (%d%%)", fmtBytes(p.BytesTotal), p.BytesDone*100/p.BytesTotal)
	}
	if p.Speed > 0 {
		line += fmt.Sprintf(", %s/s", fmtBytes(int64(p.Speed)))
	}
	return line
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func took(start time.Time, end *time.Time) string {
	if end == nil {
		return "running"
	}
	return end.Sub(start).Round(time.Second).String()
}

func fmtBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func fmtTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "-"
	}
	return t.Local().Format(time.RFC3339)
}

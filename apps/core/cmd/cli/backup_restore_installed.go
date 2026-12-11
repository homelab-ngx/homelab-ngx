package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/backups"
)

func restoreInstalledCmd() *cli.Command {
	return &cli.Command{
		Name:      "restore-stack",
		Usage:     "Restore a backup snapshot onto an already-installed stack (keeps old state as <name>.old)",
		ArgsUsage: "<dest> <snapshot>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "stack", Usage: "target installed stack name (defaults to the snapshot's stack)"},
			&cli.BoolFlag{Name: "restore-settings", Usage: "also restore variables, links, added folders and egress"},
			&cli.BoolFlag{Name: "restore-version", Usage: "also restore the stack commit and nixpkgs revision"},
			&cli.StringSliceFlag{Name: "skip", Usage: "folder key to skip (repeatable)"},
			&cli.StringSliceFlag{Name: "target", Usage: "override a path-variable folder target as <key>=<path> (repeatable)"},
		},
		Action: func(c *cli.Context) error {
			stackFlag := strings.TrimSpace(c.String("stack"))
			restoreSettings := c.Bool("restore-settings")
			restoreVersion := c.Bool("restore-version")
			skips := append([]string(nil), c.StringSlice("skip")...)
			targets := append([]string(nil), c.StringSlice("target")...)
			var pos []string
			rawArgs := c.Args().Slice()
			for i := 0; i < len(rawArgs); i++ {
				a := rawArgs[i]
				switch {
				case a == "--restore-settings":
					restoreSettings = true
				case a == "--restore-version":
					restoreVersion = true
				case a == "--stack" && i+1 < len(rawArgs):
					i++
					stackFlag = strings.TrimSpace(rawArgs[i])
				case strings.HasPrefix(a, "--stack="):
					stackFlag = strings.TrimSpace(strings.TrimPrefix(a, "--stack="))
				case a == "--skip" && i+1 < len(rawArgs):
					i++
					skips = append(skips, rawArgs[i])
				case strings.HasPrefix(a, "--skip="):
					skips = append(skips, strings.TrimPrefix(a, "--skip="))
				case a == "--target" && i+1 < len(rawArgs):
					i++
					targets = append(targets, rawArgs[i])
				case strings.HasPrefix(a, "--target="):
					targets = append(targets, strings.TrimPrefix(a, "--target="))
				case strings.HasPrefix(a, "-"):
					return fmt.Errorf("unknown flag %s", a)
				default:
					pos = append(pos, a)
				}
			}
			if len(pos) != 2 {
				return fmt.Errorf("usage: homelab backup restore-stack <dest> <snapshot> [--restore-settings] [--restore-version] [--skip <key>...] [--target <key>=<path>...]")
			}
			dest, err := destinationByRef(c, pos[0])
			if err != nil {
				return err
			}
			if dest.Kind != backups.KindRestic {
				return fmt.Errorf("%s is an %s destination; only restic destinations can be restored", dest.Name, dest.Kind)
			}
			snapshotID := strings.TrimSpace(pos[1])

			choicesByKey := map[string]backups.InstalledRestoreFolderChoice{}
			for _, k := range skips {
				k = strings.TrimSpace(k)
				if k == "" {
					continue
				}
				ch := choicesByKey[k]
				ch.Key = k
				ch.Skip = true
				choicesByKey[k] = ch
			}
			for _, raw := range targets {
				k, v, ok := strings.Cut(raw, "=")
				k, v = strings.TrimSpace(k), strings.TrimSpace(v)
				if !ok || k == "" || v == "" {
					return fmt.Errorf("invalid --target %q (expected <key>=<path>)", raw)
				}
				ch := choicesByKey[k]
				ch.Key = k
				ch.Target = v
				choicesByKey[k] = ch
			}
			folders := make([]backups.InstalledRestoreFolderChoice, 0, len(choicesByKey))
			for _, ch := range choicesByKey {
				folders = append(folders, ch)
			}

			req := backups.InstalledRestoreRequest{
				Snapshot:        snapshotID,
				Stack:           stackFlag,
				RestoreSettings: restoreSettings,
				RestoreVersion:  restoreVersion,
				Folders:         folders,
			}
			job, err := call[backups.InstalledRestoreJob](c.Context, http.MethodPost, destPath(dest.Id, "/restore-installed"), req)
			if err != nil {
				return err
			}

			lastPhase := ""
			for job.Status == backups.InstalledRestoreRunning {
				if !jsonFlag(c) && job.Phase != "" && job.Phase != lastPhase {
					fmt.Fprintf(os.Stderr, "%s: %s\n", job.Stack, job.Phase)
					lastPhase = job.Phase
				}
				select {
				case <-c.Context.Done():
					_, _ = call[backups.InstalledRestoreJob](c.Context, http.MethodPost, "/backup-restores/installed/"+url.PathEscape(job.Id)+"/cancel", nil)
					return c.Context.Err()
				case <-time.After(time.Second):
				}
				next, perr := call[backups.InstalledRestoreJob](c.Context, http.MethodGet, "/backup-restores/installed/"+url.PathEscape(job.Id), nil)
				if perr != nil {
					return perr
				}
				job = next
			}
			if jsonFlag(c) {
				if err := printJSON(job); err != nil {
					return err
				}
			}
			if job.Status != backups.InstalledRestoreSuccess {
				msg := job.Error
				if msg == "" {
					msg = string(job.Status)
				}
				return fmt.Errorf("restore of %s failed: %s", job.Stack, msg)
			}
			if !jsonFlag(c) {
				stateNote := "stopped (Start at Boot is off)"
				if job.Started {
					stateNote = "running"
				}
				fmt.Fprintf(os.Stdout, "✔ Restored %s (%s). Previous copy kept at %s.\n", job.Stack, stateNote, job.PreviousCopyPath)
			}
			return nil
		},
	}
}

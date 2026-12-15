package main

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/backups"
)

// settingsSections are the sections of a server snapshot, in the order a
// restore writes them.
var settingsSections = []backups.BrowseServerSectionKind{
	backups.BrowseSectionArrays, backups.BrowseSectionSSHKeys, backups.BrowseSectionHostSettings,
	backups.BrowseSectionNotifications, backups.BrowseSectionBackups,
}

func sectionNames() string {
	names := make([]string, 0, len(settingsSections))
	for _, s := range settingsSections {
		names = append(names, string(s))
	}
	return strings.Join(names, ", ")
}

func restoreSettingsCmd() *cli.Command {
	return &cli.Command{
		Name:      "restore-settings",
		Usage:     "Restore sections of a Server Settings snapshot onto this server; each replaces current settings",
		ArgsUsage: "<dest> <snapshot>",
		Description: "Sections: " + sectionNames() + ". Find a server snapshot with `homelab backup browse <dest> <server>`.\n" +
			"Restoring settings together with stacks: run this first, then `homelab backup restore`.",
		Flags: []cli.Flag{
			&cli.StringSliceFlag{Name: "section", Usage: "a section to restore (repeatable): " + sectionNames()},
			&cli.BoolFlag{Name: "all", Usage: "restore every section"},
		},
		Action: func(c *cli.Context) error {
			sections := append([]string(nil), c.StringSlice("section")...)
			all := c.Bool("all")
			var pos []string
			rawArgs := c.Args().Slice()
			for i := 0; i < len(rawArgs); i++ {
				a := rawArgs[i]
				switch {
				case a == "--all":
					all = true
				case a == "--section" && i+1 < len(rawArgs):
					i++
					sections = append(sections, rawArgs[i])
				case strings.HasPrefix(a, "--section="):
					sections = append(sections, strings.TrimPrefix(a, "--section="))
				case strings.HasPrefix(a, "-"):
					return fmt.Errorf("unknown flag %s", a)
				default:
					pos = append(pos, a)
				}
			}
			if len(pos) != 2 {
				return fmt.Errorf("usage: homelab backup restore-settings <dest> <snapshot> (--all | --section <name>...)")
			}
			var picked []backups.BrowseServerSectionKind
			if all {
				picked = settingsSections
			}
			for _, s := range sections {
				for _, part := range strings.Split(s, ",") {
					k := backups.BrowseServerSectionKind(strings.TrimSpace(part))
					if k == "" {
						continue
					}
					if !slices.Contains(settingsSections, k) {
						return fmt.Errorf("unknown section %q (sections: %s)", k, sectionNames())
					}
					if !slices.Contains(picked, k) {
						picked = append(picked, k)
					}
				}
			}
			if len(picked) == 0 {
				return fmt.Errorf("pick the sections to restore with --section or --all (sections: %s)", sectionNames())
			}
			dest, err := destinationByRef(c, pos[0])
			if err != nil {
				return err
			}
			if dest.Kind != backups.KindRestic {
				return fmt.Errorf("%s is an %s destination; only restic destinations can be restored", dest.Name, dest.Kind)
			}
			res, err := call[backups.ServerSettingsRestore](c.Context, http.MethodPost, destPath(dest.Id, "/restore-settings"),
				backups.ServerSettingsRestoreRequest{Snapshot: strings.TrimSpace(pos[1]), Sections: picked})
			if err != nil {
				return err
			}
			if jsonFlag(c) {
				if err := printJSON(res); err != nil {
					return err
				}
			} else {
				printSettingsRestore(*res)
			}
			switch res.Result {
			case backups.SettingsPartial:
				return fmt.Errorf("some sections were not restored")
			case backups.SettingsFailed:
				return fmt.Errorf("no section was restored")
			}
			return nil
		},
	}
}

func printSettingsRestore(res backups.ServerSettingsRestore) {
	fmt.Fprintf(os.Stdout, "Server Settings of %s (Live Extension %s, %s)\n", res.ServerName, res.CoreVersion, res.TakenAt.Local().Format("2006-01-02 15:04"))
	for _, s := range res.Sections {
		switch s.Result {
		case backups.SettingsRestored:
			fmt.Fprintf(os.Stdout, "✔ %s: %d restored\n", s.Kind, s.Count)
		case backups.SettingsPartial:
			fmt.Fprintf(os.Stdout, "! %s: %d restored, some failed\n", s.Kind, s.Count)
		case backups.SettingsMissing:
			fmt.Fprintf(os.Stdout, "- %s: not in this snapshot; left as it is\n", s.Kind)
		default:
			fmt.Fprintf(os.Stdout, "✘ %s: %s\n", s.Kind, s.Error)
		}
		if len(s.Kept) > 0 {
			fmt.Fprintf(os.Stdout, "    kept as they are: %s\n", strings.Join(s.Kept, ", "))
		}
		for _, a := range s.Arrays {
			line := fmt.Sprintf("    %s (%s): %s", a.Label, a.Uuid, strings.ReplaceAll(string(a.Outcome), "_", " "))
			if a.Error != "" {
				line += ": " + a.Error
			}
			fmt.Fprintln(os.Stdout, line)
		}
	}
}

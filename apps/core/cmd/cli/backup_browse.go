package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/backups"
)

func browseCmd() *cli.Command {
	return &cli.Command{
		Name:      "browse",
		Usage:     "Browse a restic destination: servers, stacks, snapshots, and snapshot directories with sizes",
		ArgsUsage: "<dest> [server] [stack] [snapshot]",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "snapshot", Usage: "inspect one snapshot by id or short id"},
		},
		Action: func(c *cli.Context) error {
			snapFlag := strings.TrimSpace(c.String("snapshot"))
			if c.NArg() < 1 || c.NArg() > 4 {
				return fmt.Errorf("usage: homelab backup browse [--snapshot <id>] <dest> [server] [stack] [snapshot]")
			}
			dest, err := destinationByRef(c, c.Args().Get(0))
			if err != nil {
				return err
			}
			if dest.Kind != backups.KindRestic {
				return fmt.Errorf("%s is an %s destination; only restic destinations can be browsed", dest.Name, dest.Kind)
			}
			if snapFlag != "" {
				return browseSnapshotCLI(c, dest, snapFlag)
			}
			switch c.NArg() {
			case 1:
				return browseServersCLI(c, dest)
			case 2:
				serverID, err := resolveBrowseServerID(c, dest, c.Args().Get(1))
				if err != nil {
					return err
				}
				return browseServerCLI(c, dest, serverID)
			case 3:
				serverID, err := resolveBrowseServerID(c, dest, c.Args().Get(1))
				if err != nil {
					return err
				}
				return browseStackCLI(c, dest, serverID, c.Args().Get(2))
			case 4:
				return browseSnapshotCLI(c, dest, c.Args().Get(3))
			default:
				return fmt.Errorf("usage: homelab backup browse <dest> [server] [stack] [snapshot]")
			}
		},
	}
}

func resolveBrowseServerID(c *cli.Context, dest backups.Destination, ref string) (string, error) {
	list, err := call[backups.DestinationBrowse](c.Context, http.MethodGet, destPath(dest.Id, "/browse"), nil)
	if err != nil {
		return "", err
	}
	var nameMatches []backups.BrowseServer
	for _, s := range list.Servers {
		if s.ServerID == ref {
			return s.ServerID, nil
		}
		if s.ServerName == ref {
			nameMatches = append(nameMatches, s)
		}
	}
	if len(nameMatches) == 1 {
		return nameMatches[0].ServerID, nil
	}
	if len(nameMatches) > 1 {
		ids := make([]string, 0, len(nameMatches))
		for _, m := range nameMatches {
			ids = append(ids, m.ServerID)
		}
		return "", fmt.Errorf("more than one server in %s is named %q; use a server id (%s)",
			dest.Name, ref, strings.Join(ids, ", "))
	}
	return "", fmt.Errorf("no server matching %q in %s (see: homelab backup browse %s)", ref, dest.Name, dest.Name)
}

func browseServersCLI(c *cli.Context, dest backups.Destination) error {
	res, err := call[backups.DestinationBrowse](c.Context, http.MethodGet, destPath(dest.Id, "/browse"), nil)
	if err != nil {
		return err
	}
	if jsonFlag(c) {
		return printJSON(res)
	}
	if len(res.Servers) == 0 {
		fmt.Fprintf(os.Stdout, "No homelab-ngx backups in %s.\n", dest.Name)
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "SERVER\tSERVER ID\tSTACKS\tSERVER SNAPSHOTS\tPATHS\tLIVE EXTENSION\tLAST BACKUP")
	for _, s := range res.Servers {
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\t%s\t%s\n",
			s.ServerName, s.ServerID, s.StackCount, s.ServerSnapshots, s.PathCount,
			dash(s.CoreVersion), s.LastBackup.Local().Format(time.RFC3339))
	}
	return w.Flush()
}

func browseServerCLI(c *cli.Context, dest backups.Destination, serverID string) error {
	path := destPath(dest.Id, "/browse/servers/"+url.PathEscape(serverID))
	res, err := call[backups.BrowseServerDetail](c.Context, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if jsonFlag(c) {
		return printJSON(res)
	}
	fmt.Fprintf(os.Stdout, "Server: %s (%s)   Live Extension Version: %s\n", res.ServerName, res.ServerId, dash(res.CoreVersion))
	if len(res.Stacks) > 0 {
		fmt.Fprintln(os.Stdout)
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "STACK\tLABEL\tVERSION\tLAST BACKUP\tSNAPSHOTS\tSIZE")
		for _, sk := range res.Stacks {
			ver := shortCommit(sk.Commit)
			if sk.NewerFormat {
				ver += " (newer format)"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\n",
				sk.Stack, dash(sk.Label), ver, sk.LastBackup.Local().Format(time.RFC3339),
				sk.SnapshotCount, fmtBytes(sk.Size))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(os.Stdout, "\nNo stack snapshots.")
	}
	if len(res.ServerSnapshots) > 0 {
		fmt.Fprintln(os.Stdout, "\nServer Settings snapshots:")
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "SNAPSHOT\tDATE\tBACKUP\tSIZE")
		for _, sn := range res.ServerSnapshots {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
				sn.ShortID, sn.Time.Local().Format(time.RFC3339), dash(sn.Backup), fmtBytes(sn.Size))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if len(res.Paths) > 0 {
		fmt.Fprintln(os.Stdout, "\nCustom paths:")
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "PATH\tLAST BACKUP\tSNAPSHOTS\tSIZE")
		for _, p := range res.Paths {
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\n",
				p.Path, p.LastBackup.Local().Format(time.RFC3339), p.SnapshotCount, fmtBytes(p.Size))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	return nil
}

type browseStackCLIOutput struct {
	backups.BrowseStackDetail
	Latest *backups.BrowseSnapshotDetail `json:"latest,omitempty"`
}

func browseStackCLI(c *cli.Context, dest backups.Destination, serverID, stackName string) error {
	path := destPath(dest.Id, "/browse/servers/"+url.PathEscape(serverID)+"/stacks/"+url.PathEscape(stackName))
	res, err := call[backups.BrowseStackDetail](c.Context, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var latest *backups.BrowseSnapshotDetail
	if len(res.Snapshots) > 0 {
		snapPath := destPath(dest.Id, "/browse/snapshots/"+url.PathEscape(res.Snapshots[0].ID))
		latest, err = call[backups.BrowseSnapshotDetail](c.Context, http.MethodGet, snapPath, nil)
		if err != nil {
			return err
		}
	}
	if jsonFlag(c) {
		return printJSON(browseStackCLIOutput{BrowseStackDetail: *res, Latest: latest})
	}
	fmt.Fprintf(os.Stdout, "Stack: %s (%s) on %s\n\n", res.Stack, dash(res.Label), res.ServerName)
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "SNAPSHOT\tDATE\tBACKUP\tSIZE\tFILES")
	for _, sn := range res.Snapshots {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\n",
			sn.ShortID, sn.Time.Local().Format(time.RFC3339), dash(sn.Backup), fmtBytes(sn.Size), sn.Files)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if latest != nil {
		fmt.Fprintf(os.Stdout, "\nDirectories in latest snapshot (%s):\n", latest.ShortId)
		return printSnapshotFolders(*latest)
	}
	return nil
}

func browseSnapshotCLI(c *cli.Context, dest backups.Destination, snapshotID string) error {
	path := destPath(dest.Id, "/browse/snapshots/"+url.PathEscape(snapshotID))
	res, err := call[backups.BrowseSnapshotDetail](c.Context, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if jsonFlag(c) {
		return printJSON(res)
	}
	fmt.Fprintf(os.Stdout, "Snapshot: %s (%s)\n", res.ShortId, res.Kind)
	fmt.Fprintf(os.Stdout, "Server:   %s (%s)\n", res.ServerName, res.ServerId)
	fmt.Fprintf(os.Stdout, "Date:     %s\n", res.Time.Local().Format(time.RFC3339))
	if res.Backup != "" {
		fmt.Fprintf(os.Stdout, "Backup:   %s\n", res.Backup)
	}
	if res.CoreVersion != "" {
		fmt.Fprintf(os.Stdout, "Live Extension Version: %s\n", res.CoreVersion)
	}
	if res.NewerFormat {
		if res.CoreVersion != "" {
			fmt.Fprintf(os.Stdout, "Note:     Update this server to Live Extension %s or later first.\n", res.CoreVersion)
		} else {
			fmt.Fprintln(os.Stdout, "Note:     Snapshot uses a newer format than this server supports.")
		}
	}
	switch res.Kind {
	case backups.BrowseSnapshotStack:
		fmt.Fprintf(os.Stdout, "Stack:    %s (%s)\n", res.Stack, dash(res.Label))
		fmt.Fprintf(os.Stdout, "Version:  %s\n", shortCommit(res.Commit))
		if res.Nixpkgs != "" {
			fmt.Fprintf(os.Stdout, "Nixpkgs:  %s (%s)\n", res.Nixpkgs, shortCommit(res.NixpkgsRev))
		}
		fmt.Fprintln(os.Stdout)
		return printSnapshotFolders(*res)
	case backups.BrowseSnapshotServer:
		fmt.Fprintln(os.Stdout)
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "SECTION\tITEMS")
		for _, sec := range res.Sections {
			fmt.Fprintf(w, "%s\t%d\n", sec.Kind, sec.Count)
		}
		return w.Flush()
	case backups.BrowseSnapshotPath:
		fmt.Fprintf(os.Stdout, "Path:     %s\n", res.Path)
		fmt.Fprintf(os.Stdout, "Size:     %s (%d files)\n", fmtBytes(res.Size), res.Files)
		return nil
	}
	return nil
}

func printSnapshotFolders(snap backups.BrowseSnapshotDetail) error {
	if len(snap.Folders) == 0 {
		fmt.Fprintln(os.Stdout, "No data directories in this snapshot.")
	} else {
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "DIRECTORY\tKEY\tKIND\tHOST PATH\tFILES\tSIZE")
		for _, f := range snap.Folders {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\n",
				dash(f.Label), f.Key, dash(f.Kind), dash(f.HostPath), f.Files, fmtBytes(f.Size))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if len(snap.SkippedFolders) > 0 {
		fmt.Fprintf(os.Stdout, "Skipped directories: %s\n", strings.Join(snap.SkippedFolders, ", "))
	}
	return nil
}

func shortCommit(rev string) string {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return "-"
	}
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}

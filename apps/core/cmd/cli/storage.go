package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/storage"
)

func storageCmd() *cli.Command {
	cmd := storageBaseCmd()
	cmd.Subcommands = append(cmd.Subcommands, poolCmds()...)
	return cmd
}

func storageBaseCmd() *cli.Command {
	return &cli.Command{
		Name:  "storage",
		Usage: "Manage Caches, Pools, and partitions",
		Subcommands: []*cli.Command{
			{Name: "mount", Usage: "Mount a Cache or a Pool", ArgsUsage: "<array>", Description: "It mounts by UUID at its mount point. <array> is its label, mount point or UUID.", Action: func(c *cli.Context) error {
				if err := requireArgs(c, 1, "homelab storage mount <array>"); err != nil {
					return err
				}
				p, err := findPool(c, c.Args().First())
				if err != nil {
					return err
				}
				if err := send(c.Context, http.MethodPost, "/storage/mount", storage.MountRequest{Uuid: p.Uuid}); err != nil {
					return err
				}
				return emit(c, nil, "Mounted "+p.Label)
			}},
			{Name: "unmount", Usage: "Unmount a storage array", ArgsUsage: "<mountpoint>", Action: func(c *cli.Context) error {
				if err := requireArgs(c, 1, "homelab storage unmount <mountpoint>"); err != nil {
					return err
				}
				mp := c.Args().First()
				if err := send(c.Context, http.MethodPost, "/storage/unmount", storage.UnmountRequest{Mountpoint: mp}); err != nil {
					return err
				}
				return emit(c, nil, "Unmounted "+mp)
			}},
			{Name: "usage", Usage: "Show subvolume usage", ArgsUsage: "<path> [path...]", Action: func(c *cli.Context) error {
				if err := requireArgs(c, 1, "homelab storage usage <path> [path...]"); err != nil {
					return err
				}
				u, err := call[storage.SubvolumeUsage](c.Context, http.MethodPost, "/storage/subvolume-usage", storage.SubvolumeUsageRequest{Paths: c.Args().Slice()})
				if err != nil {
					return err
				}
				return printJSON(u)
			}},
			{Name: "subvolume-create", Usage: "Create a bcachefs subvolume", ArgsUsage: "<path>", Action: func(c *cli.Context) error {
				if err := requireArgs(c, 1, "homelab storage subvolume-create <path>"); err != nil {
					return err
				}
				p := c.Args().First()
				if err := send(c.Context, http.MethodPost, "/storage/subvolume", storage.SubvolumeRequest{Path: p}); err != nil {
					return err
				}
				return emit(c, nil, "Created subvolume "+p)
			}},
			{
				Name:      "subvolume-profile",
				Usage:     "Change placement profile or copy count on a bcachefs subvolume",
				ArgsUsage: "<path>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "profile", Usage: "placement on a tiered pool: hot, cached or cold"},
					&cli.IntFlag{Name: "copies", Value: -1, Usage: "copies kept for this subvolume; 0 resets to pool default"},
				},
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab storage subvolume-profile <path>"); err != nil {
						return err
					}
					profile := c.String("profile")
					hasCopies := c.IsSet("copies")
					if profile == "" && !hasCopies {
						return errors.New("set --profile or --copies")
					}
					p := c.Args().First()
					req := storage.SubvolumeProfileRequest{Path: p, Profile: profile}
					if hasCopies {
						copies := c.Int("copies")
						req.Copies = &copies
					}
					if err := send(c.Context, http.MethodPatch, "/storage/subvolume", req); err != nil {
						return err
					}
					return emit(c, nil, "Updated subvolume "+p)
				},
			},
			{
				Name:      "subvolume-delete",
				Usage:     "Delete a bcachefs subvolume",
				ArgsUsage: "<path>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "delete-all-data", Usage: "Permanently delete all files and directories. Existing snapshots retain their space."},
				},
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab storage subvolume-delete [--delete-all-data] <path>"); err != nil {
						return err
					}
					p := c.Args().First()
					q := url.Values{"path": {p}}
					if c.Bool("delete-all-data") {
						q.Set("delete_all_data", "true")
					}
					// The job checks the entire directory tree before deleting it.
					client := httpClient()
					client.Timeout = 0
					if _, err := callWithClient[struct{}](c.Context, client, http.MethodDelete, "/storage/subvolume?"+q.Encode(), nil); err != nil {
						return err
					}
					return emit(c, nil, "Deleted subvolume "+p)
				},
			},
			{Name: "partitions", Usage: "List the partitions that are mounted here or can be", Action: func(c *cli.Context) error {
				st, err := call[storage.StorageStatus](c.Context, http.MethodGet, "/storage", nil)
				if err != nil {
					return err
				}
				if jsonFlag(c) {
					return printJSON(st.Partitions)
				}
				w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
				fmt.Fprintln(w, "DEVICE\tFILE SYSTEM\tLABEL\tSTATE\tMOUNT POINT\tUUID")
				for _, p := range st.Partitions {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Path, p.Fstype, p.Label, p.State, p.Mountdir, p.Uuid)
				}
				return w.Flush()
			}},
			{
				Name: "partition-mount", Usage: "Mount a partition", ArgsUsage: "<device|uuid> [name]",
				Description: "It mounts at " + storage.MountRoot + "/<name>; with no name, under its label.",
				Flags:       []cli.Flag{&cli.BoolFlag{Name: "read-only", Usage: "mount it read-only"}},
				Action: func(c *cli.Context) error {
					if err := requireArgs(c, 1, "homelab storage partition-mount <device|uuid> [name]"); err != nil {
						return err
					}
					p, err := findPartition(c, c.Args().First())
					if err != nil {
						return err
					}
					req := storage.PartitionMountRequest{Name: c.Args().Get(1), ReadOnly: c.Bool("read-only")}
					if err := send(c.Context, http.MethodPost, "/storage/partitions/"+url.PathEscape(p.Uuid)+"/mount", req); err != nil {
						return err
					}
					if req.Name == "" {
						req.Name = p.MountName
					}
					return emit(c, nil, "Mounted "+storage.Mountpoint(req.Name))
				},
			},
			{Name: "partition-unmount", Usage: "Unmount a partition", ArgsUsage: "<device|uuid|mountpoint>", Action: func(c *cli.Context) error {
				if err := requireArgs(c, 1, "homelab storage partition-unmount <device|uuid|mountpoint>"); err != nil {
					return err
				}
				p, err := findPartition(c, c.Args().First())
				if err != nil {
					return err
				}
				if err := send(c.Context, http.MethodPost, "/storage/partitions/"+url.PathEscape(p.Uuid)+"/unmount", nil); err != nil {
					return err
				}
				return emit(c, nil, "Unmounted "+p.Mountdir)
			}},
			{
				Name:  "appdata",
				Usage: "Show or set the app-data directory for new stacks",
				Subcommands: []*cli.Command{
					{
						Name:        "set",
						Usage:       "Set the app-data directory on a mounted Cache or Pool",
						ArgsUsage:   "<array> [directory]",
						Description: "Sets where new stacks keep their state (default directory: appdata). Existing stacks stay where they are.",
						Action: func(c *cli.Context) error {
							if err := requireArgs(c, 1, "homelab storage appdata set <array> [directory]"); err != nil {
								return err
							}
							p, err := findPool(c, c.Args().First())
							if err != nil {
								return err
							}
							req := storage.AppDataSetRequest{PoolUUID: p.Uuid, Folder: c.Args().Get(1)}
							ad, err := call[storage.AppDataStatus](c.Context, http.MethodPut, "/storage/appdata", req)
							if err != nil {
								return err
							}
							if jsonFlag(c) {
								return printJSON(ad)
							}
							return emit(c, ad, "App-data directory set to "+ad.Path)
						},
					},
				},
				Action: func(c *cli.Context) error {
					st, err := call[storage.StorageStatus](c.Context, http.MethodGet, "/storage", nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(st.AppData)
					}
					printAppData(st.AppData)
					return nil
				},
			},
			{
				Name:  "status",
				Usage: "Show status of all Caches, Pools, and spare disks",
				Action: func(c *cli.Context) error {
					st, err := call[storage.StorageStatus](c.Context, http.MethodGet, "/storage", nil)
					if err != nil {
						return err
					}
					return printStorageStatus(c, st)
				},
			},
		},
	}
}

// findPartition is the listed partition with that device path, UUID or
// mountpoint.
func findPartition(c *cli.Context, ref string) (storage.Partition, error) {
	st, err := call[storage.StorageStatus](c.Context, http.MethodGet, "/storage", nil)
	if err != nil {
		return storage.Partition{}, err
	}
	for _, p := range st.Partitions {
		if ref == p.Path || ref == p.Uuid || (p.Mountdir != "" && ref == p.Mountdir) {
			return p, nil
		}
	}
	return storage.Partition{}, fmt.Errorf("no partition %s: see homelab storage partitions", ref)
}

func printStorageStatus(c *cli.Context, st *storage.StorageStatus) error {
	if jsonFlag(c) {
		return printJSON(st)
	}
	if st == nil {
		st = &storage.StorageStatus{}
	}
	printAppData(st.AppData)
	fmt.Println()
	if len(st.Pools) == 0 {
		fmt.Println("No Caches or Pools.")
	}
	defer printSpareDisks(st)
	defer printFound(st)
	if len(st.Pools) == 0 {
		return nil
	}
	// Caches first, then Pools.
	pools := slices.Clone(st.Pools)
	slices.SortStableFunc(pools, func(a, b storage.Pool) int {
		return cmp.Compare(roleOrder(a.Role), roleOrder(b.Role))
	})
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "LABEL\tROLE\tMOUNT POINT\tSTATE\tUSED\tTOTAL\tUSED%")
	for _, p := range pools {
		used, total, pct := "-", "-", "-"
		if p.Usage != nil {
			used = fmtStorageBytes(uint64(p.Usage.UsedBytes))
			total = fmtStorageBytes(uint64(p.Usage.TotalBytes))
			pct = fmt.Sprintf("%.1f%%", p.Usage.UsedPercent)
		}
		at := p.MountPath
		if p.Mountdir != "" && p.Mountdir != p.MountPath {
			at = p.Mountdir + " (moves to " + p.MountPath + ")"
		}
		state := p.State
		if p.ReadOnly {
			state = "read-only"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.Label, p.Role, at, state, used, total, pct)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, p := range pools {
		fmt.Printf("\n%s: %d copies\n", p.Label, max(p.DataReplicas, 1))
		d := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(d, "  DISK\tKIND\tUSED\tSIZE\tUSE%\tSTATE\tMODEL")
		for _, disk := range p.Disks {
			dUsed, dPct := "-", "-"
			if disk.Usage != nil {
				dUsed = fmtStorageBytes(uint64(max(disk.Usage.UsedBytes, 0)))
				dPct = fmt.Sprintf("%d%%", disk.Usage.UsedPercent)
			}
			fmt.Fprintf(d, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\n", disk.Path, diskRole(p, disk), dUsed, fmtStorageBytes(uint64(disk.Size)), dPct, disk.State, disk.FriendlyName)
		}
		if err := d.Flush(); err != nil {
			return err
		}
		if p.Usage != nil {
			if p.Usage.CachedBytes > 0 {
				fmt.Printf("  fast disks: %s cached\n", fmtStorageBytes(uint64(p.Usage.CachedBytes)))
			}
			if p.Usage.ReconcileDataBytes > 0 || p.Usage.ReconcileMetadataBytes > 0 {
				var parts []string
				if p.Usage.ReconcileDataBytes > 0 {
					parts = append(parts, fmtStorageBytes(uint64(p.Usage.ReconcileDataBytes))+" data")
				}
				if p.Usage.ReconcileMetadataBytes > 0 {
					meta := fmtStorageBytes(uint64(p.Usage.ReconcileMetadataBytes)) + " metadata"
					ssdCount := 0
					for _, disk := range p.Disks {
						if disk.Kind == "ssd" {
							ssdCount++
						}
					}
					if p.MetadataTarget == "ssd" && p.MetadataReplicas > ssdCount {
						meta += fmt.Sprintf(" (%d copies on %d SSD)", p.MetadataReplicas, ssdCount)
					}
					parts = append(parts, meta)
				}
				fmt.Printf("  pending reconcile: %s\n", strings.Join(parts, ", "))
			}
		}
		if op := p.Operation; op != nil {
			line := fmt.Sprintf("  removing %s: %s", op.Disk, op.Phase)
			if op.Phase == "moving" {
				line += fmt.Sprintf(", %s of %s left", fmtStorageBytes(uint64(max(op.LeftBytes, 0))), fmtStorageBytes(uint64(max(op.TotalBytes, 0))))
			}
			if op.Error != "" {
				line += ": " + op.Error
			}
			fmt.Println(line)
		}
	}
	return nil
}

func printAppData(ad storage.AppDataStatus) {
	if ad.Path == "" {
		fmt.Printf("App data: system disk (/var)")
		if ad.StacksOnSystem > 0 {
			fmt.Printf(" (%d stacks)", ad.StacksOnSystem)
		}
		fmt.Println()
		return
	}
	state := "mounted"
	switch {
	case !ad.Mounted:
		state = "not mounted"
	case ad.ReadOnly:
		state = "read-only"
	}
	fmt.Printf("App data: %s (%s, %s, %d stacks)", ad.Path, ad.PoolLabel, state, ad.StacksOnAppData)
	if ad.StacksOnSystem > 0 {
		fmt.Printf(", %d on /var", ad.StacksOnSystem)
	}
	fmt.Println()
}

func roleOrder(r string) int {
	if r == storage.RoleCache {
		return 0
	}
	return 1
}

// diskRole is what a member does: in a tiered Pool its SSDs are fast disks
// and its HDDs storage disks; elsewhere it is its kind.
func diskRole(p storage.Pool, d storage.Disk) string {
	if p.Role == storage.RolePool && p.ForegroundTarget != "" && p.BackgroundTarget != "" {
		if d.Kind == "ssd" {
			return "fast"
		}
		return "storage"
	}
	return d.Kind
}

// printFound lists the bcachefs no array records, which can be imported.
func printFound(st *storage.StorageStatus) {
	if len(st.Found) == 0 {
		return
	}
	fmt.Println("\nFound (homelab storage import <uuid>)")
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "  LABEL\tDISKS\tSIZE\tCOPIES\tUUID\tNOTE")
	for _, f := range st.Found {
		var names []string
		for _, d := range f.Disks {
			names = append(names, d.Name)
		}
		note := ""
		switch {
		case f.Encrypted:
			note = "encrypted: not supported yet"
		case len(f.Missing) > 0:
			note = "missing " + strings.Join(f.Missing, ", ")
		case f.State == storage.Mounted:
			note = "mounted at " + f.Mountdir
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\t%d\t%s\t%s\n", f.FsLabel, strings.Join(names, ","), fmtStorageBytes(uint64(f.Size)), max(f.DataReplicas, 1), f.Uuid, note)
	}
	_ = w.Flush()
}

// printSpareDisks lists the disks a pool can be made from or grown with.
func printSpareDisks(st *storage.StorageStatus) {
	if len(st.Unassigned) == 0 {
		return
	}
	fmt.Println("\nSpare disks and partitions")
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "  DISK\tKIND\tSIZE\tCONTENTS\tMODEL")
	for _, d := range st.Unassigned {
		contents := d.Contents
		if contents == "" {
			contents = "blank"
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\n", d.Path, d.Kind, fmtStorageBytes(uint64(d.Size)), contents, d.FriendlyName)
	}
	_ = w.Flush()
}

func fmtStorageBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

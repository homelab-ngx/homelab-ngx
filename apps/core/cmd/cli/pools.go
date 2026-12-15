package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/storage"
)

// poolOpPoll is how often a running removal is read; tests shorten it.
var poolOpPoll = 2 * time.Second

// findPool is the array with that label, mount path, mountpoint or UUID.
func findPool(c *cli.Context, ref string) (storage.Pool, error) {
	st, err := call[storage.StorageStatus](c.Context, http.MethodGet, "/storage", nil)
	if err != nil {
		return storage.Pool{}, err
	}
	for _, p := range st.Pools {
		if ref == p.Label || ref == p.Uuid || ref == p.MountPath || (p.Mountdir != "" && ref == p.Mountdir) {
			return p, nil
		}
	}
	return storage.Pool{}, fmt.Errorf("no Pool or Cache %s: see homelab storage status", ref)
}

// createWarnings are what a person is told about a new array: a Pool on one
// disk has no second copy, and a Cache is meant for SSDs.
func createWarnings(p storage.Pool) []string {
	var out []string
	if p.Role == storage.RolePool && len(p.Disks) == 1 && p.DataReplicas <= 1 {
		out = append(out, "1 disk, 1 copy: if the disk fails, the Pool is lost. Back it up.")
	}
	return append(out, hddWarnings(p)...)
}

// hddWarnings warn of an HDD in a Cache.
func hddWarnings(p storage.Pool) []string {
	var out []string
	if p.Role == storage.RoleCache {
		for _, d := range p.Disks {
			if d.Kind == "hdd" {
				out = append(out, d.Name+" is an HDD: a Cache is meant for SSDs, and app data on it is slow.")
			}
		}
	}
	return out
}

func warn(lines []string) {
	for _, l := range lines {
		fmt.Fprintln(os.Stderr, "! "+l)
	}
}

func poolPath(p storage.Pool, rest string) string {
	return "/storage/pools/" + url.PathEscape(p.Uuid) + rest
}

// poolCmds make, grow, shrink and delete a pool.
func poolCmds() []*cli.Command {
	erase := &cli.BoolFlag{Name: "erase", Usage: "erase a disk that has partitions or a file system on it"}
	return []*cli.Command{
		{
			Name: "create", Aliases: []string{"pool-create"}, Usage: "Create a Cache or Pool from spare disks or partitions and mount it",
			ArgsUsage: "<disk> [disk...]",
			Description: "It mounts at the lowest free mount point of its role: /pool, /pool2 … or /cache, /cache2 ….\n" +
				"`homelab storage status` lists the spare disks and partitions. A Cache keeps 1 copy on its disks.\n" +
				"A Pool keeps 2 copies (1 on one disk); with SSDs and HDDs together the SSDs (fast disks) take\n" +
				"new writes and the data moves to the HDDs (storage disks).",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "role", Value: storage.RolePool, Usage: "pool or cache"},
				&cli.StringFlag{Name: "label", Usage: "its display label; default Pool, Pool 2, Cache …"},
				&cli.IntFlag{Name: "copies", Usage: "how many disks hold each file, 1 to 3; default by role"},
				erase,
			},
			Action: func(c *cli.Context) error {
				if err := requireArgs(c, 1, "homelab storage create --role pool|cache [--label <label>] <disk> [disk...]"); err != nil {
					return err
				}
				req := storage.PoolCreateRequest{Role: c.String("role"), Label: c.String("label"), Disks: c.Args().Slice(), Copies: c.Int("copies")}
				if c.Bool("erase") {
					if req.Label == "" {
						return errors.New("--erase needs --label: the label confirms the erase")
					}
					req.Confirm = req.Label
				}
				p, err := call[storage.Pool](c.Context, http.MethodPost, "/storage/pools", req)
				if err != nil {
					return err
				}
				if !jsonFlag(c) {
					warn(createWarnings(*p))
				}
				return emit(c, p, fmt.Sprintf("Created %s at %s", p.Label, p.MountPath))
			},
		},
		{
			Name: "import", Usage: "Import a bcachefs no array records, with its data, as a Cache or a Pool", ArgsUsage: "<uuid>",
			Description: "`homelab storage status` lists what was found. Its own settings stay: copies, compression,\n" +
				"targets, disk labels, subvolumes and data. It mounts at the lowest free mount point of the role.",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "role", Value: storage.RolePool, Usage: "pool or cache"},
				&cli.StringFlag{Name: "label", Usage: "its display label; default Pool 2, Cache …"},
			},
			Action: func(c *cli.Context) error {
				if err := requireArgs(c, 1, "homelab storage import --role pool|cache [--label <label>] <uuid>"); err != nil {
					return err
				}
				req := storage.ImportRequest{Uuid: c.Args().First(), Role: c.String("role"), Label: c.String("label")}
				p, err := call[storage.Pool](c.Context, http.MethodPost, "/storage/import", req)
				if err != nil {
					return err
				}
				if !jsonFlag(c) {
					warn(hddWarnings(*p))
				}
				return emit(c, p, fmt.Sprintf("Imported %s at %s", p.Label, p.MountPath))
			},
		},
		{
			Name: "rename", Usage: "Change a Cache's or a Pool's label", ArgsUsage: "<array> <label>",
			Description: "Only the label changes: its mount point, and the paths stacks and backups use, stay.",
			Action: func(c *cli.Context) error {
				if err := requireArgs(c, 2, "homelab storage rename <array> <label>"); err != nil {
					return err
				}
				p, err := findPool(c, c.Args().First())
				if err != nil {
					return err
				}
				label := c.Args().Get(1)
				if err := send(c.Context, http.MethodPatch, poolPath(p, ""), storage.PoolPatch{Label: &label}); err != nil {
					return err
				}
				return emit(c, nil, fmt.Sprintf("Renamed %s to %s", p.MountPath, label))
			},
		},
		{
			Name: "pool-add-disk", Usage: "Add a spare disk to a mounted pool", ArgsUsage: "<pool> <disk>",
			Flags: []cli.Flag{erase},
			Action: func(c *cli.Context) error {
				if err := requireArgs(c, 2, "homelab storage pool-add-disk <pool> <disk>"); err != nil {
					return err
				}
				p, err := findPool(c, c.Args().First())
				if err != nil {
					return err
				}
				req := storage.PoolDiskRequest{Disk: c.Args().Get(1)}
				if c.Bool("erase") {
					req.Confirm = p.Label
				}
				if err := send(c.Context, http.MethodPost, poolPath(p, "/disks"), req); err != nil {
					return err
				}
				return emit(c, nil, fmt.Sprintf("Added %s to %s", req.Disk, p.Label))
			},
		},
		{
			Name: "pool-remove-disk", Usage: "Move a disk's data to the remaining disks, remove it from the array, and erase it", ArgsUsage: "<pool> <disk>",
			Description: "This can take hours. The command follows the removal to its end; it goes on in the daemon\n" +
				"when the command is stopped. `homelab storage pool-cancel` stops the removal.",
			Flags: []cli.Flag{&cli.BoolFlag{Name: "no-wait", Usage: "start the removal and return"}},
			Action: func(c *cli.Context) error {
				if err := requireArgs(c, 2, "homelab storage pool-remove-disk <pool> <disk>"); err != nil {
					return err
				}
				p, err := findPool(c, c.Args().First())
				if err != nil {
					return err
				}
				disk := c.Args().Get(1)
				started, err := call[storage.Pool](c.Context, http.MethodDelete, poolPath(p, "/disks?disk="+url.QueryEscape(disk)), nil)
				if err != nil {
					return err
				}
				if started == nil || started.Operation == nil {
					return errors.New("the daemon did not report the removal it started")
				}
				if c.Bool("no-wait") {
					return emit(c, started, fmt.Sprintf("Removing %s from %s; see homelab storage status", disk, p.Label))
				}
				return followRemoval(c, *started)
			},
		},
		{
			Name: "pool-cancel", Usage: "Stop the removal of a disk; the disk stays in the pool", ArgsUsage: "<pool>",
			Action: func(c *cli.Context) error {
				if err := requireArgs(c, 1, "homelab storage pool-cancel <pool>"); err != nil {
					return err
				}
				p, err := findPool(c, c.Args().First())
				if err != nil {
					return err
				}
				if err := send(c.Context, http.MethodDelete, poolPath(p, "/operation"), nil); err != nil {
					return err
				}
				return emit(c, nil, "Stopped the removal on "+p.Label)
			},
		},
		{
			Name: "pool-delete", Usage: "Unmount a pool, erase every disk in it, and delete it", ArgsUsage: "<pool>",
			Description: "Refused while a stack or backup uses a directory on the pool.",
			Flags:       []cli.Flag{&cli.StringFlag{Name: "confirm", Usage: "the label again"}},
			Action: func(c *cli.Context) error {
				if err := requireArgs(c, 1, "homelab storage pool-delete <pool> --confirm <pool>"); err != nil {
					return err
				}
				p, err := findPool(c, c.Args().First())
				if err != nil {
					return err
				}
				if err := send(c.Context, http.MethodDelete, poolPath(p, "?confirm="+url.QueryEscape(c.String("confirm"))), nil); err != nil {
					return err
				}
				return emit(c, nil, fmt.Sprintf("Deleted %s and erased its %d disk(s); they are now spare", p.Label, len(p.Disks)))
			},
		},
	}
}

// followRemoval prints a removal's phases and how much is left, until it
// ends. It fails when the removal does.
func followRemoval(c *cli.Context, p storage.Pool) error {
	started, phase, left := p.Operation.StartedAt, "", int64(-1)
	for {
		op := p.Operation
		if op == nil || !op.StartedAt.Equal(started) {
			return errors.New("lost track of the removal: it was stopped, or the daemon restarted")
		}
		if !jsonFlag(c) && (op.Phase != phase || (op.Phase == "moving" && op.LeftBytes != left)) {
			phase, left = op.Phase, op.LeftBytes
			if phase == "moving" {
				fmt.Fprintf(os.Stderr, "  moving: %s of %s left\n", fmtStorageBytes(uint64(max(left, 0))), fmtStorageBytes(uint64(max(op.TotalBytes, 0))))
			} else {
				fmt.Fprintf(os.Stderr, "  %s\n", phase)
			}
		}
		if op.FinishedAt != nil {
			break
		}
		time.Sleep(poolOpPoll)
		next, err := findPool(c, p.Uuid)
		if err != nil {
			return err
		}
		p = next
	}
	if jsonFlag(c) {
		if err := printJSON(p); err != nil {
			return err
		}
	}
	if e := p.Operation.Error; e != "" {
		return fmt.Errorf("remove %s: %s", p.Operation.Disk, e)
	}
	if !jsonFlag(c) {
		fmt.Printf("✔ %s was removed from %s, erased, and is now spare.\n", p.Operation.Disk, p.Label)
	}
	return nil
}

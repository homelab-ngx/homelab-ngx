package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/urfave/cli/v2"

	"homelab-ngx.com/core/internal/stacks"
)

// stacksMigrateCommand rewrites a stack's homelab-stack.json to manifest
// version 1.0 without talking to the daemon.
func stacksMigrateCommand() *cli.Command {
	return &cli.Command{
		Name:      "migrate",
		Usage:     "Migrate a stack's homelab-stack.json to manifest version 1.0",
		ArgsUsage: "[--check] [dir]",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "check", Usage: "exit non-zero if the manifest would change; do not rewrite it"},
		},
		Action: func(c *cli.Context) error {
			if c.NArg() > 1 {
				return fmt.Errorf("usage: homelab stacks migrate [--check] [dir]")
			}
			target := "."
			if c.NArg() == 1 {
				target = c.Args().First()
			}
			path, changed, err := migrateManifestTarget(target, c.Bool("check"))
			if err != nil {
				return err
			}
			if jsonFlag(c) {
				return printJSON(map[string]any{"path": path, "changed": changed, "version": stacks.ManifestVersion})
			}
			if changed {
				fmt.Println(path)
			}
			return nil
		},
	}
}

func migrateManifestTarget(target string, check bool) (string, bool, error) {
	info, err := os.Stat(target)
	if err != nil {
		return "", false, err
	}
	path := target
	if info.IsDir() {
		path = filepath.Join(target, stacks.ManifestFile)
		info, err = os.Stat(path)
		if err != nil {
			return "", false, err
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	migrated, err := stacks.MigrateManifest(raw)
	if err != nil {
		return "", false, fmt.Errorf("%s: %w", path, err)
	}
	changed := !bytes.Equal(raw, migrated)
	if check {
		if changed {
			return path, true, fmt.Errorf("%s needs migration", path)
		}
		return path, false, nil
	}
	if changed {
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		if err := os.WriteFile(path, migrated, mode); err != nil {
			return "", false, err
		}
	}
	return path, changed, nil
}

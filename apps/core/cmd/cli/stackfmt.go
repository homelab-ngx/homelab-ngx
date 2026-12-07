package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/urfave/cli/v2"

	"homelab-ngx.com/core/internal/stacks"
)

// stacksFmtCommand rewrites a stack's homelab-stack.json into the standard
// layout without talking to the daemon.
func stacksFmtCommand() *cli.Command {
	return &cli.Command{
		Name:      "fmt",
		Usage:     "Format a stack's homelab-stack.json into the standard layout",
		ArgsUsage: "[--check] [dir]",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "check", Usage: "exit non-zero if the manifest would change; do not rewrite it"},
		},
		Action: func(c *cli.Context) error {
			if c.NArg() > 1 {
				return fmt.Errorf("usage: homelab stacks fmt [--check] [dir]")
			}
			target := "."
			if c.NArg() == 1 {
				target = c.Args().First()
			}
			path, changed, err := formatManifestTarget(target, c.Bool("check"))
			if err != nil {
				return err
			}
			if jsonFlag(c) {
				return printJSON(map[string]any{"path": path, "changed": changed})
			}
			if changed {
				fmt.Println(path)
			}
			return nil
		},
	}
}

// formatManifestTarget resolves target (a stack folder or a manifest file),
// formats it with stacks.FormatManifest, and writes it back unless check is
// set. When check is true and the file would change, it returns an error.
func formatManifestTarget(target string, check bool) (string, bool, error) {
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
	formatted, err := stacks.FormatManifest(raw)
	if err != nil {
		return "", false, fmt.Errorf("%s: %w", path, err)
	}
	changed := !bytes.Equal(raw, formatted)
	if check {
		if changed {
			return path, true, fmt.Errorf("%s needs formatting", path)
		}
		return path, false, nil
	}
	if changed {
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		if err := os.WriteFile(path, formatted, mode); err != nil {
			return "", false, err
		}
	}
	return path, changed, nil
}

package main

import (
	"bytes"
	"errors"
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
			path, changed, warnings, err := formatManifestTarget(target, c.Bool("check"))
			if err != nil {
				return err
			}
			if jsonFlag(c) {
				out := map[string]any{"path": path, "changed": changed}
				if len(warnings) > 0 {
					out["warnings"] = warnings
				}
				return printJSON(out)
			}
			for _, w := range warnings {
				fmt.Fprintf(os.Stderr, "Warning: %s\n", w)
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
// Unknown fields are reported as warnings and the file is left untouched so
// fields from a newer minor or typos are not silently dropped.
func formatManifestTarget(target string, check bool) (string, bool, []string, error) {
	info, err := os.Stat(target)
	if err != nil {
		return "", false, nil, err
	}
	path := target
	if info.IsDir() {
		path = filepath.Join(target, stacks.ManifestFile)
		info, err = os.Stat(path)
		if err != nil {
			return "", false, nil, err
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false, nil, err
	}
	routeWarnings := stacks.RouteHostWarnings(raw)
	for i, w := range routeWarnings {
		routeWarnings[i] = fmt.Sprintf("%s: %s", path, w)
	}
	formatted, err := stacks.FormatManifest(raw)
	if err != nil {
		var uf *stacks.UnknownFieldsError
		if errors.As(err, &uf) {
			warnings := make([]string, 0, len(uf.Fields)+len(routeWarnings))
			for _, f := range uf.Fields {
				warnings = append(warnings, fmt.Sprintf("%s: unknown field %q (ignored by this host; file not rewritten)", path, f))
			}
			warnings = append(warnings, routeWarnings...)
			return path, false, warnings, nil
		}
		return "", false, nil, fmt.Errorf("%s: %w", path, err)
	}
	changed := !bytes.Equal(raw, formatted)
	if check {
		if changed {
			return path, true, routeWarnings, fmt.Errorf("%s needs formatting", path)
		}
		return path, false, routeWarnings, nil
	}
	if changed {
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		if err := os.WriteFile(path, formatted, mode); err != nil {
			return "", false, nil, err
		}
	}
	return path, changed, routeWarnings, nil
}

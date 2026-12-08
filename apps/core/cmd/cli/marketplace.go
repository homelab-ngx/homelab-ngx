package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v2"

	"homelab-ngx.com/core/internal/marketplace"
)

func marketplaceCmd() *cli.Command {
	return &cli.Command{
		Name:  "marketplace",
		Usage: "List and search stack marketplaces",
		Subcommands: []*cli.Command{
			{
				Name:  "list",
				Usage: "List configured stack marketplaces and their fetch state",
				Action: func(c *cli.Context) error {
					in, err := call[[]marketplace.Marketplace](c.Context, http.MethodGet, "/marketplaces", nil)
					if err != nil {
						return err
					}
					list := []marketplace.Marketplace{}
					if in != nil {
						list = *in
					}
					if jsonFlag(c) {
						return printJSON(list)
					}
					if len(list) == 0 {
						fmt.Println("No marketplaces configured.")
						return nil
					}
					w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
					fmt.Fprintln(w, "NAME\tSTATE\tSTACKS\tSKIPPED\tFETCHED\tSOURCE")
					for _, m := range list {
						state := string(m.State)
						if m.Error != "" {
							state += " (" + m.Error + ")"
						}
						fetched := "-"
						if m.FetchedAt != nil {
							fetched = m.FetchedAt.Local().Format("2006-01-02 15:04")
						}
						fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%s\t%s\n", m.Name, state, m.Stacks, m.Skipped, fetched, m.Source)
					}
					return w.Flush()
				},
			},
			{
				Name:      "search",
				Usage:     "Search configured marketplaces for apps",
				ArgsUsage: "[query...]",
				Action: func(c *cli.Context) error {
					q := strings.Join(c.Args().Slice(), " ")
					path := "/marketplaces-search"
					if q != "" {
						path += "?q=" + url.QueryEscape(q)
					}
					in, err := call[[]marketplace.MarketplaceSearchApp](c.Context, http.MethodGet, path, nil)
					if err != nil {
						return err
					}
					list := []marketplace.MarketplaceSearchApp{}
					if in != nil {
						list = *in
					}
					if jsonFlag(c) {
						return printJSON(list)
					}
					if len(list) == 0 {
						if strings.TrimSpace(q) == "" {
							fmt.Println("No apps listed.")
						} else {
							fmt.Println("No matching apps.")
						}
						return nil
					}
					if strings.TrimSpace(q) == "" {
						w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
						fmt.Fprintln(w, "APP\tSTACK\tSTATE\tSOURCE\tDESCRIPTION")
						for _, r := range list {
							fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Label, r.Stack, marketplaceAppNote(r), r.Source, r.Description)
						}
						return w.Flush()
					}
					for i, r := range list {
						if i > 0 {
							fmt.Println()
						}
						head := r.Label
						if r.StackApps > 1 {
							head += fmt.Sprintf("  (part of %s)", r.Stack)
						}
						head += "  " + r.Source
						if note := marketplaceAppNote(r); note != "" {
							head += "  [" + note + "]"
						}
						fmt.Println(head)
						if r.Description != "" {
							fmt.Printf("  %s\n", r.Description)
						}
					}
					return nil
				},
			},
		},
	}
}

// installedWord is a search result's installed count: "", "installed" or
// "installed (2)".
func installedWord(n int) string {
	switch {
	case n <= 0:
		return ""
	case n == 1:
		return "installed"
	}
	return fmt.Sprintf("installed (%d)", n)
}

func marketplaceAppNote(r marketplace.MarketplaceSearchApp) string {
	switch r.Problem {
	case "":
	case marketplace.ProblemManifestTooNew:
		return "needs a newer host"
	default:
		return string(r.Problem)
	}
	if r.Featured {
		if w := installedWord(r.Installed); w != "" {
			return "featured, " + w
		}
		return "featured"
	}
	return installedWord(r.Installed)
}

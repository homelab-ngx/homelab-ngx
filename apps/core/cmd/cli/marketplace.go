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
				Usage:     "Search configured marketplaces for stacks by service or name",
				ArgsUsage: "[query...]",
				Action: func(c *cli.Context) error {
					q := strings.Join(c.Args().Slice(), " ")
					path := "/marketplaces-search"
					if q != "" {
						path += "?q=" + url.QueryEscape(q)
					}
					in, err := call[[]marketplace.MarketplaceSearchStack](c.Context, http.MethodGet, path, nil)
					if err != nil {
						return err
					}
					list := []marketplace.MarketplaceSearchStack{}
					if in != nil {
						list = *in
					}
					if jsonFlag(c) {
						return printJSON(list)
					}
					if len(list) == 0 {
						if strings.TrimSpace(q) == "" {
							fmt.Println("No stacks listed.")
						} else {
							fmt.Println("No matching stacks.")
						}
						return nil
					}
					if strings.TrimSpace(q) == "" {
						w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
						fmt.Fprintln(w, "STACK\tSTATE\tSOURCE\tDESCRIPTION")
						for _, r := range list {
							fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.Name, marketplaceStackState(r), r.Source, r.Description)
						}
						return w.Flush()
					}
					for i, r := range list {
						if i > 0 {
							fmt.Println()
						}
						head := fmt.Sprintf("%s  %s", r.Name, r.Source)
						if note := marketplaceStackNote(r); note != "" {
							head += "  [" + note + "]"
						}
						fmt.Println(head)
						if r.Description != "" {
							fmt.Printf("  %s\n", r.Description)
						}
						svcs := shownSearchServices(r.Services)
						for _, svc := range svcs {
							label := svc.Label
							if label == "" {
								label = strings.TrimSuffix(svc.Unit, ".service")
							}
							if svc.Description != "" {
								fmt.Printf("  - %s: %s\n", label, svc.Description)
							} else {
								fmt.Printf("  - %s\n", label)
							}
						}
					}
					return nil
				},
			},
		},
	}
}

func marketplaceStackState(r marketplace.MarketplaceSearchStack) string {
	switch {
	case !r.Readable:
		return "needs-update"
	case r.Installed != nil && r.Installed.Approved:
		return "installed"
	case r.Installed != nil:
		return "added"
	default:
		return "available"
	}
}

func marketplaceStackNote(r marketplace.MarketplaceSearchStack) string {
	switch {
	case !r.Readable:
		return "needs update: manifest " + r.Version
	case r.Installed != nil && r.Installed.Approved:
		if r.Installed.Name != r.Name {
			return "installed as " + r.Installed.Name
		}
		return "installed"
	case r.Installed != nil:
		if r.Installed.Name != r.Name {
			return "added as " + r.Installed.Name
		}
		return "added"
	default:
		return ""
	}
}

func shownSearchServices(svcs []marketplace.MarketplaceSearchService) []marketplace.MarketplaceSearchService {
	matched := make([]marketplace.MarketplaceSearchService, 0, len(svcs))
	for _, s := range svcs {
		if s.Matched {
			matched = append(matched, s)
		}
	}
	if len(matched) > 0 {
		return matched
	}
	return svcs
}

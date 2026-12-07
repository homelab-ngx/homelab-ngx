package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/services"
)

func serviceState(s services.ServiceInfo) string {
	switch {
	case s.Masked:
		return "disabled"
	case s.Skipped:
		return "skipped"
	case s.ActiveState == "active" && s.SubState == "frozen":
		return "frozen"
	case s.ActiveState != "":
		return s.ActiveState
	default:
		return "unknown"
	}
}

func servicesCmd() *cli.Command {
	unitAction := func(verb, past string) func(c *cli.Context) error {
		return func(c *cli.Context) error {
			if c.NArg() < 1 {
				return fmt.Errorf("usage: homelab services %s <unit>", verb)
			}
			unit := c.Args().First()
			if err := send(c.Context, http.MethodPost, "/services/"+url.PathEscape(unit)+"/"+verb, nil); err != nil {
				return err
			}
			return emit(c, nil, past+" "+unit)
		}
	}
	return &cli.Command{
		Name:    "services",
		Aliases: []string{"s"},
		Usage:   "Manage homelab services",
		Subcommands: []*cli.Command{
			{
				Name:  "status",
				Usage: "List the service units inside stacks",
				Action: func(c *cli.Context) error {
					list, err := call[[]services.ServiceInfo](c.Context, http.MethodGet, "/services", nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(list)
					}
					w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
					fmt.Fprintln(w, "UNIT\tSTACK\tSTATE")
					for _, s := range *list {
						fmt.Fprintf(w, "%s\t%s\t%s\n", s.UnitName, s.Stack, serviceState(s))
					}
					return w.Flush()
				},
			},
			{Name: "start", Usage: "Start a service", ArgsUsage: "<unit>", Action: unitAction("start", "Started")},
			{Name: "stop", Usage: "Stop a service", ArgsUsage: "<unit>", Action: unitAction("stop", "Stopped")},
			{Name: "restart", Usage: "Restart a service", ArgsUsage: "<unit>", Action: unitAction("restart", "Restarted")},
			{
				Name:      "disable",
				Usage:     "Disable a service inside a stack (masks its whole service group and stops it)",
				ArgsUsage: "<unit> [--with-dependents]",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "with-dependents", Usage: "also disable any services that depend on this service"},
				},
				Action: disableServiceAction,
			},
			{
				Name:      "enable",
				Usage:     "Enable a disabled service inside a stack (and any disabled services it needs); does not start it",
				ArgsUsage: "<unit>",
				Action: func(c *cli.Context) error {
					if c.NArg() < 1 {
						return fmt.Errorf("usage: homelab services enable <unit>")
					}
					unit := c.Args().First()
					if err := send(c.Context, http.MethodDelete, "/services/"+url.PathEscape(unit)+"/mask", nil); err != nil {
						return err
					}
					return emit(c, nil, fmt.Sprintf("Enabled %s (start it with: homelab services start %s)", unit, unit))
				},
			},
			{
				Name:      "logs",
				Usage:     "Tail logs for a service",
				ArgsUsage: "<unit>",
				Action: func(c *cli.Context) error {
					if c.NArg() < 1 {
						return fmt.Errorf("usage: homelab services logs <unit>")
					}
					handleLogs(c.Args().First())
					return nil
				},
			},
		},
	}
}

func disableServiceAction(c *cli.Context) error {
	args, bools, _, err := parseArgsAndFlags(c, []string{"with-dependents"}, nil)
	if err != nil {
		return err
	}
	if len(args) < 1 {
		return fmt.Errorf("usage: homelab services disable <unit> [--with-dependents]")
	}
	unit := args[0]
	withDeps := bools["with-dependents"]
	err = send(c.Context, http.MethodPut, "/services/"+url.PathEscape(unit)+"/mask", nil)
	if err == nil {
		return emit(c, nil, "Disabled "+unit)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "needed_by" {
		return err
	}
	neededBy := apiErr.StringSlice("needed_by")
	if len(neededBy) == 0 {
		return err
	}
	if !withDeps && (jsonFlag(c) || !stdinIsTerminal()) {
		return fmt.Errorf("%w (pass --with-dependents to disable them too)", apiErr)
	}
	stackName, err := findUnitStack(c, unit)
	if err != nil {
		return apiErr
	}
	cur, err := getStack(c, stackName)
	if err != nil {
		return err
	}
	svcs := stackServices(cur)
	svcUnit := apiErr.String("service")
	if svcUnit == "" {
		raw := strings.TrimPrefix(unit, stackName+"-")
		if resolved, ok := resolveService(svcs, raw); ok {
			svcUnit = resolved.Unit
		} else {
			svcUnit = raw
		}
	}
	ok, cerr := confirmDependents(c, svcs, formatService(svcs, svcUnit), neededBy, withDeps, apiErr)
	if cerr != nil {
		return cerr
	}
	if !ok {
		return fmt.Errorf("disable cancelled")
	}
	nextDisabled := mergeUnique(cur.DisabledServices, append([]string{svcUnit}, neededBy...))
	updated, err := setStackServicesWithDeps(c, stackName, cur, nextDisabled, formatService(svcs, svcUnit), true)
	if err != nil {
		return err
	}
	return emit(c, updated, fmt.Sprintf("Disabled %s and %s in %s", formatService(svcs, svcUnit), formatServiceList(svcs, neededBy), stackName))
}

func findUnitStack(c *cli.Context, unit string) (string, error) {
	list, err := call[[]services.ServiceInfo](c.Context, http.MethodGet, "/services", nil)
	if err != nil {
		return "", err
	}
	withSvc := unit
	if !strings.Contains(withSvc, ".") {
		withSvc += ".service"
	}
	for _, s := range *list {
		if s.Stack == "" {
			continue
		}
		if s.UnitName == unit || s.UnitName == withSvc || s.Name == unit || s.Name == withSvc {
			return s.Stack, nil
		}
	}
	return "", fmt.Errorf("stack for unit %q not found", unit)
}

// handleLogs follows a unit's journal on the user's terminal. It is an
// interactive TTY exec and deliberately bypasses cmdrunner.
func handleLogs(unit string) {
	cmd := exec.Command("journalctl", "-fu", unit)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		die("running journalctl: %v", err)
	}
}

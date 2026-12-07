package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v2"

	"homelab-ngx.com/core/internal/services"
	"homelab-ngx.com/core/internal/stacks"
)

// cliStackService is one row of `homelab --json stacks services <stack>`.
type cliStackService struct {
	Unit        string   `json:"unit"`
	Label       string   `json:"label,omitempty"`
	Units       []string `json:"units,omitempty"`
	Needs       []string `json:"needs,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Disabled    bool     `json:"disabled"`
	State       string   `json:"state"`
	Skipped     bool     `json:"skipped,omitempty"`
	ActiveState string   `json:"active_state,omitempty"`
}

// cliStackGrant is one row of `homelab --json stacks grants <stack>`.
type cliStackGrant struct {
	Key             string                   `json:"key"`
	Kind            stacks.StackGrantKind    `json:"kind"`
	Subject         string                   `json:"subject"`
	Fields          []stacks.StackGrantField `json:"fields"`
	Status          string                   `json:"status"`
	Declined        bool                     `json:"declined"`
	MayFail         bool                     `json:"may_fail,omitempty"`
	RequiresRestart bool                     `json:"requires_restart,omitempty"`
}

func stackApproveAction(c *cli.Context) error {
	args, bools, sliceFlags, err := parseArgsAndFlags(c, []string{"with-dependents"}, []string{"disable", "decline"})
	if err != nil {
		return err
	}
	if len(args) != 2 {
		return fmt.Errorf("usage: homelab stacks approve <name> <rev> [--disable <service>...] [--decline <grant-key>...] [--with-dependents]")
	}
	name, rev := args[0], args[1]
	if len(rev) < 7 {
		return errors.New("give at least 7 characters of the commit")
	}
	cur, err := getStack(c, name)
	if err != nil {
		return err
	}
	// A prefix of the fetched commit is completed; anything
	// else goes to the daemon as typed and is refused there.
	if strings.HasPrefix(cur.Fetched.Rev, rev) {
		rev = cur.Fetched.Rev
	}
	req := stacks.StackApprove{Rev: rev}
	if vals := sliceFlags["disable"]; len(vals) > 0 {
		disabled := slices.Clone(vals)
		req.Disabled = &disabled
	}
	if vals := sliceFlags["decline"]; len(vals) > 0 {
		declined := slices.Clone(vals)
		req.Declined = &declined
	}
	withDeps := bools["with-dependents"]

	var approved *stacks.Stack
	for attempt := 0; attempt < 3; attempt++ {
		approved, err = call[stacks.Stack](c.Context, http.MethodPost, stackPath(name, "/approve"), req)
		if err == nil {
			break
		}
		var apiErr *APIError
		if req.Disabled == nil || !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "needed_by" {
			return err
		}
		neededBy := apiErr.StringSlice("needed_by")
		if len(neededBy) == 0 {
			return err
		}
		ok, cerr := confirmDependents(c, cur.Fetched.Services, "", neededBy, withDeps, apiErr)
		if cerr != nil {
			return cerr
		}
		if !ok {
			return fmt.Errorf("approval cancelled")
		}
		next := mergeUnique(*req.Disabled, neededBy)
		req.Disabled = &next
	}
	if err != nil {
		return err
	}
	if req.Declined != nil {
		warnMayFailGrants(c, allStackGrants(*approved), approved.DeclinedGrants)
	}
	msg := fmt.Sprintf("✔ %s approved at %s.", name, shortRev(rev))
	if req.Disabled != nil && len(approved.DisabledServices) > 0 {
		msg += fmt.Sprintf("\n  Disabled services: %s", formatServiceList(stackServices(*approved), approved.DisabledServices))
	}
	if req.Declined != nil && len(approved.DeclinedGrants) > 0 {
		msg += fmt.Sprintf("\n  Declined grants: %s", strings.Join(approved.DeclinedGrants, ", "))
	}
	if approved.RestartNeeded {
		msg += fmt.Sprintf("\n  Restart the stack to apply it: homelab stacks restart %s", name)
	}
	return emit(c, approved, msg)
}

func stackServicesCmd() *cli.Command {
	listAction := func(c *cli.Context) error {
		if c.NArg() != 1 {
			return fmt.Errorf("usage: homelab stacks services <stack>")
		}
		s, err := getStack(c, c.Args().First())
		if err != nil {
			return err
		}
		return printStackServices(c, s)
	}
	return &cli.Command{
		Name:      "services",
		Usage:     "List, disable or enable a stack's services",
		ArgsUsage: "<stack>",
		Action:    listAction,
		Subcommands: []*cli.Command{
			{
				Name:      "list",
				Usage:     "List a stack's services and whether each is enabled, disabled or skipped",
				ArgsUsage: "<stack>",
				Action:    listAction,
			},
			{
				Name:      "set",
				Usage:     "Replace the stack's disabled services set (works before and after the first build)",
				ArgsUsage: "<stack> (--disable <service>... | --enable-all) [--with-dependents]",
				Flags: []cli.Flag{
					&cli.StringSliceFlag{Name: "disable", Usage: "service (by main unit) to disable; repeatable"},
					&cli.BoolFlag{Name: "enable-all", Usage: "enable every service of the stack"},
					&cli.BoolFlag{Name: "with-dependents", Usage: "also disable any services that depend on a disabled service"},
				},
				Action: stackServicesSetAction,
			},
			{
				Name:      "disable",
				Usage:     "Disable one or more services of a stack (acts on each service's whole group)",
				ArgsUsage: "<stack> <service>... [--with-dependents]",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "with-dependents", Usage: "also disable any services that depend on the disabled service(s)"},
				},
				Action: stackServicesDisableAction,
			},
			{
				Name:      "enable",
				Usage:     "Enable one or more disabled services of a stack (and any disabled services they need); does not start them",
				ArgsUsage: "<stack> <service>...",
				Action:    stackServicesEnableAction,
			},
		},
	}
}

func stackServicesSetAction(c *cli.Context) error {
	args, bools, sliceFlags, err := parseArgsAndFlags(c, []string{"enable-all", "with-dependents"}, []string{"disable"})
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return fmt.Errorf("usage: homelab stacks services set <stack> (--disable <service>... | --enable-all) [--with-dependents]")
	}
	name := args[0]
	enableAll := bools["enable-all"]
	disableVals := sliceFlags["disable"]
	if enableAll && len(disableVals) > 0 {
		return fmt.Errorf("give --disable or --enable-all, not both")
	}
	if !enableAll && len(disableVals) == 0 {
		return fmt.Errorf("give --disable <service> or --enable-all")
	}
	cur, err := getStack(c, name)
	if err != nil {
		return err
	}
	var target []string
	if enableAll {
		target = []string{}
	} else {
		target = mergeUnique(nil, disableVals)
	}
	updated, err := setStackServicesWithDeps(c, name, cur, target, "", bools["with-dependents"])
	if err != nil {
		return err
	}
	svcs := stackServices(*updated)
	if len(updated.DisabledServices) == 0 {
		msg := fmt.Sprintf("✔ All services enabled in %s.", name)
		if updated.Running && len(cur.DisabledServices) > 0 {
			msg += fmt.Sprintf(" Start any stopped service or restart the stack: homelab stacks restart %s", name)
		}
		return emit(c, updated, msg)
	}
	return emit(c, updated, fmt.Sprintf("✔ Disabled services in %s: %s.", name, formatServiceList(svcs, updated.DisabledServices)))
}

func stackServicesDisableAction(c *cli.Context) error {
	args, bools, _, err := parseArgsAndFlags(c, []string{"with-dependents"}, nil)
	if err != nil {
		return err
	}
	if len(args) < 2 {
		return fmt.Errorf("usage: homelab stacks services disable <stack> <service>... [--with-dependents]")
	}
	name, targets := args[0], args[1:]
	cur, err := getStack(c, name)
	if err != nil {
		return err
	}
	svcs := stackServices(cur)
	resolved := make([]string, 0, len(targets))
	for _, raw := range targets {
		if svc, ok := resolveService(svcs, raw); ok {
			resolved = append(resolved, svc.Unit)
		} else {
			resolved = append(resolved, raw)
		}
	}
	nextDisabled := mergeUnique(cur.DisabledServices, resolved)
	updated, err := setStackServicesWithDeps(c, name, cur, nextDisabled, formatServiceList(svcs, resolved), bools["with-dependents"])
	if err != nil {
		return err
	}
	newlyDisabled := diffStrings(updated.DisabledServices, cur.DisabledServices)
	if len(newlyDisabled) == 0 {
		return emit(c, updated, fmt.Sprintf("✔ Already disabled in %s: %s.", name, formatServiceList(svcs, resolved)))
	}
	return emit(c, updated, fmt.Sprintf("✔ Disabled %s in %s.", formatServiceList(svcs, newlyDisabled), name))
}

func stackServicesEnableAction(c *cli.Context) error {
	if c.NArg() < 2 {
		return fmt.Errorf("usage: homelab stacks services enable <stack> <service>...")
	}
	name := c.Args().Get(0)
	targets := c.Args().Slice()[1:]
	cur, err := getStack(c, name)
	if err != nil {
		return err
	}
	svcs := stackServices(cur)
	mains := make([]string, 0, len(targets))
	for _, raw := range targets {
		svc, ok := resolveService(svcs, raw)
		if !ok {
			return fmt.Errorf("stack %q has no service named %q", name, raw)
		}
		if !slices.Contains(mains, svc.Unit) {
			mains = append(mains, svc.Unit)
		}
	}

	// When a generation is built, DELETE /services/{unit}/mask lets the daemon
	// unmask each service along with both manifest needs and systemd
	// Requires=/BindsTo= dependencies. Fall back to PUT /stacks/{name}/services
	// before the first build or for a service only in a pending update.
	var updated *stacks.Stack
	usedFallback := false
	if cur.Generation > 0 {
		for i, u := range mains {
			hostUnit := hostUnitName(name, u)
			err := send(c.Context, http.MethodDelete, "/services/"+url.PathEscape(hostUnit)+"/mask", nil)
			if err != nil {
				var apiErr *APIError
				if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Code == "unknown_unit" {
					usedFallback = true
					if i > 0 {
						if refreshed, rerr := getStack(c, name); rerr == nil {
							cur = refreshed
						}
					}
					break
				}
				return err
			}
		}
		if !usedFallback {
			s, err := getStack(c, name)
			if err != nil {
				return err
			}
			updated = &s
		}
	}
	if cur.Generation == 0 || usedFallback {
		toEnable := manifestNeedsClosure(svcs, mains)
		nextDisabled := make([]string, 0, len(cur.DisabledServices))
		for _, u := range cur.DisabledServices {
			if !toEnable[u] {
				nextDisabled = append(nextDisabled, u)
			}
		}
		updated, err = call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/services"), stacks.StackServicesSet{Disabled: nextDisabled})
		if err != nil {
			return err
		}
	}
	newlyEnabled := diffStrings(cur.DisabledServices, updated.DisabledServices)
	if len(newlyEnabled) == 0 {
		return emit(c, updated, fmt.Sprintf("✔ Already enabled in %s: %s.", name, formatServiceList(svcs, mains)))
	}
	msg := fmt.Sprintf("✔ Enabled %s in %s.", formatServiceList(svcs, newlyEnabled), name)
	if updated.Running {
		if len(newlyEnabled) == 1 {
			msg += fmt.Sprintf(" Start it with: homelab services start %s (or restart the stack: homelab stacks restart %s)", hostUnitName(name, newlyEnabled[0]), name)
		} else {
			msg += fmt.Sprintf(" Start them with homelab services start <unit>, or restart the stack: homelab stacks restart %s", name)
		}
	}
	return emit(c, updated, msg)
}

func setStackServicesWithDeps(c *cli.Context, name string, cur stacks.Stack, disabled []string, subject string, withDeps bool) (*stacks.Stack, error) {
	if disabled == nil {
		disabled = []string{}
	}
	svcs := stackServices(cur)
	for attempt := 0; attempt < 3; attempt++ {
		updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/services"), stacks.StackServicesSet{Disabled: disabled})
		if err == nil {
			return updated, nil
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "needed_by" {
			return nil, err
		}
		neededBy := apiErr.StringSlice("needed_by")
		if len(neededBy) == 0 {
			return nil, err
		}
		ok, cerr := confirmDependents(c, svcs, subject, neededBy, withDeps, apiErr)
		if cerr != nil {
			return nil, cerr
		}
		if !ok {
			return nil, fmt.Errorf("cancelled")
		}
		disabled = mergeUnique(disabled, neededBy)
	}
	return nil, fmt.Errorf("could not resolve service dependencies for %s", name)
}

func printStackServices(c *cli.Context, s stacks.Stack) error {
	svcs := stackServices(s)
	liveUnits := map[string]services.ServiceInfo{}
	if s.Generation > 0 {
		if list, err := call[[]services.ServiceInfo](c.Context, http.MethodGet, "/services", nil); err == nil && list != nil {
			for _, u := range *list {
				if u.Stack == s.Name {
					liveUnits[u.UnitName] = u
				}
			}
		}
	}
	rows := make([]cliStackService, 0, len(svcs))
	for _, svc := range svcs {
		disabled := slices.Contains(s.DisabledServices, svc.Unit)
		state, skipped, activeState := serviceRowState(s, svc, disabled, liveUnits)
		rows = append(rows, cliStackService{
			Unit:        svc.Unit,
			Label:       svc.Label,
			Units:       svc.Units,
			Needs:       svc.Needs,
			Required:    svc.Required,
			Disabled:    disabled,
			State:       state,
			Skipped:     skipped,
			ActiveState: activeState,
		})
	}
	if jsonFlag(c) {
		return printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Println("No services.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SERVICE\tLABEL\tSTATE\tUNITS\tNOTES")
	for _, r := range rows {
		label := r.Label
		if label == "" {
			label = "-"
		}
		units := "-"
		if len(r.Units) > 0 {
			units = strings.Join(r.Units, ", ")
		}
		var notes []string
		if r.Required {
			notes = append(notes, "required")
		}
		if len(r.Needs) > 0 {
			notes = append(notes, "needs "+strings.Join(r.Needs, ", "))
		}
		if r.Skipped {
			notes = append(notes, "skipped by systemd condition")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Unit, label, r.State, units, strings.Join(notes, "; "))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if s.Approved != nil && len(s.NewServices) > 0 {
		fmt.Printf("\nPending approval (fetched %s):\n", shortRev(s.Fetched.Rev))
		printPendingServices(s.NewServices)
	}
	return nil
}

func serviceRowState(s stacks.Stack, svc stacks.StackManifestService, disabled bool, liveUnits map[string]services.ServiceInfo) (state string, skipped bool, activeState string) {
	if disabled {
		return "disabled", false, ""
	}
	if s.Generation == 0 {
		return "enabled", false, ""
	}
	if !s.Running {
		return "stopped", false, "inactive"
	}
	if s.Frozen {
		return "frozen", false, "active"
	}
	// Check main unit and any grouped units present in the live service list.
	allUnits := append([]string{svc.Unit}, svc.Units...)
	var infos []services.ServiceInfo
	for _, u := range allUnits {
		hostName := hostUnitName(s.Name, u)
		if info, ok := liveUnits[hostName]; ok {
			infos = append(infos, info)
		} else if info, ok := liveUnits[strings.TrimSuffix(hostName, ".service")]; ok {
			infos = append(infos, info)
		}
	}
	if len(infos) == 0 {
		return "enabled", false, ""
	}
	mainInfo := infos[0]
	allSkipped := true
	anyFailed := false
	allHealthy := true
	for _, info := range infos {
		if info.ActiveState == "failed" {
			anyFailed = true
		}
		if !info.Skipped {
			allSkipped = false
			if info.ActiveState != "active" {
				allHealthy = false
			}
		}
	}
	switch {
	case anyFailed:
		return "failed", false, "failed"
	case allSkipped:
		return "skipped", true, mainInfo.ActiveState
	case allHealthy:
		return "active", mainInfo.Skipped, "active"
	default:
		if mainInfo.ActiveState != "" {
			return mainInfo.ActiveState, mainInfo.Skipped, mainInfo.ActiveState
		}
		return "inactive", mainInfo.Skipped, "inactive"
	}
}

func stackGrantsCmd() *cli.Command {
	listAction := func(c *cli.Context) error {
		if c.NArg() != 1 {
			return fmt.Errorf("usage: homelab stacks grants <stack>")
		}
		s, err := getStack(c, c.Args().First())
		if err != nil {
			return err
		}
		return printStackGrants(c, s)
	}
	return &cli.Command{
		Name:      "grants",
		Usage:     "List, decline or approve a stack's manifest grants",
		ArgsUsage: "<stack>",
		Action:    listAction,
		Subcommands: []*cli.Command{
			{
				Name:      "list",
				Usage:     "List a stack's grants, their keys, status, effect and warnings",
				ArgsUsage: "<stack>",
				Action:    listAction,
			},
			{
				Name:      "set",
				Usage:     "Replace the stack's declined grants set (works before and after the first build)",
				ArgsUsage: "<stack> (--decline <grant-key>... | --approve-all)",
				Flags: []cli.Flag{
					&cli.StringSliceFlag{Name: "decline", Usage: "grant key to decline; repeatable"},
					&cli.BoolFlag{Name: "approve-all", Usage: "approve every grant of the stack"},
				},
				Action: stackGrantsSetAction,
			},
			{
				Name:      "decline",
				Usage:     "Decline one or more grants of a stack by key",
				ArgsUsage: "<stack> <grant-key>...",
				Action:    stackGrantsDeclineAction,
			},
			{
				Name:      "approve",
				Usage:     "Approve one or more previously declined grants of a stack by key",
				ArgsUsage: "<stack> <grant-key>...",
				Action:    stackGrantsApproveAction,
			},
		},
	}
}

func stackGrantsSetAction(c *cli.Context) error {
	args, bools, sliceFlags, err := parseArgsAndFlags(c, []string{"approve-all"}, []string{"decline"})
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return fmt.Errorf("usage: homelab stacks grants set <stack> (--decline <grant-key>... | --approve-all)")
	}
	name := args[0]
	approveAll := bools["approve-all"]
	declineVals := sliceFlags["decline"]
	if approveAll && len(declineVals) > 0 {
		return fmt.Errorf("give --decline or --approve-all, not both")
	}
	if !approveAll && len(declineVals) == 0 {
		return fmt.Errorf("give --decline <grant-key> or --approve-all")
	}
	target := []string{}
	if !approveAll {
		target = mergeUnique(nil, declineVals)
	}
	updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/grants"), stacks.StackGrantsSet{Declined: target})
	if err != nil {
		return err
	}
	warnMayFailGrants(c, allStackGrants(*updated), updated.DeclinedGrants)
	var msg string
	if len(updated.DeclinedGrants) == 0 {
		msg = fmt.Sprintf("✔ All grants approved for %s.", name)
	} else {
		msg = fmt.Sprintf("✔ Updated grants for %s (declined: %s).", name, strings.Join(updated.DeclinedGrants, ", "))
	}
	msg += grantEffectSuffix(name, updated)
	return emit(c, updated, msg)
}

func stackGrantsDeclineAction(c *cli.Context) error {
	if c.NArg() < 2 {
		return fmt.Errorf("usage: homelab stacks grants decline <stack> <grant-key>...")
	}
	name := c.Args().Get(0)
	keys := c.Args().Slice()[1:]
	cur, err := getStack(c, name)
	if err != nil {
		return err
	}
	next := mergeUnique(cur.DeclinedGrants, keys)
	updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/grants"), stacks.StackGrantsSet{Declined: next})
	if err != nil {
		return err
	}
	warnMayFailGrants(c, allStackGrants(*updated), keys)
	newlyDeclined := diffStrings(updated.DeclinedGrants, cur.DeclinedGrants)
	if len(newlyDeclined) == 0 {
		return emit(c, updated, fmt.Sprintf("✔ Already declined for %s: %s.", name, strings.Join(keys, ", ")))
	}
	msg := fmt.Sprintf("✔ Declined %s for %s.", strings.Join(newlyDeclined, ", "), name)
	msg += grantEffectSuffix(name, updated)
	return emit(c, updated, msg)
}

func stackGrantsApproveAction(c *cli.Context) error {
	if c.NArg() < 2 {
		return fmt.Errorf("usage: homelab stacks grants approve <stack> <grant-key>...")
	}
	name := c.Args().Get(0)
	keys := c.Args().Slice()[1:]
	cur, err := getStack(c, name)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, g := range allStackGrants(cur) {
		known[g.Key] = true
	}
	for _, k := range keys {
		if !known[k] {
			return fmt.Errorf("stack %q has no grant %q", name, k)
		}
	}
	next := make([]string, 0, len(cur.DeclinedGrants))
	for _, k := range cur.DeclinedGrants {
		if !slices.Contains(keys, k) {
			next = append(next, k)
		}
	}
	updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/grants"), stacks.StackGrantsSet{Declined: next})
	if err != nil {
		return err
	}
	newlyApproved := diffStrings(cur.DeclinedGrants, updated.DeclinedGrants)
	if len(newlyApproved) == 0 {
		return emit(c, updated, fmt.Sprintf("✔ Already approved for %s: %s.", name, strings.Join(keys, ", ")))
	}
	msg := fmt.Sprintf("✔ Approved %s for %s.", strings.Join(newlyApproved, ", "), name)
	msg += grantEffectSuffix(name, updated)
	return emit(c, updated, msg)
}

func grantEffectSuffix(name string, s *stacks.Stack) string {
	if s == nil {
		return ""
	}
	if s.RestartNeeded {
		return fmt.Sprintf(" Restart the stack to apply it: homelab stacks restart %s", name)
	}
	if s.Running {
		return " Applied live."
	}
	return ""
}

func formatGrantFieldValue(kind stacks.StackGrantKind, name, value string) string {
	if value == "" {
		if kind == stacks.StackGrantKindAnnounce && name == "name" {
			return "stack name"
		}
		return "-"
	}
	return value
}

func formatGrantFieldsInline(kind stacks.StackGrantKind, fields []stacks.StackGrantField) string {
	if len(fields) == 0 {
		return "-"
	}
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = f.Name + "=" + formatGrantFieldValue(kind, f.Name, f.Value)
	}
	return strings.Join(parts, "; ")
}

func formatGrantFieldChangeValue(kind stacks.StackGrantKind, f stacks.StackGrantFieldChange) string {
	cur := formatGrantFieldValue(kind, f.Name, f.Value)
	if f.Old != nil {
		return formatGrantFieldValue(kind, f.Name, *f.Old) + " → " + cur
	}
	return cur
}

func formatGrantFieldChangesInline(kind stacks.StackGrantKind, fields []stacks.StackGrantFieldChange) string {
	if len(fields) == 0 {
		return "-"
	}
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = f.Name + "=" + formatGrantFieldChangeValue(kind, f)
	}
	return strings.Join(parts, "; ")
}

func grantFieldHeader(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "_", " "))
}

func printStackGrants(c *cli.Context, s stacks.Stack) error {
	grants := stackGrants(s)
	rows := make([]cliStackGrant, 0, len(grants))
	for _, g := range grants {
		declined := slices.Contains(s.DeclinedGrants, g.Key)
		status := "approved"
		if declined {
			status = "declined"
		} else if s.Approved == nil {
			status = "pending"
		}
		fields := g.Fields
		if fields == nil {
			fields = []stacks.StackGrantField{}
		}
		rows = append(rows, cliStackGrant{
			Key:             g.Key,
			Kind:            g.Kind,
			Subject:         g.Subject,
			Fields:          fields,
			Status:          status,
			Declined:        declined,
			MayFail:         g.MayFail,
			RequiresRestart: g.RequiresRestart,
		})
	}
	if jsonFlag(c) {
		return printJSON(rows)
	}
	if len(rows) == 0 && len(s.NewGrants) == 0 && len(s.GrantChanges) == 0 {
		fmt.Println("No grants.")
		return nil
	}
	if len(rows) > 0 {
		var fieldCols []string
		for _, r := range rows {
			for _, f := range r.Fields {
				if !slices.Contains(fieldCols, f.Name) {
					fieldCols = append(fieldCols, f.Name)
				}
			}
		}
		dedicated := len(fieldCols) <= 4
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		var hdr []string
		hdr = append(hdr, "KEY", "KIND", "SUBJECT")
		if dedicated {
			for _, fn := range fieldCols {
				hdr = append(hdr, grantFieldHeader(fn))
			}
		} else {
			hdr = append(hdr, "FIELDS")
		}
		hdr = append(hdr, "STATUS", "EFFECT", "NOTES")
		fmt.Fprintln(w, strings.Join(hdr, "\t"))
		for _, r := range rows {
			effect := "live"
			if r.RequiresRestart {
				effect = "restart"
			}
			notes := ""
			if r.MayFail {
				if r.Declined {
					notes = "may fail: stack may not start"
				} else {
					notes = "may fail if declined"
				}
			}
			cols := []string{r.Key, string(r.Kind), r.Subject}
			if dedicated {
				byName := make(map[string]string, len(r.Fields))
				for _, f := range r.Fields {
					byName[f.Name] = formatGrantFieldValue(r.Kind, f.Name, f.Value)
				}
				for _, fn := range fieldCols {
					if v, ok := byName[fn]; ok {
						cols = append(cols, v)
					} else {
						cols = append(cols, "-")
					}
				}
			} else {
				cols = append(cols, formatGrantFieldsInline(r.Kind, r.Fields))
			}
			cols = append(cols, r.Status, effect, notes)
			fmt.Fprintln(w, strings.Join(cols, "\t"))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if s.Approved != nil && (len(s.GrantChanges) > 0 || len(s.NewGrants) > 0) {
		fmt.Printf("\nPending approval (fetched %s):\n", shortRev(s.Fetched.Rev))
		if len(s.GrantChanges) > 0 {
			printGrantChanges(s.GrantChanges)
		} else {
			printPendingGrants(s.NewGrants)
		}
	}
	if s.RestartNeeded {
		fmt.Printf("\nRestart needed: homelab stacks restart %s\n", s.Name)
	}
	return nil
}

func printPendingServices(svcs []stacks.StackManifestService) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, svc := range svcs {
		label := svc.Label
		if label == "" {
			label = "-"
		}
		var notes []string
		if svc.Required {
			notes = append(notes, "required")
		}
		if len(svc.Units) > 0 {
			notes = append(notes, "units: "+strings.Join(svc.Units, ", "))
		}
		if len(svc.Needs) > 0 {
			notes = append(notes, "needs: "+strings.Join(svc.Needs, ", "))
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\n", svc.Unit, label, strings.Join(notes, "; "))
	}
	_ = w.Flush()
}

func printPendingGrants(grants []stacks.StackGrant) {
	var fieldCols []string
	for _, g := range grants {
		for _, f := range g.Fields {
			if !slices.Contains(fieldCols, f.Name) {
				fieldCols = append(fieldCols, f.Name)
			}
		}
	}
	dedicated := len(fieldCols) <= 4
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	hdr := []string{"  KIND", "KEY", "SUBJECT"}
	if dedicated {
		for _, fn := range fieldCols {
			hdr = append(hdr, grantFieldHeader(fn))
		}
	} else {
		hdr = append(hdr, "FIELDS")
	}
	hdr = append(hdr, "NOTES")
	fmt.Fprintln(w, strings.Join(hdr, "\t"))
	for _, g := range grants {
		var notes []string
		if g.Reason != "" {
			notes = append(notes, g.Reason)
		}
		if g.MayFail {
			notes = append(notes, "may fail if declined")
		}
		cols := []string{"  " + string(g.Kind), g.Key, g.Subject}
		if dedicated {
			byName := make(map[string]string, len(g.Fields))
			for _, f := range g.Fields {
				byName[f.Name] = formatGrantFieldValue(g.Kind, f.Name, f.Value)
			}
			for _, fn := range fieldCols {
				if v, ok := byName[fn]; ok {
					cols = append(cols, v)
				} else {
					cols = append(cols, "-")
				}
			}
		} else {
			cols = append(cols, formatGrantFieldsInline(g.Kind, g.Fields))
		}
		cols = append(cols, strings.Join(notes, "; "))
		fmt.Fprintln(w, strings.Join(cols, "\t"))
	}
	_ = w.Flush()
}

func printGrantChanges(changes []stacks.StackGrantChange) {
	var fieldCols []string
	for _, c := range changes {
		for _, f := range c.Fields {
			if !slices.Contains(fieldCols, f.Name) {
				fieldCols = append(fieldCols, f.Name)
			}
		}
	}
	dedicated := len(fieldCols) <= 4
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	hdr := []string{"  CHANGE", "KIND", "KEY", "SUBJECT"}
	if dedicated {
		for _, fn := range fieldCols {
			hdr = append(hdr, grantFieldHeader(fn))
		}
	} else {
		hdr = append(hdr, "FIELDS")
	}
	hdr = append(hdr, "NOTES")
	fmt.Fprintln(w, strings.Join(hdr, "\t"))
	for _, c := range changes {
		var notes []string
		if c.Reason != "" {
			notes = append(notes, c.Reason)
		}
		if c.MayFail && c.Change != stacks.GrantChangeRemoved {
			notes = append(notes, "may fail if declined")
		}
		cols := []string{"  " + string(c.Change), string(c.Kind), c.Key, c.Subject}
		if dedicated {
			byName := make(map[string]string, len(c.Fields))
			for _, f := range c.Fields {
				byName[f.Name] = formatGrantFieldChangeValue(c.Kind, f)
			}
			for _, fn := range fieldCols {
				if v, ok := byName[fn]; ok {
					cols = append(cols, v)
				} else {
					cols = append(cols, "-")
				}
			}
		} else {
			cols = append(cols, formatGrantFieldChangesInline(c.Kind, c.Fields))
		}
		cols = append(cols, strings.Join(notes, "; "))
		fmt.Fprintln(w, strings.Join(cols, "\t"))
	}
	_ = w.Flush()
}

func stackServices(s stacks.Stack) []stacks.StackManifestService {
	if s.Approved != nil {
		if len(s.Approved.Services) > 0 {
			return s.Approved.Services
		}
		return synthesizeServices(s.Approved.Manifest)
	}
	if len(s.Fetched.Services) > 0 {
		return s.Fetched.Services
	}
	return synthesizeServices(s.Fetched.Manifest)
}

func synthesizeServices(m stacks.StackManifest) []stacks.StackManifestService {
	if len(m.Health.Units) == 0 {
		return nil
	}
	out := make([]stacks.StackManifestService, 0, len(m.Health.Units))
	for _, u := range m.Health.Units {
		out = append(out, stacks.StackManifestService{Unit: u})
	}
	return out
}

func stackGrants(s stacks.Stack) []stacks.StackGrant {
	if s.Approved != nil {
		return s.Approved.Grants
	}
	return s.Fetched.Grants
}

func allStackGrants(s stacks.Stack) []stacks.StackGrant {
	seen := map[string]bool{}
	var out []stacks.StackGrant
	add := func(list []stacks.StackGrant) {
		for _, g := range list {
			if g.Key != "" && !seen[g.Key] {
				seen[g.Key] = true
				out = append(out, g)
			}
		}
	}
	if s.Approved != nil {
		add(s.Approved.Grants)
	}
	add(s.Fetched.Grants)
	add(s.NewGrants)
	return out
}

func resolveService(svcs []stacks.StackManifestService, raw string) (stacks.StackManifestService, bool) {
	withSvc := raw
	if !strings.Contains(withSvc, ".") {
		withSvc += ".service"
	}
	for _, svc := range svcs {
		if svc.Unit == raw || svc.Unit == withSvc {
			return svc, true
		}
	}
	for _, svc := range svcs {
		for _, u := range svc.Units {
			if u == raw || u == withSvc {
				return svc, true
			}
		}
	}
	return stacks.StackManifestService{}, false
}

func formatService(svcs []stacks.StackManifestService, mainUnit string) string {
	for _, svc := range svcs {
		if svc.Unit == mainUnit {
			all := append([]string{svc.Unit}, svc.Units...)
			if svc.Label != "" {
				return fmt.Sprintf("%s (%s)", svc.Label, strings.Join(all, ", "))
			}
			if len(svc.Units) > 0 {
				return fmt.Sprintf("%s (with %s)", svc.Unit, strings.Join(svc.Units, ", "))
			}
			return svc.Unit
		}
	}
	return mainUnit
}

func formatServiceList(svcs []stacks.StackManifestService, units []string) string {
	parts := make([]string, len(units))
	for i, u := range units {
		parts[i] = formatService(svcs, u)
	}
	return strings.Join(parts, ", ")
}

func confirmDependents(c *cli.Context, svcs []stacks.StackManifestService, subject string, neededBy []string, withDependents bool, apiErr *APIError) (bool, error) {
	if withDependents {
		return true, nil
	}
	if jsonFlag(c) || !stdinIsTerminal() {
		return false, fmt.Errorf("%w (pass --with-dependents to disable them too)", apiErr)
	}
	depsText := formatServiceList(svcs, neededBy)
	if subject != "" {
		fmt.Fprintf(os.Stderr, "%s is needed by: %s.\n", subject, depsText)
	} else {
		fmt.Fprintf(os.Stderr, "Disabled services are needed by: %s.\n", depsText)
	}
	ans, err := readLine("Disable them too? [y/N] ")
	if err != nil {
		return false, fmt.Errorf("%w (pass --with-dependents to disable them too)", apiErr)
	}
	switch strings.ToLower(ans) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

func warnMayFailGrants(c *cli.Context, grants []stacks.StackGrant, keys []string) {
	if jsonFlag(c) || len(keys) == 0 {
		return
	}
	byKey := make(map[string]stacks.StackGrant, len(grants))
	for _, g := range grants {
		byKey[g.Key] = g
	}
	seen := map[string]bool{}
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		if g, ok := byKey[k]; ok && g.MayFail {
			fmt.Fprintf(os.Stderr, "Warning: declining %s may keep the stack from starting.\n", k)
		}
	}
}

func manifestNeedsClosure(svcs []stacks.StackManifestService, mains []string) map[string]bool {
	byUnit := make(map[string]stacks.StackManifestService, len(svcs))
	for _, svc := range svcs {
		byUnit[svc.Unit] = svc
	}
	seen := map[string]bool{}
	queue := make([]string, 0, len(mains))
	for _, u := range mains {
		if !seen[u] {
			seen[u] = true
			queue = append(queue, u)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, need := range byUnit[cur].Needs {
			if !seen[need] {
				seen[need] = true
				queue = append(queue, need)
			}
		}
	}
	return seen
}

func hostUnitName(stack, unit string) string {
	if strings.HasPrefix(unit, stack+"-") {
		return unit
	}
	return stack + "-" + unit
}

func mergeUnique(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	for _, v := range base {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	for _, v := range extra {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func diffStrings(a, b []string) []string {
	var out []string
	for _, v := range a {
		if !slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}

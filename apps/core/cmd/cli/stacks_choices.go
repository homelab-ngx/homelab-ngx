package main

import (
	"errors"
	"fmt"
	"net/http"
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
		empty := []string{}
		chk, _, err := checkDisableServices(c, name, rev, &empty, vals, bools["with-dependents"], "approval cancelled")
		if err != nil {
			return err
		}
		req.Disabled = &chk.Disabled
	}
	if vals := sliceFlags["decline"]; len(vals) > 0 {
		declined := slices.Clone(vals)
		req.Declined = &declined
	}

	approved, err := call[stacks.Stack](c.Context, http.MethodPost, stackPath(name, "/approve"), req)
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
		empty := []string{}
		chk, _, err := checkDisableServices(c, name, "", &empty, disableVals, bools["with-dependents"], "cancelled")
		if err != nil {
			return err
		}
		target = chk.Disabled
	}
	updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/enabled"), stacks.StackEnabledSet{Disabled: &target})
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
	chk, resolved, err := checkDisableServices(c, name, "", nil, targets, bools["with-dependents"], "cancelled")
	if err != nil {
		return err
	}
	updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/enabled"), stacks.StackEnabledSet{Disabled: &chk.Disabled})
	if err != nil {
		return err
	}
	svcs := stackServices(*updated)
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
	chk, resolved, err := checkEnableServices(c, name, targets)
	if err != nil {
		return err
	}
	updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/enabled"), stacks.StackEnabledSet{Disabled: &chk.Disabled})
	if err != nil {
		return err
	}
	svcs := stackServices(*updated)
	newlyEnabled := diffStrings(cur.DisabledServices, updated.DisabledServices)
	if len(newlyEnabled) == 0 {
		return emit(c, updated, fmt.Sprintf("✔ Already enabled in %s: %s.", name, formatServiceList(svcs, resolved)))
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

func checkEnabled(c *cli.Context, name string, in stacks.StackEnabledCheckIn) (*stacks.StackEnabledCheck, error) {
	return call[stacks.StackEnabledCheck](c.Context, http.MethodPost, stackPath(name, "/enabled/check"), in)
}

// checkDisableServices asks the daemon to disable each service in targets on
// top of startDisabled (nil = stored set), collects any other services that
// cascade off with them, and prompts/refuses unless withDeps is set.
func checkDisableServices(c *cli.Context, name, rev string, startDisabled *[]string, targets []string, withDeps bool, cancelMsg string) (*stacks.StackEnabledCheck, []string, error) {
	disabled := startDisabled
	var (
		last     *stacks.StackEnabledCheck
		resolved []string
		switched []string
	)
	for _, raw := range targets {
		chk, err := checkEnabled(c, name, stacks.StackEnabledCheckIn{
			Rev:      rev,
			Disabled: disabled,
			Toggle:   &stacks.StackEnabledToggle{Service: raw, On: false},
		})
		if err != nil {
			return nil, nil, err
		}
		last = chk
		d := slices.Clone(chk.Disabled)
		disabled = &d
		if chk.ToggleTarget != "" && !slices.Contains(resolved, chk.ToggleTarget) {
			resolved = append(resolved, chk.ToggleTarget)
		}
		switched = mergeUnique(switched, chk.Switched)
	}
	extra := diffStrings(switched, resolved)
	if len(extra) > 0 {
		svcs := verdictsToManifestServices(last.Services)
		subject := ""
		if len(resolved) > 0 && startDisabled == nil {
			subject = formatServiceList(svcs, resolved)
		}
		apiErr := &APIError{
			Status: http.StatusConflict,
			Code:   "needed_by",
			Title:  "Conflict",
			Detail: fmt.Sprintf("disabled services are needed by %s", strings.Join(extra, ", ")),
			Ext:    map[string]any{"needed_by": extra},
		}
		ok, cerr := confirmDependents(c, svcs, subject, extra, withDeps, apiErr)
		if cerr != nil {
			return nil, nil, cerr
		}
		if !ok {
			return nil, nil, errors.New(cancelMsg)
		}
	}
	return last, resolved, nil
}

// checkEnableServices asks the daemon to enable each service in targets (and
// any disabled services they need).
func checkEnableServices(c *cli.Context, name string, targets []string) (*stacks.StackEnabledCheck, []string, error) {
	var (
		disabled *[]string
		last     *stacks.StackEnabledCheck
		resolved []string
	)
	for _, raw := range targets {
		chk, err := checkEnabled(c, name, stacks.StackEnabledCheckIn{
			Disabled: disabled,
			Toggle:   &stacks.StackEnabledToggle{Service: raw, On: true},
		})
		if err != nil {
			return nil, nil, err
		}
		last = chk
		d := slices.Clone(chk.Disabled)
		disabled = &d
		if chk.ToggleTarget != "" && !slices.Contains(resolved, chk.ToggleTarget) {
			resolved = append(resolved, chk.ToggleTarget)
		}
	}
	return last, resolved, nil
}

// checkToggleGrants asks the daemon to approve (on=true) or decline (on=false)
// each grant key in keys.
func checkToggleGrants(c *cli.Context, name string, keys []string, on bool) (*stacks.StackEnabledCheck, error) {
	var (
		declined *[]string
		last     *stacks.StackEnabledCheck
	)
	for _, k := range keys {
		chk, err := checkEnabled(c, name, stacks.StackEnabledCheckIn{
			Declined: declined,
			Toggle:   &stacks.StackEnabledToggle{Grant: k, On: on},
		})
		if err != nil {
			return nil, err
		}
		last = chk
		d := slices.Clone(chk.Declined)
		declined = &d
	}
	return last, nil
}

func verdictsToManifestServices(vs []stacks.StackServiceVerdict) []stacks.StackManifestService {
	out := make([]stacks.StackManifestService, len(vs))
	for i, v := range vs {
		out[i] = stacks.StackManifestService{
			Unit:  v.Unit,
			Label: v.Label,
			Units: v.Units,
			Needs: v.Needs,
		}
	}
	return out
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
	updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/enabled"), stacks.StackEnabledSet{Declined: &target})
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
	chk, err := checkToggleGrants(c, name, keys, false)
	if err != nil {
		return err
	}
	updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/enabled"), stacks.StackEnabledSet{Declined: &chk.Declined})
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
	chk, err := checkToggleGrants(c, name, keys, true)
	if err != nil {
		return err
	}
	updated, err := call[stacks.Stack](c.Context, http.MethodPut, stackPath(name, "/enabled"), stacks.StackEnabledSet{Declined: &chk.Declined})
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

func formatGrantFieldValue(kind stacks.StackGrantKind, name stacks.StackGrantFieldName, value string) string {
	if value == "" {
		if kind == stacks.StackGrantKindAnnounce && name == stacks.GrantFieldName {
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
		parts[i] = string(f.Name) + "=" + formatGrantFieldValue(kind, f.Name, f.Value)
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
		parts[i] = string(f.Name) + "=" + formatGrantFieldChangeValue(kind, f)
	}
	return strings.Join(parts, "; ")
}

func grantFieldHeader(name stacks.StackGrantFieldName) string {
	return strings.ToUpper(strings.ReplaceAll(string(name), "_", " "))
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
		var fieldCols []stacks.StackGrantFieldName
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
				byName := make(map[stacks.StackGrantFieldName]string, len(r.Fields))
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
	var fieldCols []stacks.StackGrantFieldName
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
			byName := make(map[stacks.StackGrantFieldName]string, len(g.Fields))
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
	var fieldCols []stacks.StackGrantFieldName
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
			byName := make(map[stacks.StackGrantFieldName]string, len(c.Fields))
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
		return s.Approved.Services
	}
	return s.Fetched.Services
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

package main

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v2"

	"homelab-ngx.com/core/internal/memprofile"
	"homelab-ngx.com/core/internal/metrics"
	"homelab-ngx.com/core/internal/power"
	"homelab-ngx.com/core/internal/powermeter"
	"homelab-ngx.com/core/internal/powerprofile"
)

// systemCmd reboots and powers off the host, and sets its power and memory
// profiles.
func systemCmd() *cli.Command {
	return &cli.Command{
		Name:  "system",
		Usage: "Reboot or power off the host, or set its power or memory profile",
		Subcommands: []*cli.Command{
			powerCmd(power.Reboot, "Stop the stacks, unmount the pools, then reboot", nil),
			powerCmd(power.PowerOff, "Stop the stacks, unmount the pools, then power off", []string{"shutdown"}),
			{
				Name:  "status",
				Usage: "Show active or scheduled power actions and blocking work",
				Action: func(c *cli.Context) error {
					st, err := call[power.PowerStatus](c.Context, http.MethodGet, "/system/power", nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(st)
					}
					printPowerStatus(*st)
					return nil
				},
			},
			profileCmd(),
			memoryCmd(),
			{
				Name:  "cancel",
				Usage: "Cancel a waiting or scheduled reboot or power off",
				Action: func(c *cli.Context) error {
					if st, err := call[power.PowerStatus](c.Context, http.MethodGet, "/system/power", nil); err == nil && st.Deferred != nil {
						if err := send(c.Context, http.MethodDelete, "/system/power/deferred", nil); err != nil {
							return err
						}
						return emit(c, map[string]any{"success": true}, "✔ Canceled waiting power action.")
					}
					if err := send(c.Context, http.MethodDelete, "/system/power/scheduled", nil); err != nil {
						return err
					}
					return emit(c, map[string]any{"success": true}, "✔ Canceled scheduled power action.")
				},
			},
		},
	}
}

func printPowerStatus(st power.PowerStatus) {
	if st.Action != "" {
		fmt.Printf("%s: %s\n", st.Action, phaseText(st.Phase))
		for _, s := range st.Steps {
			fmt.Println(" ", stepText(s))
		}
	}
	if def := st.Deferred; def != nil {
		reason := "waiting for active jobs to finish"
		if def.Wait != nil && def.Wait.Detail != "" {
			reason = def.Wait.Detail
		}
		fmt.Printf("%s waiting for active jobs (job #%d): %s (cancel with: homelab system cancel)\n", def.Action, def.JobID, reason)
	}
	if sch := st.Scheduled; sch != nil {
		fmt.Printf("%s scheduled at %s\n", sch.Action, sch.At.Local().Format("2006-01-02 15:04"))
	}
	if len(st.AffectedJobs) > 0 {
		for _, aj := range st.AffectedJobs {
			label := aj.TargetLabel
			if label == "" {
				label = aj.Action
			}
			prefix := "active job"
			if aj.Severity == power.SeverityCritical {
				prefix = "CRITICAL active job"
			}
			fmt.Printf("%s #%d (%s): %s [%s]: %s\n", prefix, aj.ID, aj.State, label, aj.Action, impactNote(aj.Impact))
		}
	} else {
		for _, b := range st.Busy {
			fmt.Println("running:", b)
		}
	}
	if st.Action == "" && st.Deferred == nil && st.Scheduled == nil && len(st.AffectedJobs) == 0 && len(st.Busy) == 0 {
		fmt.Println("no shutdown under way or scheduled")
	}
}

func impactNote(impact power.PowerImpact) string {
	switch impact {
	case power.ImpactRestore:
		return "interrupting a restore can leave data partially restored and require an explicit retry"
	case power.ImpactDiskOperation:
		return "interrupting a disk operation can leave array data unbalanced or incomplete"
	case power.ImpactBackup:
		return "interrupting a backup stops the copy before completion"
	case power.ImpactHostUpdate:
		return "interrupting a host update stops it before completion"
	case power.ImpactStackOperation:
		return "interrupting a stack operation stops the build or update before completion"
	default:
		return "interrupting this job stops it before completion"
	}
}

// powerPoll is how often a shutdown is followed; a var for tests.
var powerPoll = time.Second

func powerCmd(a power.PowerAction, usage string, aliases []string) *cli.Command {
	return &cli.Command{
		Name:    string(a),
		Aliases: aliases,
		Usage:   usage,
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "yes", Usage: "required: confirm it"},
			&cli.BoolFlag{Name: "wait-for-jobs", Usage: "wait for active jobs to finish before proceeding; holds new scheduled jobs until done or canceled"},
			&cli.BoolFlag{Name: "force", Usage: "go ahead even when it interrupts stack operations, an update or backups; frozen stacks are killed and lose what they held"},
			&cli.BoolFlag{Name: "thaw", Usage: "thaw the frozen stacks, so they stop cleanly"},
			&cli.BoolFlag{Name: "no-wait", Usage: "return once it has started, without following it"},
		},
		Action: func(c *cli.Context) error {
			if !c.Bool("yes") {
				return fmt.Errorf("a %s takes every service down; pass --yes to confirm", a)
			}
			req := power.PowerRequest{
				Action:      a,
				Force:       c.Bool("force"),
				Thaw:        c.Bool("thaw"),
				WaitForJobs: c.Bool("wait-for-jobs"),
			}
			if !req.Force && !req.Thaw {
				if err := askFrozen(c, &req); err != nil {
					return err
				}
			}
			st, err := call[power.PowerStatus](c.Context, http.MethodPost, "/system/power", req)
			if err != nil {
				return err
			}
			if st != nil && st.Deferred != nil {
				if c.Bool("no-wait") || jsonFlag(c) {
					return emit(c, st, fmt.Sprintf("✔ %s queued until active jobs finish (job #%d). Cancel with: homelab system cancel", a, st.Deferred.JobID))
				}
				fmt.Fprintf(os.Stderr, "► %s waiting for active jobs (job #%d). Cancel with: homelab system cancel\n", a, st.Deferred.JobID)
				return followPower(c, a)
			}
			if c.Bool("no-wait") {
				return emit(c, map[string]any{"success": true}, "✔ The "+string(a)+" has started.")
			}
			return followPower(c, a)
		},
	}
}

// stdinIsTerminal reports whether there is someone to ask; a seam for tests.
var stdinIsTerminal = func() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// askFrozen asks what to do with the frozen stacks a shutdown would lose:
// thaw them, cancel, or go on and kill them. Without a terminal to ask on it
// names them and the flags.
func askFrozen(c *cli.Context, req *power.PowerRequest) error {
	st, err := call[power.PowerStatus](c.Context, http.MethodGet, "/system/power", nil)
	if err != nil || len(st.Frozen) == 0 {
		return nil // the daemon refuses with stacks_frozen if one froze since
	}
	names := strings.Join(st.Frozen, ", ")
	refuse := fmt.Errorf("frozen stacks lose what they hold at a %s: %s. Pass --thaw to stop them cleanly, or --force to kill them", req.Action, names)
	if !stdinIsTerminal() {
		return refuse
	}
	fmt.Fprintf(os.Stderr, "Frozen stacks lose what they hold at a %s: %s.\n", req.Action, names)
	for {
		ans, err := readLine("[t]haw them and go on, [c]ancel, or [k]ill them and go on? ")
		if err != nil {
			return refuse
		}
		switch strings.ToLower(ans) {
		case "t", "thaw":
			req.Thaw = true
			return nil
		case "k", "kill":
			req.Force = true
			return nil
		case "c", "cancel", "":
			return fmt.Errorf("the %s was canceled", req.Action)
		}
	}
}

// followPower prints each step as it changes, until the daemon hands the
// host to systemd or stops answering: it goes down with the host.
func followPower(c *cli.Context, a power.PowerAction) error {
	shown := map[string]string{}
	phase := power.PowerPhase("")
	waitDetail := ""
	wasDeferred := false
	for {
		st, err := call[power.PowerStatus](c.Context, http.MethodGet, "/system/power", nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, "✔ The daemon has stopped; the host is going down.")
			return nil
		}
		if st.Deferred != nil {
			wasDeferred = true
			if st.Deferred.Wait != nil && st.Deferred.Wait.Detail != "" && st.Deferred.Wait.Detail != waitDetail {
				waitDetail = st.Deferred.Wait.Detail
				fmt.Fprintln(os.Stderr, "…", waitDetail)
			}
		} else if wasDeferred && st.Phase == power.PhaseIdle {
			return fmt.Errorf("the waiting %s was canceled", a)
		}
		if st.Phase != phase {
			phase = st.Phase
			if phase != power.PhaseIdle {
				fmt.Fprintln(os.Stderr, "►", phaseText(phase))
			}
		}
		for _, s := range st.Steps {
			key := string(s.Kind) + " " + s.Name
			if line := stepText(s); shown[key] != line && s.State != power.StateWaiting {
				shown[key] = line
				fmt.Fprintln(os.Stderr, " ", line)
			}
		}
		switch st.Phase {
		case power.PhaseFailed:
			return fmt.Errorf("%s", st.Error)
		case power.PhaseDown:
			if a == power.PowerOff {
				fmt.Fprintln(os.Stderr, "✔ Powering off.")
			} else {
				fmt.Fprintln(os.Stderr, "✔ Rebooting.")
			}
			return nil
		}
		select {
		case <-c.Context.Done():
			return c.Context.Err()
		case <-time.After(powerPoll):
		}
	}
}

func phaseText(p power.PowerPhase) string {
	switch p {
	case power.PhaseBackups:
		return "stopping the backups"
	case power.PhaseStacks:
		return "stopping the stacks"
	case power.PhaseMounts:
		return "unmounting the pools"
	case power.PhaseDown:
		return "handed to systemd"
	case power.PhaseFailed:
		return "failed"
	}
	return string(p)
}

func stepText(s power.PowerStep) string {
	what, done, doing := "stack "+s.Name, " stopped", "stopping "
	switch s.Kind {
	case power.StepBackup:
		what = "backup " + s.Name
	case power.StepMount:
		what, done, doing = s.Name, " unmounted", "unmounting "
	}
	switch s.State {
	case power.StateDone:
		return "✔ " + what + done
	case power.StateFailed:
		return "✘ " + what + ": " + s.Detail
	case power.StateWorking:
		return "… " + doing + what
	}
	return "· " + what
}

// profileCmd shows and sets the power profile.
func profileCmd() *cli.Command {
	return &cli.Command{
		Name:  "profile",
		Usage: "Show the power profile, how deep the host idles and what keeps it awake",
		Action: func(c *cli.Context) error {
			st, err := call[powerprofile.PowerProfileStatus](c.Context, http.MethodGet, "/system/power-profile", nil)
			if err != nil {
				return err
			}
			if jsonFlag(c) {
				return printJSON(st)
			}
			printProfile(*st)
			// The meter and the comparison are extras: a daemon without
			// them still shows the profile.
			m, _ := call[powermeter.PowerMeter](c.Context, http.MethodGet, "/system/power-meter", nil)
			q := "/metrics/power-profiles?range=7d"
			if m != nil && m.IdleOnly {
				q += "&idle_only=true"
			}
			p, _ := call[metrics.MetricsPowerProfiles](c.Context, http.MethodGet, q, nil)
			for _, l := range powerLines(m, p) {
				fmt.Println(l)
			}
			return nil
		},
		Subcommands: []*cli.Command{{
			Name:      "set",
			Usage:     "Choose power-saver, balanced or performance (flags go before the profile)",
			ArgsUsage: "<power-saver|balanced|performance>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "governor", Usage: "a CPU governor of the driver's, or default for the profile's own"},
				&cli.StringFlag{Name: "wired-sleep", Usage: "drivers whose wired cards may sleep, comma-separated, or none; kept when left out"},
			},
			Action: func(c *cli.Context) error {
				if c.NArg() != 1 {
					return fmt.Errorf("usage: homelab system profile set [--governor NAME] <power-saver|balanced|performance>")
				}
				// The PUT replaces the whole setting: keep the wired cards'
				// drivers unless the flag names them.
				cur, err := call[powerprofile.PowerProfileStatus](c.Context, http.MethodGet, "/system/power-profile", nil)
				if err != nil {
					return err
				}
				in := powerprofile.PowerProfileSettings{Profile: powerprofile.PowerProfile(c.Args().First()), WiredSleep: cur.WiredSleep}
				if g := c.String("governor"); g != "default" {
					in.Governor = g
				}
				if c.IsSet("wired-sleep") {
					in.WiredSleep = []string{}
					if w := c.String("wired-sleep"); w != "none" {
						for _, d := range strings.Split(w, ",") {
							if d = strings.TrimSpace(d); d != "" {
								in.WiredSleep = append(in.WiredSleep, d)
							}
						}
					}
				}
				st, err := call[powerprofile.PowerProfileStatus](c.Context, http.MethodPut, "/system/power-profile", in)
				if err != nil {
					return err
				}
				if jsonFlag(c) {
					return printJSON(st)
				}
				printProfile(*st)
				return nil
			},
		}},
	}
}

// powerLines are the power meter's reading and the average power per
// profile over the last 7 days; either may be nil.
func powerLines(m *powermeter.PowerMeter, p *metrics.MetricsPowerProfiles) []string {
	var out []string
	if m != nil && m.State != powermeter.StateOff {
		line := fmt.Sprintf("meter:    %s, %s", m.Entity, m.State)
		if m.Watts != nil {
			line = fmt.Sprintf("meter:    %.1f W at the wall (%s)", *m.Watts, m.Entity)
		} else if m.Detail != "" {
			line += ": " + m.Detail
		}
		out = append(out, line)
	}
	if p == nil || len(p.Profiles) == 0 {
		return out
	}
	head := "7 days:"
	if p.IdleOnly {
		head = "7 days, idle minutes:"
	}
	out = append(out, head)
	w := func(n metrics.Num) string {
		if math.IsNaN(float64(n)) {
			return "-"
		}
		return fmt.Sprintf("%.1f W", float64(n))
	}
	for _, r := range p.Profiles {
		over := fmt.Sprintf("%.1f h", float64(r.Minutes)/60)
		if r.Minutes < 60 {
			over = fmt.Sprintf("%d min", r.Minutes)
		}
		out = append(out, fmt.Sprintf("  %-12s wall %-8s cpu %-8s over %s", r.Profile, w(r.Wall), w(r.CPU), over))
	}
	return out
}

func printProfile(st powerprofile.PowerProfileStatus) {
	gov := st.Governor
	if gov == "" {
		gov = "the profile's"
	}
	fmt.Printf("profile:  %s\n", st.Profile)
	if st.Driver != "" {
		fmt.Printf("governor: %s (%s; %s)\n", gov, st.Driver, strings.Join(st.Governors, ", "))
	}
	if st.ReadOnly {
		fmt.Println("read only: the host does not run the OS Image")
	}
	idle := st.Idle
	line := fmt.Sprintf("idle:     %.0f%% over %.0f s", 100*(1-idle.Active), idle.WindowSeconds)
	if idle.Deepest != "" {
		line += ", deepest package state " + idle.Deepest
	}
	if idle.Watts != nil {
		line += fmt.Sprintf(", %.1f W", *idle.Watts)
	}
	fmt.Println(line)
	for _, s := range idle.CPUStates {
		fmt.Printf("  %-10s %5.1f%%\n", s.Name, 100*s.Share)
	}
	for _, s := range idle.PackageStates {
		fmt.Printf("  %-10s %5.1f%%\n", s.Name, 100*s.Share)
	}
	for _, t := range st.Tunables {
		v := t.Value
		if v == "" {
			v = "boot value"
		}
		line := fmt.Sprintf("  %-16s %-11s %s", t.Name, t.State, v)
		if t.Refused > 0 {
			line += fmt.Sprintf(" (%d of %d refused)", t.Refused, t.Files)
		}
		if t.Detail != "" {
			line += ": " + t.Detail
		}
		fmt.Println(line)
	}
	for _, b := range st.Blockers {
		name := strings.TrimSpace(strings.Join([]string{b.ID, b.Driver, b.Name}, " "))
		if b.Kind == powerprofile.BlockerWired {
			fmt.Printf("awake: %s %s (%s); --wired-sleep %s lets it sleep\n", b.Device, name, b.Kind, b.Driver)
			continue
		}
		fmt.Printf("awake: %s %s (%s); %s turns it off\n", b.Device, name, b.Kind, b.Fix)
	}
	for _, w := range st.Wired {
		sleep := "kept awake"
		if w.Sleep {
			sleep = "may sleep"
		}
		l1 := w.L1
		if l1 == "" {
			l1 = "no ASPM"
		}
		fmt.Printf("wired: %s %s %s %s, %s, L1 %s, %d rx missed\n", w.Device, w.ID, w.Driver, w.Iface, sleep, l1, w.RxMissed)
	}
}

// memoryCmd shows and sets the memory profile.
func memoryCmd() *cli.Command {
	return &cli.Command{
		Name:  "memory",
		Usage: "Show the memory profile, the spare RAM and compressed swap",
		Action: func(c *cli.Context) error {
			st, err := call[memprofile.MemoryProfileStatus](c.Context, http.MethodGet, "/system/memory-profile", nil)
			if err != nil {
				return err
			}
			if jsonFlag(c) {
				return printJSON(st)
			}
			printMemory(*st)
			return nil
		},
		Subcommands: []*cli.Command{{
			Name:      "set",
			Usage:     "Choose off (minimal), balanced or generous",
			ArgsUsage: "<off|balanced|generous>",
			Action: func(c *cli.Context) error {
				if c.NArg() != 1 {
					return fmt.Errorf("usage: homelab system memory set <off|balanced|generous>")
				}
				in := memprofile.MemoryProfileSettings{Profile: memprofile.MemoryProfile(c.Args().First())}
				st, err := call[memprofile.MemoryProfileStatus](c.Context, http.MethodPut, "/system/memory-profile", in)
				if err != nil {
					return err
				}
				if jsonFlag(c) {
					return printJSON(st)
				}
				printMemory(*st)
				return nil
			},
		}},
	}
}

// gib is a byte count in GiB to one decimal.
func gib(n int64) string { return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30)) }

func printMemory(st memprofile.MemoryProfileStatus) {
	fmt.Printf("profile:   %s\n", st.Profile)
	if st.ReadOnly {
		fmt.Println("read only: the host does not run the OS Image")
	}
	sp := st.Spare
	fmt.Printf("spare:     %s of %s (working set %s from %s, floor %s)\n",
		gib(sp.Spare), gib(sp.Total), gib(sp.WorkingSet), sp.Source, gib(sp.Floor))
	fmt.Printf("available: %s\n", gib(st.Available))
	if z := st.Zram; z.Active {
		line := fmt.Sprintf("zram:      %s stored in %s (%s, %s max)", gib(z.Stored), gib(z.MemUsed), z.Algorithm, gib(z.DiskSize))
		if z.Compressed > 0 {
			line += fmt.Sprintf(", %.1fx", float64(z.Stored)/float64(z.Compressed))
		}
		fmt.Println(line)
	}
	fmt.Printf("swap:      %s of %s in use\n", gib(st.Swap.Used), gib(st.Swap.Total))
	if st.Pressure == memprofile.PressureBackedOff {
		fmt.Println("pressure:  backed off; preloading stops, backups get less room, and builds and scratch go to disk")
	}
	for _, t := range st.Tunables {
		v := t.Value
		if v == "" {
			v = "boot value"
		}
		line := fmt.Sprintf("  %-18s %-11s %s", t.Name, t.State, v)
		if t.Detail != "" {
			line += ": " + t.Detail
		}
		fmt.Println(line)
	}
}

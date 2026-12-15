package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/logging"
	"homelab-ngx.com/core/internal/power"
	"homelab-ngx.com/core/internal/system"
	"homelab-ngx.com/core/internal/sysupdates"
)

// cliVersion is this CLI's version: the core extension in use, whose file
// name carries the release (no build can know it in advance).
func cliVersion() string {
	v, c := system.BuildInfo()
	if c == "" {
		return v
	}
	if len(c) > 12 {
		c = c[:12]
	}
	return fmt.Sprintf("%s (commit %s)", v, c)
}

// printVersions is --version: the CLI's, the running daemon's and the booted
// image's versions, which differ while an update is half done (a core
// switched before the daemon restarted, or a staged image before a reboot).
func printVersions(c *cli.Context) {
	cliV, _ := system.BuildInfo()
	daemonV := "unreachable"
	ctx, cancel := context.WithTimeout(c.Context, 2*time.Second)
	defer cancel()
	if d, err := call[system.Version](ctx, http.MethodGet, "/version", nil); err == nil {
		daemonV = d.Version
	}
	image := sysupdates.BootedImage()
	if image == "" {
		image = "unavailable (not an OS Image host)"
	}
	fmt.Printf("CLI:      %s\n", cliVersion())
	fmt.Printf("Daemon:   %s\n", daemonV)
	fmt.Printf("OS Image: %s\n", image)
	if daemonV != "unreachable" && daemonV != cliV {
		fmt.Println("Note: The daemon is running a different Live Extension version than this CLI; it has not restarted since the Live Extension changed.")
	}
}

func main() {
	logging.InitCLI()
	cli.VersionPrinter = printVersions
	app := &cli.App{
		Name:                 "homelab",
		Usage:                "Manage homelab services, backups, storage, stacks, and host updates",
		Version:              cliVersion(),
		EnableBashCompletion: true,
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "json",
				Usage: "output as JSON",
			},
		},
		Commands: []*cli.Command{
			servicesCmd(),
			backupCmd(),
			authCmd(),
			configCmd(),
			daemonCmd(),
			doctorCmd(),
			jobsCmd(),
			marketplaceCmd(),
			notifyCmd(),
			stacksCmd(),
			systemCmd(),
			storageCmd(),
			hostCmd(),
			updateCmd(),
			completionCmd(),
		},
		Action: func(c *cli.Context) error {
			if c.Args().First() == "" {
				return cli.ShowAppHelp(c)
			}
			return fmt.Errorf("unknown command %q; run 'homelab help'", c.Args().First())
		},
	}

	if err := app.Run(os.Args); err != nil {
		renderError(os.Stderr, jsonRequested(os.Args[1:]), err)
		os.Exit(1)
	}
}

// ── helpers ──────────────────────────────────────────────────────────────────

func die(format string, args ...any) {
	renderError(os.Stderr, jsonRequested(os.Args[1:]), fmt.Errorf(format, args...))
	os.Exit(1)
}

func jsonRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--json" {
			return true
		}
	}
	return false
}

func jsonFlag(c *cli.Context) bool {
	for _, ctx := range c.Lineage() {
		if ctx.Bool("json") {
			return true
		}
	}
	return false
}

// ── update ───────────────────────────────────────────────────────────────────

func updateCmd() *cli.Command {
	return &cli.Command{
		Name:  "update",
		Usage: "Inspect, download, build, and install OS Image and Live Extension updates",
		Subcommands: []*cli.Command{
			{
				Name:  "status",
				Usage: "Show active, staged, pending, and fallback OS Image and Live Extension versions",
				Action: func(c *cli.Context) error {
					st, err := call[sysupdates.ImageStatus](c.Context, http.MethodGet, "/system-updates/image", nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(st)
					}
					var scheduled *power.PowerScheduled
					if p, err := call[power.PowerStatus](c.Context, http.MethodGet, "/system/power", nil); err == nil {
						scheduled = p.Scheduled
					}
					printUpdateStatus(*st, scheduled, extensionStatus(c.Context, *st))
					return nil
				},
			},
			{
				Name:  "check",
				Usage: "Check the release server for a newer release without downloading or staging",
				Action: func(c *cli.Context) error {
					st, err := call[sysupdates.ImageStatus](c.Context, http.MethodPost, "/system-updates/image/check", nil)
					if err != nil {
						return err
					}
					if jsonFlag(c) {
						return printJSON(st)
					}
					var scheduled *power.PowerScheduled
					if p, err := call[power.PowerStatus](c.Context, http.MethodGet, "/system/power", nil); err == nil {
						scheduled = p.Scheduled
					}
					printUpdateStatus(*st, scheduled, extensionStatus(c.Context, *st))
					return nil
				},
			},
			{
				Name:  "download",
				Usage: "Check for a newer release, download it, and stage it without installing",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "version", Usage: "download a specific release version (for example 0.7.19)"},
				},
				Action: func(c *cli.Context) error {
					var body any
					if v := c.String("version"); v != "" {
						body = map[string]string{"version": v}
					}
					return runDeploy(c, "/system-updates/image/download", body)
				},
			},
			{
				Name:   "build",
				Usage:  "Build the OS Image and Live Extension from main and stage them",
				Action: func(c *cli.Context) error { return runDeploy(c, "/system-updates/image/build", nil) },
			},
			{
				Name:    "extension",
				Aliases: []string{"core"},
				Usage:   "Install the newest staged Live Extension without rebooting (restarts System Services)",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "now", Usage: "update immediately without waiting for active jobs to finish"},
				},
				Action: func(c *cli.Context) error {
					var body any
					if c.Bool("now") {
						body = map[string]bool{"wait_for_jobs": false}
					}
					return runDeploy(c, "/system-updates/image/core", body)
				},
			},
			{
				Name:  "image",
				Usage: "Write the newest staged OS Image to the inactive slot. Reboot to activate it.",
				Flags: []cli.Flag{&cli.StringFlag{Name: "reboot", Usage: `"now" or a time today such as 03:30. Omit to leave the reboot unscheduled.`}},
				Action: func(c *cli.Context) error {
					return runDeploy(c, "/system-updates/image/install", map[string]string{"reboot": c.String("reboot")})
				},
			},
		},
	}
}

type extensionVersions struct {
	active, restart, reboot           string
	fallback, failed, unknown, staged []string
}

// The daemon remembers its startup version. Core.Active is the symlink
// selected on disk, which changes before the services restart.
func extensionStatus(ctx context.Context, st sysupdates.ImageStatus) extensionVersions {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	core := st.Core
	v := extensionVersions{
		staged: slices.Clone(core.Available),
		failed: slices.Clone(core.Failed),
	}
	if core.Running != "" {
		v.active = core.Running
	} else if d, err := call[system.Version](ctx, http.MethodGet, "/version", nil); err == nil && d.Version != "dev" {
		v.active = d.Version
	}
	selected := slices.Index(core.Installed, core.Active)
	if core.PendingRestart != "" && core.PendingRestart != v.active {
		v.restart = core.PendingRestart
	} else if selected >= 0 && v.active != "" && core.Active != v.active {
		v.restart = core.Active
	}
	for i, version := range core.Installed {
		switch {
		case version == v.active || version == v.restart || version == core.FellBackFrom || slices.Contains(v.failed, version):
			continue
		case v.active != "" && selected >= 0 && i > selected:
			v.fallback = append(v.fallback, version)
		default:
			v.unknown = append(v.unknown, version)
		}
	}
	if core.PendingReboot != "" {
		v.reboot = core.PendingReboot
		v.staged = slices.DeleteFunc(v.staged, func(s string) bool { return s == core.PendingReboot })
	} else if st.PendingReboot && len(v.staged) > 0 && v.staged[0] != core.FellBackFrom && deferredExtension(ctx, st) {
		v.reboot, v.staged = v.staged[0], v.staged[1:]
	}
	return v
}

// A combined install that finished at the image step left the newest
// staged extension for boot. A later download can replace that candidate,
// so only use the latest operation and check the boot selection.
func deferredExtension(ctx context.Context, st sysupdates.ImageStatus) bool {
	deploys, err := call[[]sysupdates.CoreDeploy](ctx, http.MethodGet, "/system-updates/deploys", nil)
	if err != nil || len(*deploys) == 0 {
		return false
	}
	d := (*deploys)[0]
	if d.Kind != sysupdates.KindInstall || d.Result != sysupdates.DeployHealthy || d.Step != sysupdates.StepInstall || d.Unchanged {
		return false
	}
	target := st.Oneshot
	if target == "" {
		target = st.Default
	}
	for _, image := range st.Installed {
		if image.State == "bad" || (target != "" && image.Version != target) {
			continue
		}
		return image.Version == d.Version && image.Version != st.Booted && (image.State == "pending" || image.State == "good")
	}
	return false
}

func printUpdateStatus(st sysupdates.ImageStatus, scheduled *power.PowerScheduled, ext extensionVersions) {
	fmt.Println("OS Image")
	booted := st.Booted
	if booted == "" {
		booted = "Unknown"
	}
	fmt.Printf("  Active:          %s\n", booted)
	bootedIdx := slices.IndexFunc(st.Installed, func(v sysupdates.ImageVersion) bool {
		return v.Version == st.Booted || v.State == "booted"
	})
	var pending, fallback, failed []string
	for i, v := range st.Installed {
		if v.Version == st.Booted || v.State == "booted" {
			continue
		}
		switch v.State {
		case "pending":
			entry := v.Version
			if v.TriesLeft > 0 {
				entry = fmt.Sprintf("%s (%d tries left)", v.Version, v.TriesLeft)
			}
			pending = append(pending, entry)
		case "good":
			if st.PendingReboot && bootedIdx >= 0 && i < bootedIdx {
				pending = append(pending, v.Version)
			} else {
				fallback = append(fallback, v.Version)
			}
		case "bad":
			failed = append(failed, v.Version)
		default:
			fallback = append(fallback, fmt.Sprintf("%s (%s)", v.Version, v.State))
		}
	}
	if len(pending) > 0 {
		fmt.Printf("  Pending reboot:  %s\n", strings.Join(pending, ", "))
	}
	if len(fallback) > 0 {
		fmt.Printf("  Fallback:        %s\n", strings.Join(fallback, ", "))
	}
	if len(failed) > 0 {
		fmt.Printf("  Failed:          %s\n", strings.Join(failed, ", "))
	}
	if st.FellBackFrom != "" {
		fmt.Printf("  Fell back from:  %s\n", st.FellBackFrom)
	}
	if len(st.Available) > 0 {
		fmt.Printf("  Staged:          %s (install with: homelab update image)\n", strings.Join(st.Available, ", "))
	}
	if st.Default != "" {
		fmt.Printf("  Default boot:    %s\n", st.Default)
	}
	if st.Oneshot != "" {
		fmt.Printf("  Next boot:       %s (one-time)\n", st.Oneshot)
	}
	if st.BootCheck != "" {
		fmt.Printf("  Boot check:      %s\n", st.BootCheck)
	}

	fmt.Println()
	fmt.Println("Live Extension")
	if ext.active == "" {
		ext.active = "Unknown"
	}
	fmt.Printf("  Active:          %s\n", ext.active)
	if ext.restart != "" {
		fmt.Printf("  Pending restart: %s\n", ext.restart)
	}
	if ext.reboot != "" {
		fmt.Printf("  Pending reboot:  %s\n", ext.reboot)
	}
	if len(ext.fallback) > 0 {
		fmt.Printf("  Fallback:        %s\n", strings.Join(ext.fallback, ", "))
	}
	if len(ext.failed) > 0 {
		fmt.Printf("  Failed:          %s\n", strings.Join(ext.failed, ", "))
	}
	if len(ext.unknown) > 0 {
		fmt.Printf("  Unknown:         %s\n", strings.Join(ext.unknown, ", "))
	}
	if st.Core.FellBackFrom != "" {
		fmt.Printf("  Fell back from:  %s\n", st.Core.FellBackFrom)
	}
	if len(ext.staged) > 0 {
		hint := ""
		if ext.reboot == "" && ext.restart == "" {
			hint = " (install with: homelab update extension)"
		}
		fmt.Printf("  Staged:          %s%s\n", strings.Join(ext.staged, ", "), hint)
	}

	fmt.Println()
	fmt.Println("Release")
	switch r := st.Release; {
	case r.Error != "":
		fmt.Printf("  Check failed:    %s\n", r.Error)
	case r.Latest != "" && r.Image != "":
		fmt.Printf("  Available:       %s (OS Image %s)\n", r.Latest, r.Image)
	case r.Latest != "":
		fmt.Printf("  Available:       %s\n", r.Latest)
	default:
		fmt.Println("  Available:       Not checked")
	}

	if scheduled != nil {
		fmt.Println()
		fmt.Printf("Scheduled %s: %s (cancel with: homelab system cancel)\n", scheduled.Action, scheduled.At.Local().Format("2006-01-02 15:04"))
	}
}

// deployPoll is how often runDeploy asks for the result; deployWait is how
// long it puts up with a daemon that does not answer (a Live Extension update
// restarts it).
var (
	deployPoll = 2 * time.Second
	deployWait = 10 * time.Minute
)

// waitQueuedDeployJob follows a queued update job until it starts its deploy
// record or finishes early (for example, when canceled while waiting).
func waitQueuedDeployJob(c *cli.Context, jobID int64) (int64, error) {
	lastDetail := ""
	for {
		jb, err := call[jobs.Job](c.Context, http.MethodGet, fmt.Sprintf("/jobs/%d", jobID), nil)
		if err != nil {
			return 0, err
		}
		if jb.Links.FeatureRecordKind == "core_deploy" && jb.Links.FeatureRecordID != "" {
			if id, perr := strconv.ParseInt(jb.Links.FeatureRecordID, 10, 64); perr == nil && id > 0 {
				return id, nil
			}
		}
		if jb.State == jobs.StateQueued && !jsonFlag(c) {
			detail := "Waiting for active jobs to finish."
			if jb.Wait != nil && jb.Wait.Detail != "" {
				detail = jb.Wait.Detail
			}
			if detail != lastDetail {
				lastDetail = detail
				fmt.Fprintf(os.Stderr, "► Queued (job #%d): %s (cancel with: homelab jobs cancel %d)\n", jobID, detail, jobID)
			}
		}
		if jb.State.IsTerminal() {
			if jb.State == jobs.StateCanceled {
				return 0, fmt.Errorf("update job #%d was canceled", jobID)
			}
			if jb.State.IsFailure() {
				msg := jb.State.DisplayLabel()
				if jb.Error != nil && jb.Error.Message != "" {
					msg = jb.Error.Message
				}
				return 0, fmt.Errorf("update job #%d failed: %s", jobID, msg)
			}
			return 0, nil
		}
		select {
		case <-c.Context.Done():
			return 0, c.Context.Err()
		case <-time.After(deployPoll):
		}
	}
}

// runDeploy starts an update operation and follows it to its result. The
// daemon restarts during a Live Extension update, so a failed call is retried.
func runDeploy(c *cli.Context, path string, body any) error {
	started, err := call[sysupdates.CoreDeploy](c.Context, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	stepLabel, silentSince := "", time.Now()
	if started.Phase == "Queued" && started.JobId != nil {
		deployID, err := waitQueuedDeployJob(c, *started.JobId)
		if err != nil {
			return err
		}
		if deployID > 0 {
			started.Id = deployID
		}
	}
	for {
		select {
		case <-c.Context.Done():
			return c.Context.Err()
		case <-time.After(deployPoll):
		}
		list, err := call[[]sysupdates.CoreDeploy](c.Context, http.MethodGet, "/system-updates/deploys", nil)
		if err != nil {
			if time.Since(silentSince) > deployWait {
				return fmt.Errorf("daemon did not respond for %s: %w", deployWait, err)
			}
			continue
		}
		silentSince = time.Now()
		var d *sysupdates.CoreDeploy
		for i := range *list {
			if (*list)[i].Id == started.Id {
				d = &(*list)[i]
			}
		}
		if d == nil {
			return fmt.Errorf("update %d is no longer listed by the daemon", started.Id)
		}
		if label := deployStepLabel(*d); label != "" && label != stepLabel && !jsonFlag(c) {
			stepLabel = label
			fmt.Fprintln(os.Stderr, "►", stepLabel)
		}
		if d.Result == sysupdates.DeployRunning {
			continue
		}
		if err := printDeploy(c, *d); err != nil {
			return err
		}
		if d.Result != sysupdates.DeployHealthy {
			return cli.Exit("", 1)
		}
		return nil
	}
}

func deployStepLabel(d sysupdates.CoreDeploy) string {
	if d.RollingBack {
		return "Rolling back to previous version"
	}
	switch d.Step {
	case sysupdates.StepFetch:
		return "Fetching source"
	case sysupdates.StepBuild:
		return "Building update"
	case sysupdates.StepPrepare:
		return "Staging update"
	case sysupdates.StepVerify:
		return "Verifying signature"
	case sysupdates.StepDownload:
		return "Downloading release"
	case sysupdates.StepInstall:
		return "Installing OS Image for next reboot"
	case sysupdates.StepApply:
		return "Applying Live Extension"
	case sysupdates.StepRestart:
		return "Restarting System Services"
	case sysupdates.StepHealth:
		return "Running health check"
	}
	return d.Phase
}

func deployKindLabel(kind string) string {
	switch kind {
	case sysupdates.KindCoreUpdate:
		return "Live Extension update"
	case sysupdates.KindImageUpdate:
		return "OS Image update"
	case sysupdates.KindDownload:
		return "Release download"
	case sysupdates.KindBuild:
		return "Update build"
	case sysupdates.KindInstall:
		return "Host update"
	default:
		return kind
	}
}

func deployResultLabel(d sysupdates.CoreDeploy) string {
	if d.Result == sysupdates.DeployHealthy && d.Unchanged {
		return "Up to date"
	}
	switch d.Result {
	case sysupdates.DeployHealthy:
		return "Completed"
	case sysupdates.DeployRolledBack:
		return "Rolled back"
	case sysupdates.DeployBuildFailed:
		return "Build failed"
	case sysupdates.DeployFailed:
		return "Failed"
	case sysupdates.DeployInterrupted:
		return "Interrupted"
	default:
		return d.Result
	}
}

// printDeploy prints a finished update: the record as JSON, or labeled fields.
func printDeploy(c *cli.Context, d sysupdates.CoreDeploy) error {
	if jsonFlag(c) {
		return printJSON(d)
	}
	rev := d.Rev
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if d.Version != "" {
		rev = d.Version
	}
	fmt.Printf("Operation: %s\n", deployKindLabel(d.Kind))
	if rev != "" {
		fmt.Printf("Version:   %s\n", rev)
	}
	fmt.Printf("Result:    %s\n", deployResultLabel(d))
	if d.Reason != "" {
		fmt.Printf("Reason:    %s\n", d.Reason)
	}
	for _, u := range d.FailedUnits {
		fmt.Printf("Failed unit: %s\n", u)
	}
	return nil
}

// ── completion ───────────────────────────────────────────────────────────────

func completionCmd() *cli.Command {
	return &cli.Command{
		Name:  "completion",
		Usage: "Generate shell completion script",
		Subcommands: []*cli.Command{
			{
				Name:  "bash",
				Usage: "Generate bash completion script",
				Action: func(c *cli.Context) error {
					fmt.Println(`# Add to ~/.bashrc:
# eval "$(homelab completion bash)"
_homelab() {
    COMPREPLY=($(homelab "${COMP_WORDS[@]:1}" --generate-bash-completion 2>/dev/null))
    return 0
}
complete -F _homelab homelab`)
					return nil
				},
			},
			{
				Name:  "zsh",
				Usage: "Generate zsh completion script",
				Action: func(c *cli.Context) error {
					fmt.Println(`# Add to ~/.zshrc:
# autoload -U compinit && compinit  (required once in ~/.zshrc)
# eval "$(homelab completion zsh)"
_homelab() {
    local -a completions
    completions=(${(f)"$(homelab ${words[2,-1]} --generate-bash-completion 2>/dev/null)"})
    compadd -a completions
}
compdef _homelab homelab`)
					return nil
				},
			},
		},
	}
}

// ── input helpers ────────────────────────────────────────────────────────────

func readLine(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func readPassword(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	if err := exec.Command("stty", "-F", "/dev/tty", "-echo").Run(); err != nil {
		return "", fmt.Errorf("stty -echo: %w", err)
	}
	defer func() { _ = exec.Command("stty", "-F", "/dev/tty", "echo").Run() }()
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	fmt.Fprintln(os.Stderr)
	return strings.TrimSpace(line), nil
}

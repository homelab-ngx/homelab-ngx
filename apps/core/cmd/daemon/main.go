// Command homelab-daemon is the privileged homelab orchestrator: stacks,
// backups, storage and the HTTP API on a unix socket.
//
// main is a linear composition root: every dependency is constructed here and
// handed to its consumer explicitly.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/ask"
	"homelab-ngx.com/core/internal/audit"
	"homelab-ngx.com/core/internal/auth"
	"homelab-ngx.com/core/internal/backups"
	"homelab-ngx.com/core/internal/cloudflare"
	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/config"
	"homelab-ngx.com/core/internal/configstore"
	"homelab-ngx.com/core/internal/drafts"
	"homelab-ngx.com/core/internal/hostcfg"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/installer"
	"homelab-ngx.com/core/internal/journal"
	"homelab-ngx.com/core/internal/llm"
	logging "homelab-ngx.com/core/internal/logging"
	"homelab-ngx.com/core/internal/marketplace"
	"homelab-ngx.com/core/internal/memprofile"
	"homelab-ngx.com/core/internal/metrics"
	"homelab-ngx.com/core/internal/nixbuild"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/power"
	"homelab-ngx.com/core/internal/powermeter"
	"homelab-ngx.com/core/internal/powerprofile"
	"homelab-ngx.com/core/internal/services"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/storage/bcachefs"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/system"
	"homelab-ngx.com/core/internal/systemd"
	"homelab-ngx.com/core/internal/sysupdates"
)

const defaultConfigPath = "/etc/homelab-daemon/config.json"

func main() {
	logging.Init()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "check-config":
			os.Exit(runCheckConfig(os.Args[2:]))
		case "openapi":
			os.Exit(runOpenAPI(os.Args[2:], os.Stdout))
		case "core-deploy":
			os.Exit(runCoreDeploy(os.Args[2:]))
		}
	}
	configPath := flag.String("config", defaultConfigPath, "nix-rendered config.json")
	flag.Parse()
	if err := run(*configPath); err != nil {
		logging.Logger("api").Error("homelab-daemon exiting", "error", err)
		os.Exit(1)
	}
}

// crashNoticeAfter is how long a daemon restarted after a crash must stay up
// before it says so.
const crashNoticeAfter = time.Minute

func run(configPath string) error {
	log := logging.Logger("api")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// ── Config + store ──────────────────────────────────────────────────
	nix, err := config.LoadNix(configPath) // fail fast: nix/Go drift must not boot half-configured
	if err != nil {
		return err
	}
	// The installer stick runs only the installer: no store, stacks or
	// host settings of its own.
	if hostcfg.Detect("/etc/os-release") == hostcfg.ManagedImage && installer.Active() {
		return runInstaller(ctx, nix.Paths.Socket, log)
	}
	if err := os.MkdirAll(filepath.Dir(nix.Paths.DB), 0o750); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	st, err := store.Open(ctx, nix.Paths.DB, store.Options{Migrate: true})
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	serverID, err := st.EnsureServerID(ctx)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("ensure server id: %w", err)
	}
	log.Info("server identity ready", "server_id", serverID)

	cfg := config.NewManager(configPath, configstore.New(st))
	if err := cfg.Load(ctx); err != nil {
		_ = st.Close()
		return fmt.Errorf("load config: %w", err)
	}

	// ── Crash detection ─────────────────────────────────────────────────
	// clean_shutdown_at is set on a clean exit and blanked while running, so
	// a crash leaves it blank. A fresh database has no row yet and no history
	// to judge, so only one that has run before can report a crash.
	prev, ranBefore, _ := st.Meta(ctx, store.MetaCleanShutdown)
	crashed := ranBefore && prev == ""
	if err := st.SetMeta(ctx, store.MetaCleanShutdown, ""); err != nil {
		log.Warn("could not clear clean-shutdown marker", "error", err)
	}

	// ── Build ───────────────────────────────────────────────────────────
	var r cmdrunner.Runner = cmdrunner.OS{}
	// Nix builds go through nix-daemon, so they run in its unit, under its
	// limits (the memory profile's, and half the CPUs), not in this one.
	// The nix clients' evaluation runs in nix-eval.slice; both are in
	// nix.slice, which holds half the CPUs and weighs less than the stacks.
	if store := nixbuild.UseDaemon(nixbuild.Socket); store != "daemon" {
		log.Warn("nix builds run outside nix-daemon", "nix_remote", store)
	}
	if hostcfg.Detect("/etc/os-release") == hostcfg.ManagedImage {
		if q, err := nixbuild.CapCPU(ctx, r, runtime.NumCPU()); err != nil {
			log.Warn("nix builds' CPU quota not set", "error", err)
		} else {
			r = nixbuild.InSlice(r)
			log.Info("nix builds' CPU quota set", "slice", nixbuild.Slice, "eval_slice", nixbuild.EvalSlice,
				"cpu_quota", q, "cpu_weight", nixbuild.Weight)
		}
		if m, err := nixbuild.MoveDaemon(ctx, r, nixbuild.CgroupRoot); err != nil {
			log.Warn("nix-daemon not moved to its slice", "slice", nixbuild.Slice, "error", err)
		} else {
			log.Info("nix-daemon's slice", "slice", nixbuild.Slice, "state", string(m))
		}
	}
	stackLog := logging.Logger("stacks")
	stackHost := stacks.DefaultHost(r, nix.Paths.Cache())
	stackHost.DraftsDir = filepath.Join(nix.Paths.StateDir, "drafts")
	stackHost.Relay = stacks.NewDiscoveryRelay(stackLog)
	stackHost.Tunnel = stacks.NewMcastTunnel(stackLog)
	stackHost.Announcer = stacks.NewAnnouncer(stackLog)
	// Notifications always populate the dashboard tray; configured external
	// channels deliver off-host as well. The age key seals channel tokens.
	linkBase := os.Getenv("HOMELAB_LINK_BASE")
	channels := notifications.NewChannels(st, stackHost.AgeKeyFile)
	notify := notifications.New(notifications.Config{Targets: channels, LinkBase: linkBase}, notifications.NewDBStore(st), nil)
	if notify.Enabled() {
		log.Info("notifier configured")
	} else {
		log.Info("notifier not configured")
	}

	sd := systemd.New(r)
	sysMod := sysupdates.New(r, nix.Paths.StateDir)
	sysMod.SetNotifier(notify)
	// Only a host on the image has updates.
	sysMod.SetImage(hostcfg.Detect("/etc/os-release") == hostcfg.ManagedImage)
	if exe, err := os.Executable(); err == nil {
		sysMod.SetDeploy(sysupdates.DeployConfig{
			Source: os.Getenv("HOMELAB_CORE_SOURCE"), Socket: nix.Paths.Socket, Exe: exe,
		})
	}
	// The host's own settings: kept and applied by the daemon on the image.
	// The stacks follow their domain, dashboard address and LAN.
	hostSvc := hostcfg.New(st, stackHost.AgeKeyFile, hostcfg.Detect("/etc/os-release"), nix,
		&hostcfg.ImageApplier{Runner: r}, logging.Logger("hostcfg"))
	hostSvc.SetRunner(r)
	// A fresh host has no age key yet: stack variables, channel tokens and
	// backup keys are sealed to it.
	if made, err := agefile.EnsureKey(stackHost.AgeKeyFile); err != nil {
		log.Warn("no host age key", "path", stackHost.AgeKeyFile, "error", err)
	} else if made {
		log.Info("host age key created", "path", stackHost.AgeKeyFile)
	}
	if v, err := hostSvc.Values(ctx); err == nil {
		stackHost.Domain = v.Domain
		stackHost.DashboardURL, stackHost.LAN, stackHost.VPN, stackHost.Tailnet = v.DashboardURL, v.LAN, v.VPN, v.Tailnet
	} else {
		log.Error("host settings unreadable", "error", err)
	}
	stackHost.IconsDir = filepath.Join(nix.Paths.StateDir, "icons")
	stackHost.GPU = stacks.GPU{Packages: nix.Stacks.GPU.Packages, LibvaDriver: nix.Stacks.GPU.LibvaDriver}
	nixSrc := stacks.NewNixSource(r, stackHost.GitHubTokenFiles...)
	stacksSvc := stacks.New(st, nixSrc, stackHost, notify, stackLog)
	marketplaceSvc := marketplace.New(st, marketplace.NewGitFiles("git", ""), logging.Logger("marketplace"))
	marketplaceSvc.SetIcons(stacksSvc)
	marketplaceSvc.SetInstalled(stacksSvc)
	stacksSvc.LogEventsTo(journal.Send)
	hostSvc.SetStackRoutes(func(ctx context.Context) []string {
		list, err := stacksSvc.List(ctx)
		if err != nil {
			return nil
		}
		var out []string
		for _, sk := range list {
			if sk.Approved == nil {
				continue
			}
			for _, g := range sk.Approved.Grants {
				if g.Kind == stacks.StackGrantKindRoute {
					out = append(out, g.Subject)
				}
			}
		}
		return out
	})
	hostSvc.OnChange(func(v hostcfg.Values) {
		stacksSvc.SetHostValues(v.Domain, v.DashboardURL, stacks.Nets{LAN: v.LAN, VPN: v.VPN, Tailnet: v.Tailnet})
	})
	svcs := services.New(sd, cfg, notify, nil)
	svcs.SetStacks(stackUnits{stacksSvc})
	bkCfg := backups.DefaultConfig()
	bkCfg.Runner = nix.Paths.BackupRunner
	bkCfg.KeyFile = stackHost.AgeKeyFile
	bkCfg.ServerID = serverID
	bkCfg.ServerName = hostSvc.ServerName
	bkCfg.CoreVersion = func() string {
		v, _ := system.Running()
		return v
	}
	bkCfg.Arrays = func(context.Context) []backups.ServerSnapshotArray {
		pools := cfg.Current().Pools
		out := make([]backups.ServerSnapshotArray, 0, len(pools))
		for _, p := range pools {
			out = append(out, backups.ServerSnapshotArray{
				UUID:       p.UUID,
				Mountpoint: p.Mountpoint,
				Role:       p.Role,
				Label:      p.Label,
				Name:       p.Name,
				Options:    p.Options,
				AutoMount:  p.AutoMount,
			})
		}
		return out
	}
	assistant := llm.NewSettings(st, stackHost.AgeKeyFile, logging.Logger("llm"))
	draftsSvc := drafts.New(stackHost.DraftsDir, r, st, stacksSvc, stackHost.GPU, logging.Logger("drafts"))
	draftsSvc.SetAssistant(assistant)
	bkCfg.PoolMounts = func() []string {
		var out []string
		for _, p := range cfg.Current().Pools {
			out = append(out, p.MountedAt())
		}
		return out
	}
	bk := backups.New(bkCfg, sd, r, st, stackBackups{stacksSvc}, notify, backups.NewHealthchecks(), logging.Logger("backups"))
	stacksSvc.OnBackupFoldersAdded(bk.FoldersAdded)
	bc := bcachefs.New(r)
	stor := storage.New(bc, cfg, nil)
	stor.UseStore(st)
	stor.UsePartitions(st)
	stor.UseStackFolders(stacksSvc)
	stor.UseUsers(poolUsers{stacksSvc, bk})
	stor.UseNotifier(notify)
	stor.UseProblems(notify)
	stor.UseRewriters(stacksSvc, bk)
	stor.UseAppDataUsers(stacksSvc)
	stor.UseMountListener(stacksSvc)
	bk.SetSnapshots(storageSnapshots{stor})
	stacksSvc.UsePlaces(stor)
	stacksSvc.UseAppData(stor)
	// metrics.db sits next to homelab.db but outside its snapshots: it is
	// throwaway telemetry. Without it the live charts still work.
	mdb, err := metrics.OpenDB(ctx, filepath.Join(filepath.Dir(nix.Paths.DB), "metrics.db"))
	if err != nil {
		log.Warn("metrics history off", "error", err)
		mdb = nil
	}
	met := metrics.New(metrics.DefaultPaths(), stackScopes{stacksSvc}, mdb, logging.Logger("metrics"))
	stacksSvc.SetUsage(met.Usage)

	// Every shutdown stops any running backups and stacks, then unmounts the pools;
	// the work it would cut off refuses one from the API.
	pw := power.New(stacksSvc, bk, stor, power.SystemLogind{}, st, r, logging.Logger("power"),
		func(context.Context) []string { return stacksSvc.Busy() }, sysMod.Busy, bk.Busy)
	pw.SetNotifier(notify)
	sysMod.SetPower(pw)
	// The power profile is written to sysfs at every start: /sys resets at
	// boot.
	pp := powerprofile.New(powerprofile.DefaultPaths(), st,
		hostcfg.Detect("/etc/os-release") == hostcfg.ManagedImage, logging.Logger("powerprofile"))
	// The power meter's watts and the profile go into every sample, so the
	// profiles can be compared at the wall.
	pm := powermeter.New(st, stackHost.AgeKeyFile, logging.Logger("powermeter"))
	met.SetWall(pm.Wall)
	met.SetProfile(pp.Profile)
	// The memory profile is applied at every start too: zram, the sysctls
	// and the runtime unit properties are gone after a reboot. It reads the
	// working set from metrics.db, hands the stacks their journald
	// drop-in, and lends spare RAM to their builds and scratch folders.
	mp := memprofile.New(memprofile.DefaultPaths(), st,
		hostcfg.Detect("/etc/os-release") == hostcfg.ManagedImage, memprofile.Options{
			Runner: r, History: met, ShrinkBtree: bc.ShrinkBtreeCache, OnJournald: stacksSvc.RefreshJournald,
		}, logging.Logger("memprofile"))
	stacksSvc.UseJournald(mp.StackJournald)
	stacksSvc.UseMemory(mp)
	// A server snapshot's settings restore writes through the services that
	// own each section.
	bk.SetSettingsTargets(settingsTargets(stor, hostSvc, channels, stacksSvc, pp, mp, pm))

	// Ask reads the same log viewer list the Logs page does.
	logs := system.New(cfg, r, logSources{stackUnits{stacksSvc}, bk, hostSvc})
	askSvc := ask.New(assistant, ask.Sources{
		Logs: logs, Backups: bk, Stacks: stacksSvc, Deploys: sysMod, Notifications: notify,
	}, logging.Logger("llm"))

	// The security audit reads what the host's configuration says, the
	// stacks, backups and updates, and asks the audit model.
	auditSvc := audit.New(st, assistant, audit.Sources{
		Facts: func(ctx context.Context) (config.Security, config.CloudflareTunnel, string) {
			v, err := hostSvc.Values(ctx)
			if err != nil {
				return nix.Security, nix.CloudflareTunnel, nix.Stacks.Domain
			}
			return v.Security, v.Tunnel, v.Domain
		},
		Probe: func(ctx context.Context, t config.CloudflareTunnel) []cloudflare.HostnameStatus {
			return cloudflare.ProbeHostnames(ctx, nil, t.Hostnames, t.PublicHostnames)
		},
		Runner: r, Stacks: stacksSvc, Backups: bk, Updates: sysMod, Problems: notify, Assistant: assistant,
	}, notify, logging.Logger("llm"))

	handler, webHandler, stackHandler := handlers(deps{
		services: svcs, backups: bk, storage: stor, stacks: stacksSvc, marketplace: marketplaceSvc,
		sysupdates: sysMod, notifications: notify, channels: channels, hostcfg: hostSvc, config: cfg, runner: r, metrics: met,
		drafts: draftsSvc, assistant: assistant, ask: askSvc, audit: auditSvc,
		auth: auth.New(st, logging.Logger("auth")), power: pw, powerProfile: pp, memoryProfile: mp, powerMeter: pm,
		serverID: serverID, serverName: hostSvc.ServerName,
	})

	// ── Run ─────────────────────────────────────────────────────────────
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return httpx.Serve(gctx, nix.Paths.Socket, "", handler, log) }) // first: the API is up while the pools mount
	// Caddy's way in: the same API behind the dashboard's sign-in.
	g.Go(func() error {
		return httpx.Serve(gctx, httpx.WebSocketPath(nix.Paths.Socket), httpx.WebGroup, webHandler, log)
	})
	// The image host's files are written again at every start: the firewall
	// table and the transient host name are gone after a reboot.
	// On an installed host's first start the installer's host name becomes
	// its setting (and is applied); every start after, the settings apply.
	// A host whose network was never set takes its LAN from its address.
	// An install that split the system disk is remembered before the host
	// settings take install.json and remove it; the Cache is made below,
	// before any stack starts.
	stor.NoteInstallSplit(ctx, installer.ReadStorage(installer.SetupFile).Split)
	g.Go(func() error {
		if !hostSvc.AdoptInstall(gctx, installer.SetupFile) {
			hostSvc.Apply(gctx)
		}
		// Background Cloudflare tunnel exposure probe cache for /settings/tunnel
		// and tiles; starts after Apply so network-online and homelab-cloudflared
		// are up instead of racing at boot.
		g.Go(func() error {
			hostSvc.RunTunnelProbe(gctx)
			return nil
		})
		hostSvc.InferLAN(gctx)
		return nil
	})
	// Dynamic DNS, while it is on: the record follows the public address.
	g.Go(func() error {
		hostSvc.RunDDNS(gctx)
		return nil
	})
	// Stacks with an approved api grant reach the daemon here; their
	// firewall opens the port only for them, and every request carries the
	// stack's token.
	stackLn, err := net.Listen("tcp", fmt.Sprintf(":%d", stacks.APIPort))
	if err != nil {
		return fmt.Errorf("stack API listener: %w", err)
	}
	g.Go(func() error { return httpx.ServeListener(gctx, stackLn, stackHandler, log) })
	// Independent of the pools, so they must not wait for AutoMount (a hung
	// mount would otherwise leave the dashboard without the system timeline
	// or DB snapshots).
	g.Go(func() error { sysMod.Start(gctx); return nil })
	g.Go(func() error { marketplaceSvc.Run(gctx); return nil })
	// The shutdown lock is taken at once: a shutdown while the pools are
	// still mounting stops what started.
	g.Go(func() error { pw.Run(gctx); return nil })
	g.Go(func() error { pp.Run(gctx); return nil })
	g.Go(func() error { mp.Run(gctx); return nil })
	g.Go(func() error { pm.Run(gctx); return nil })
	// Said only once the daemon has stayed up a while: a daemon that dies at
	// every start would otherwise send one at each of systemd's restarts.
	if crashed {
		g.Go(func() error {
			select {
			case <-gctx.Done():
				return nil
			case <-time.After(crashNoticeAfter):
			}
			notify.Emit(gctx, notifications.Message{
				Severity: notifications.Alert,
				Title:    "Daemon recovered from crash",
				Body:     "homelab-daemon was restarted after an unclean shutdown. All services are being re-monitored.",
				Path:     "/settings/logs?unit=homelab-daemon",
				Event:    "service.daemon",
				Key:      "daemon-crash",
				Code:     notifications.CodeDaemonRecovered,
			})
			return nil
		})
	}
	g.Go(func() error { met.Run(gctx); return nil })
	// An audit a restart cut off goes on with its next chunk.
	g.Go(func() error { auditSvc.Resume(gctx); return nil })
	g.Go(func() error {
		st.RunMaintenance(gctx, nix.DB.SnapshotSchedule, "30 4 * * *", nix.Paths.DBBackupDir,
			nix.DB.SnapshotKeep, time.Duration(nix.DB.RetentionDays)*24*time.Hour)
		return nil
	})

	g.Go(func() error {
		stor.AutoMount(gctx)
		stor.MakeInstallCache(gctx, installer.TypeCache, installer.CacheLabel)
		stor.ResumeRemovals(gctx)
		// Stacks bind paths on the pools, so they start after the mount; on
		// their own goroutine, because a stack can take minutes to be healthy.
		g.Go(func() error {
			stacksSvc.CheckPartitionPaths(gctx)
			stacksSvc.StartWanted(gctx)
			stacksSvc.Monitor(gctx)
			return nil
		})
		g.Go(func() error { stacksSvc.RunChecks(gctx); return nil })
		g.Go(func() error { stacksSvc.RunQuietUpdates(gctx); return nil })
		g.Go(func() error { stacksSvc.WatchStore(gctx); return nil })
		g.Go(func() error { stacksSvc.WatchDisk(gctx); return nil })
		// Disk health and folder sizes; folders are only listed once mounted.
		g.Go(func() error { stor.Run(gctx); return nil })
		// Backups read the pools, so they wait for the mount.
		g.Go(func() error { svcs.Watch(gctx); return nil })
		g.Go(func() error { bk.Run(gctx); return nil })
		return nil
	})

	werr := g.Wait()
	if werr != nil {
		log.Error("daemon worker exited with error", "error", werr)
	}
	// Mark the shutdown clean even after a worker error: that is an orderly
	// stop; a crash never reaches this line.
	if err := st.SetMeta(context.Background(), store.MetaCleanShutdown, strconv.FormatInt(time.Now().UnixMilli(), 10)); err != nil {
		log.Warn("failed to mark clean shutdown", "error", err)
	}
	if mdb != nil {
		_ = mdb.Close()
	}
	if err := st.Close(); err != nil {
		log.Warn("closing store", "error", err)
	}
	log.Info("homelab-daemon shutting down")
	return werr
}

// runCoreDeploy is the process an update runs in: the daemon starts it in a
// transient unit, because a core update restarts the daemon.
func runCoreDeploy(args []string) int {
	fs := flag.NewFlagSet("core-deploy", flag.ContinueOnError)
	var o sysupdates.RunOptions
	fs.Int64Var(&o.ID, "id", 0, "update record id")
	fs.StringVar(&o.Kind, "kind", "", "build, download, core-update, image-update or install")
	fs.StringVar(&o.Source, "source", "", "the repository a build fetches")
	fs.StringVar(&o.Socket, "socket", "", "daemon socket")
	fs.StringVar(&o.State, "state", "", "update records file")
	fs.StringVar(&o.Reboot, "reboot", "", "image update: \"\", \"now\" or HH:MM")
	fs.BoolVar(&o.Force, "force", false, "build even when main HEAD is already on this host")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if o.ID == 0 || o.Kind == "" || o.State == "" || o.Socket == "" {
		fmt.Fprintln(os.Stderr, "core-deploy: started by the daemon; see POST /system-updates/image/release")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// A host image build runs nix too: its builds go to nix-daemon's unit.
	nixbuild.UseDaemon(nixbuild.Socket)
	if err := sysupdates.RunDeploy(ctx, cmdrunner.OS{}, o); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// runCheckConfig validates a nix-rendered config.json and prints a summary.
func runCheckConfig(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: homelab-daemon check-config <path>")
		return 2
	}
	n, err := config.LoadNix(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "check-config:", err)
		return 1
	}
	fmt.Printf("ok: version %d, %d core services, db %s\n", n.Version, len(n.CoreServices), n.Paths.DB)
	return 0
}

// stackScopes adapts the stacks service to the metrics sampler.
type stackScopes struct{ *stacks.Service }

func (a stackScopes) Scopes(ctx context.Context) []metrics.Scope {
	in := a.Service.Measured(ctx)
	out := make([]metrics.Scope, len(in))
	for i, m := range in {
		out[i] = metrics.Scope{Name: m.Name, Iface: m.Iface, Units: m.Units}
	}
	return out
}

// stackUnits adapts the stacks service to the service views, so neither
// package imports the other.
type stackUnits struct{ *stacks.Service }

func (a stackUnits) Units(ctx context.Context) []services.StackUnit {
	in := a.Service.Units(ctx)
	out := make([]services.StackUnit, len(in))
	for i, u := range in {
		out[i] = services.StackUnit{Stack: u.Stack, Unit: u.Unit, Name: u.Name, ActiveState: u.ActiveState, SubState: u.SubState, StartedAt: u.StartedAt, Usage: u.Usage, Masked: u.Masked, Skipped: u.Skipped, DiskBytes: u.DiskBytes}
	}
	return out
}

// poolUsers tells the storage which stacks and backups keep folders on a
// pool: one with users is not deleted.
type poolUsers struct {
	stacks  *stacks.Service
	backups *backups.Service
}

func (u poolUsers) PoolUsers(ctx context.Context, mountpoint string) ([]string, error) {
	under := func(path string) bool {
		path = storage.Canonical(path)
		return path == mountpoint || strings.HasPrefix(path, mountpoint+"/")
	}
	var out []string
	folders, err := u.stacks.FolderUsers(ctx)
	if err != nil {
		return nil, err
	}
	for stack, paths := range folders {
		if slices.ContainsFunc(paths, under) {
			out = append(out, "the stack "+stack)
		}
	}
	list, err := u.backups.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, b := range list {
		if slices.ContainsFunc(b.Sources, func(src backups.Source) bool {
			if (src.HostPath != "" && under(src.HostPath)) || (src.Path != "" && under(src.Path)) {
				return true
			}
			return slices.ContainsFunc(src.Folders, func(f backups.SourceFolder) bool {
				return !f.Skipped && f.HostPath != "" && under(f.HostPath)
			})
		}) {
			out = append(out, "the backup "+b.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// storageSnapshots adapts the storage service to the backups' snapshot backend.
type storageSnapshots struct{ *storage.Service }

func (a storageSnapshots) MountedArrays(ctx context.Context) []backups.MountedArray {
	in := a.Service.MountedArrays(ctx)
	out := make([]backups.MountedArray, len(in))
	for i, m := range in {
		out[i] = backups.MountedArray{
			Mountpoint: m.Mountpoint, Role: m.Role, Label: m.Label, UsedPercent: m.UsedPercent,
		}
	}
	return out
}

func (a storageSnapshots) ListSubvolumesRecursive(ctx context.Context, mountpoint string) ([]backups.Subvolume, error) {
	in, err := a.Service.ListSubvolumesRecursive(ctx, mountpoint)
	if err != nil {
		return nil, err
	}
	out := make([]backups.Subvolume, len(in))
	for i, sv := range in {
		out[i] = backups.Subvolume{ID: sv.ID, Path: sv.Path}
	}
	return out, nil
}

// stackBackups adapts the stacks service to the backups: the folders the
// stacks recommend, grouped per stack, and their backup and restore hook units.
type stackBackups struct{ *stacks.Service }

func (a stackBackups) BackupFolders(ctx context.Context) ([]backups.StackFolders, error) {
	in, err := a.Service.BackupStacks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]backups.StackFolders, 0, len(in))
	for _, st := range in {
		sf := backups.StackFolders{
			Stack:    st.Stack,
			Running:  st.Running,
			Prepare:  st.Prepare,
			After:    st.After,
			Restored: st.Restored,
			Folders:  make([]backups.StackFolder, 0, len(st.Folders)),
		}
		for _, f := range st.Folders {
			ex := make([]backups.Exclude, 0, len(f.Excludes))
			for _, e := range f.Excludes {
				ex = append(ex, backups.Exclude{Pattern: e.Pattern, Reason: e.Reason})
			}
			sf.Folders = append(sf.Folders, backups.StackFolder{
				Key: f.Key, Label: f.Label, Kind: f.Kind, Variable: f.Variable, ContainerPath: f.ContainerPath,
				HostPath: f.HostPath, Excludes: ex, Problem: f.Error,
			})
		}
		out = append(out, sf)
	}
	return out, nil
}

func (a stackBackups) BackupHooks(ctx context.Context, stack string) (backups.StackBackupHooks, error) {
	h, err := a.Service.BackupHooks(ctx, stack)
	if err != nil {
		return backups.StackBackupHooks{}, err
	}
	return backups.StackBackupHooks{Prepare: h.Prepare, After: h.After, Restored: h.Restored}, nil
}

func (a stackBackups) BackupSnapshotData(ctx context.Context, stack string) (backups.StackSnapshotData, error) {
	d, err := a.Service.BackupSnapshotData(ctx, stack)
	if err != nil {
		return backups.StackSnapshotData{}, err
	}
	out := backups.StackSnapshotData{
		Name:           d.Name,
		Source:         d.Source,
		URL:            d.URL,
		Commit:         d.Commit,
		Manifest:       d.Manifest,
		MinVersion:     d.MinVersion,
		Subnet:         d.Subnet,
		Autostart:      d.Autostart,
		WantRunning:    d.WantRunning,
		Label:          d.Label,
		QuietUpdates:   d.QuietUpdates,
		MaskedUnits:    d.MaskedUnits,
		DeclinedGrants: d.DeclinedGrants,
		Nixpkgs:        d.Nixpkgs,
		NixpkgsRev:     d.NixpkgsRev,
		SSHKey:         d.SSHKey,
		Variables:      make([]backups.StackSnapshotVar, 0, len(d.Variables)),
		Links:          make([]backups.StackSnapshotLink, 0, len(d.Links)),
		AddedFolders:   make([]backups.StackSnapshotAddedFolder, 0, len(d.AddedFolders)),
		Egress:         make([]backups.StackSnapshotEgress, 0, len(d.Egress)),
	}
	for _, v := range d.Variables {
		out.Variables = append(out.Variables, backups.StackSnapshotVar{
			Name: v.Name, Value: v.Value, Secret: v.Secret, ReadOnly: v.ReadOnly, UpdatedAt: v.UpdatedAt,
		})
	}
	for _, l := range d.Links {
		out.Links = append(out.Links, backups.StackSnapshotLink{
			From: l.From, To: l.To, TwoWay: l.TwoWay, UpdatedAt: l.UpdatedAt,
		})
	}
	for _, af := range d.AddedFolders {
		out.AddedFolders = append(out.AddedFolders, backups.StackSnapshotAddedFolder{
			Host: af.Host, Mount: af.Mount, ReadOnly: af.ReadOnly, UpdatedAt: af.UpdatedAt,
		})
	}
	for _, eg := range d.Egress {
		out.Egress = append(out.Egress, backups.StackSnapshotEgress{
			To: eg.To, Port: eg.Port, PortEnd: eg.PortEnd, Proto: eg.Proto, UpdatedAt: eg.UpdatedAt,
		})
	}
	return out, nil
}

func (a stackBackups) ExportSSHKeys(ctx context.Context) (backups.ServerSnapshotSSHKeys, error) {
	k, err := a.Service.ExportSSHKeys(ctx)
	if err != nil {
		return backups.ServerSnapshotSSHKeys{}, err
	}
	out := backups.ServerSnapshotSSHKeys{
		Keys:       make([]backups.ServerSnapshotSSHKey, 0, len(k.Keys)),
		KnownHosts: k.KnownHosts,
	}
	for _, item := range k.Keys {
		out.Keys = append(out.Keys, backups.ServerSnapshotSSHKey{
			Name: item.Name, PrivateKey: item.PrivateKey, PublicKey: item.PublicKey,
		})
	}
	return out, nil
}

func (a stackBackups) InstalledRestoreInfo(ctx context.Context, name, backupCommit string, backupTakenAt time.Time) (backups.InstalledStackRestoreInfo, error) {
	info, err := a.Service.InstalledRestoreInfo(ctx, name, backupCommit, backupTakenAt)
	if err != nil {
		return backups.InstalledStackRestoreInfo{}, err
	}
	return backups.InstalledStackRestoreInfo{
		Installed:       info.Installed,
		StateDir:        info.StateDir,
		OnSystem:        info.OnSystem,
		HasPreviousCopy: info.HasPreviousCopy,
		Autostart:       info.Autostart,
		Running:         info.Running,
		InstalledCommit: info.InstalledCommit,
		PathValues:      info.PathValues,
		NewerCommit:     info.NewerCommit,
	}, nil
}

func (a stackBackups) PrepareInstalledRestore(ctx context.Context, spec backups.InstalledStackRestoreSpec) (*backups.PreparedInstalledRestore, error) {
	sSpec := stacks.InstalledRestoreSpec{
		Name:            spec.Name,
		RestoreSettings: spec.RestoreSettings,
		RestoreVersion:  spec.RestoreVersion,
		Source:          spec.Source,
		URL:             spec.URL,
		Commit:          spec.Commit,
		Manifest:        spec.Manifest,
		MinVersion:      spec.MinVersion,
		Nixpkgs:         spec.Nixpkgs,
		NixpkgsRev:      spec.NixpkgsRev,
		Variables:       make([]stacks.BackupStackVar, 0, len(spec.Variables)),
		Links:           make([]stacks.BackupStackLink, 0, len(spec.Links)),
		AddedFolders:    make([]stacks.BackupStackAddedFolder, 0, len(spec.AddedFolders)),
		Egress:          make([]stacks.BackupStackEgress, 0, len(spec.Egress)),
		TakenAt:         spec.TakenAt,
		PathOverrides:   spec.PathOverrides,
	}
	for _, v := range spec.Variables {
		sSpec.Variables = append(sSpec.Variables, stacks.BackupStackVar{
			Name: v.Name, Value: v.Value, Secret: v.Secret, ReadOnly: v.ReadOnly, UpdatedAt: v.UpdatedAt,
		})
	}
	for _, l := range spec.Links {
		sSpec.Links = append(sSpec.Links, stacks.BackupStackLink{
			From: l.From, To: l.To, TwoWay: l.TwoWay, UpdatedAt: l.UpdatedAt,
		})
	}
	for _, f := range spec.AddedFolders {
		sSpec.AddedFolders = append(sSpec.AddedFolders, stacks.BackupStackAddedFolder{
			Host: f.Host, Mount: f.Mount, ReadOnly: f.ReadOnly, UpdatedAt: f.UpdatedAt,
		})
	}
	for _, eg := range spec.Egress {
		sSpec.Egress = append(sSpec.Egress, stacks.BackupStackEgress{
			To: eg.To, Port: eg.Port, PortEnd: eg.PortEnd, Proto: eg.Proto, UpdatedAt: eg.UpdatedAt,
		})
	}
	prep, err := a.Service.PrepareInstalledRestore(ctx, sSpec)
	if err != nil {
		return nil, err
	}
	return &backups.PreparedInstalledRestore{
		Name:        prep.Name,
		StateDir:    prep.StateDir,
		StagingDir:  prep.StagingDir,
		PreviousDir: prep.PreviousDir,
		OnSystem:    prep.OnSystem,
		Autostart:   prep.Autostart,
		Raw:         prep,
	}, nil
}

func (a stackBackups) CommitInstalledRestore(ctx context.Context, prep *backups.PreparedInstalledRestore) error {
	raw, _ := prep.Raw.(*stacks.PreparedInstalledRestore)
	return a.Service.CommitInstalledRestore(ctx, raw)
}

func (a stackBackups) AbortInstalledRestore(ctx context.Context, prep *backups.PreparedInstalledRestore) {
	if prep == nil {
		return
	}
	raw, _ := prep.Raw.(*stacks.PreparedInstalledRestore)
	a.Service.AbortInstalledRestore(ctx, raw)
}

func (a stackBackups) InstallFromBackup(ctx context.Context, snap backups.StackSnapshot) error {
	in := stacks.RestoreStackInput{
		Name:           snap.Stack,
		Source:         snap.Source,
		URL:            snap.URL,
		Commit:         snap.Commit,
		Manifest:       snap.Manifest,
		MinVersion:     snap.MinVersion,
		CoreVersion:    snap.CoreVersion,
		Subnet:         snap.Subnet,
		Autostart:      snap.Autostart,
		WantRunning:    snap.WantRunning,
		Label:          snap.Label,
		QuietUpdates:   snap.QuietUpdates,
		MaskedUnits:    snap.MaskedUnits,
		DeclinedGrants: snap.DeclinedGrants,
		Nixpkgs:        snap.Nixpkgs,
		NixpkgsRev:     snap.NixpkgsRev,
		SSHKey:         snap.SSHKey,
		Variables:      make([]stacks.BackupStackVar, 0, len(snap.Variables)),
		AddedFolders:   make([]stacks.BackupStackAddedFolder, 0, len(snap.AddedFolders)),
		Egress:         make([]stacks.BackupStackEgress, 0, len(snap.Egress)),
	}
	for _, v := range snap.Variables {
		in.Variables = append(in.Variables, stacks.BackupStackVar{
			Name: v.Name, Value: v.Value, Secret: v.Secret, ReadOnly: v.ReadOnly, UpdatedAt: v.UpdatedAt,
		})
	}
	for _, af := range snap.AddedFolders {
		in.AddedFolders = append(in.AddedFolders, stacks.BackupStackAddedFolder{
			Host: af.Host, Mount: af.Mount, ReadOnly: af.ReadOnly, UpdatedAt: af.UpdatedAt,
		})
	}
	for _, eg := range snap.Egress {
		in.Egress = append(in.Egress, stacks.BackupStackEgress{
			To: eg.To, Port: eg.Port, PortEnd: eg.PortEnd, Proto: eg.Proto, UpdatedAt: eg.UpdatedAt,
		})
	}
	return a.Service.InstallFromBackup(ctx, in)
}

func (a stackBackups) RestoreLinks(ctx context.Context, links []backups.StackSnapshotLink) error {
	in := make([]stacks.BackupStackLink, 0, len(links))
	for _, l := range links {
		in = append(in, stacks.BackupStackLink{
			From: l.From, To: l.To, TwoWay: l.TwoWay, UpdatedAt: l.UpdatedAt,
		})
	}
	return a.Service.RestoreLinks(ctx, in)
}

// logSources adapts the stacks, backups and optional host units to the log viewer.
type logSources struct {
	stackUnits
	backups *backups.Service
	hostcfg *hostcfg.Service
}

func (a logSources) CoreLogUnits(ctx context.Context) []string {
	if a.hostcfg == nil {
		return nil
	}
	hs, err := a.hostcfg.Get(ctx)
	if err != nil {
		return nil
	}
	if hs.Tunnel.Enabled || hs.Tunnel.CredentialsSet {
		return []string{"homelab-cloudflared.service"}
	}
	return nil
}

func (a logSources) BackupLogUnits(ctx context.Context) []system.BackupUnit {
	if a.backups == nil {
		return nil
	}
	in := a.backups.LogUnits(ctx)
	out := make([]system.BackupUnit, len(in))
	for i, u := range in {
		out[i] = system.BackupUnit{Name: u.Name, Unit: u.Unit}
	}
	return out
}

func (a stackUnits) LogUnits(ctx context.Context) []system.StackUnit {
	in := a.Service.Units(ctx)
	out := make([]system.StackUnit, 0, len(in))
	for _, u := range in {
		out = append(out, system.StackUnit{
			Name:               u.Name,
			Unit:               u.Unit,
			JournalDir:         a.Service.JournalDir(u.Stack),
			StorageUnavailable: a.Service.JournalUnavailable(u.Stack),
		})
	}
	// Each stack's own log: its container on the host and what the daemon
	// did with it. It is there for a stack that is stopped too.
	list, _ := a.Service.List(ctx)
	for _, s := range list {
		out = append(out, system.StackUnit{Name: stacks.EventLogID(s.Name), Label: s.Name + " (stack)", Matches: stacks.EventLogMatches(s.Name)})
	}
	return out
}

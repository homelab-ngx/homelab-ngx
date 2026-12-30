package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// containerEnforcer sets systemd-nspawn's binds, device permissions, and
// system-call filters when a container boots. Changes to its owned grants
// take effect on the next container restart.
var containerEnforcer = grantEnforcer{
	name:            "container",
	requiresRestart: true,
	owns: map[StackGrantKind]bool{
		GrantRoute:      false,
		GrantStorage:    true,
		GrantGPU:        true,
		GrantEgress:     false,
		GrantPort:       false,
		GrantDiscovery:  false,
		GrantAnnounce:   false,
		GrantContainers: true,
		GrantAPI:        true,
	},
}

// Host is what the runtime uses of the machine it runs on.
type Host struct {
	Runner cmdrunner.Runner
	// StateDir holds one directory per stack: the container root, the
	// stored variables (variables.age) and the network file. It is inside
	// the host's backups.
	StateDir string
	// VarsDir holds one directory per stack with its variables decrypted,
	// bound read-only at /run/secrets in a stack of manifest version 4 or
	// later. It is
	// on tmpfs and outside the daemon's RuntimeDirectory, which systemd
	// empties on every daemon stop while the stacks keep running.
	VarsDir string
	// AgeKeyFile holds the host's age identities. Stored variables are
	// encrypted to them and decrypted with them.
	AgeKeyFile string
	// ProfilesDir holds one directory per stack with its system profile,
	// which is the GC root of everything the stack runs.
	ProfilesDir string
	// RoutesDir is the directory of route snippets Caddy imports.
	RoutesDir string
	// DraftsDir holds the repos of the stacks written in the dashboard
	// (drafts); a stack whose source is one of them shows its draft.
	DraftsDir string
	// MirrorsDir holds a bare git mirror per stack, for its commit list.
	// Empty: commits are not read.
	MirrorsDir string
	// GitHubTokenFiles are where the token for private repos may be.
	GitHubTokenFiles []string
	// SSHKeysDir holds the host's and per-stack SSH keys for private stack
	// repositories, and known_hosts.
	SSHKeysDir string
	// BuildsDir holds one wrapper flake per version 7 stack: the stack's
	// module on the daemon's base. Daemon state, not backed up.
	BuildsDir string
	// NixCPULimit is how many logical CPUs Nix builds may use together
	// (nixbuild.CPULimit). Zero: no limit is set.
	NixCPULimit float64
	// StoreDir is the Nix store, and StoreFile where the daemon keeps what
	// it knows of the store's size and last collection. Without StoreDir
	// the store is neither collected nor measured. StoreDataDir is the host's
	// /var data directory when the store shares that partition (empty uses /var).
	StoreDir, StoreFile, StoreDataDir string
	// NixpkgsRootsDir holds the garbage collector roots that keep the
	// nixpkgs source of each commit the stacks run (nixroots.go). Empty: the
	// sources are not rooted.
	NixpkgsRootsDir string
	// BasesDir holds the gc roots of the stack bases built ahead of the
	// stacks' updates (bases.go). Empty: none is built.
	BasesDir string
	// DiskFile is where the daemon keeps each stack's last measurement of
	// its services' disk use. Empty: they are not measured.
	DiskFile string
	// DashboardURL is the homelab dashboard's address, handed to version 8
	// stacks as HOMELAB_DASHBOARD_URL.
	DashboardURL string
	// Domain is the host's private domain, under which a route label is
	// served and handed to stacks as HOMELAB_DOMAIN.
	Domain string
	// LAN are the host's LAN subnets, the clients a port grant from "lan"
	// lets through. VPN is the WireGuard VPN's subnet ("" while it is off)
	// and Tailnet whether the host is on a tailnet: what the words vpn and
	// tailnet in an address variable stand for.
	LAN     []string
	VPN     string
	Tailnet bool
	// GPU is what a version 8 stack with the GPU grant is given.
	GPU GPU
	// NetworkDir is where the daemon tells the host's systemd-networkd to
	// leave the stacks' veths alone (network.go). Empty: it does not.
	NetworkDir string
	// ProcSys is the kernel's /proc/sys, where a stack's start turns IPv4
	// forwarding on. Empty: it does not.
	ProcSys string
	// UnitsDir holds one directory per stack with the links that mask its
	// disabled services (masks.go). On tmpfs, like VarsDir. Empty: no
	// service can be disabled.
	UnitsDir string
	// IconsDir keeps the icons fetched from the dashboard-icons set, one
	// file per name. Empty: they are fetched each time they are asked for.
	IconsDir string
	// Relay carries the discovery ports' broadcasts (discovery.go). Nil
	// relays nothing, as in tests without a relay fake.
	Relay DiscoveryRelay
	// Tunnel carries the discovery protocols' multicast (mcast.go). Nil
	// tunnels nothing.
	Tunnel McastTunnel
	// Announcer publishes the stacks' mDNS services (announce.go). Nil
	// announces nothing.
	Announcer Announcer
	// StackRelay is the relay binary bound into a stack with discovery
	// protocols (cmd/stack-relay). Empty: none is bound.
	StackRelay string
	// SystemdBus reads container and stack-unit states over D-Bus instead of
	// running systemctl. False in tests that fake systemctl through Runner.
	SystemdBus bool
	// CollectDelay is how long a Nix store garbage collection waits after it
	// was asked for. Zero uses the default (2 minutes).
	CollectDelay time.Duration
	// StoreGate coordinates Nix store builds and garbage collection across
	// stack builds and draft builds. Nil creates a gate private to the
	// Service using CollectDelay.
	StoreGate *StoreGate
	// OwnerOf resolves the non-root owner username of a local git+file path.
	// Nil reads the path's uid from the OS.
	OwnerOf func(path string) string
}

// GPU is the host's graphics stack as a version 8 stack gets it with the GPU
// grant: the nixpkgs packages of its drivers and the VA-API driver name.
type GPU struct {
	Packages    []string
	LibvaDriver string
}

// DefaultAgeKeyFile is the host age key path on the homelab host.
const DefaultAgeKeyFile = "/var/lib/sops-age/keys.txt"

const (
	defaultCacheDir = "/var/lib/homelab"
	defaultStateDir = "/var/lib/homelab/appdata/stacks"
)

// DefaultHost is the layout on the homelab host. cacheDir is the host's
// cache directory (empty uses /var/lib/homelab).
func DefaultHost(r cmdrunner.Runner, cacheDir string) Host {
	if cacheDir == "" {
		cacheDir = defaultCacheDir
	}
	return Host{
		Runner: r, StateDir: StateDirIn(cacheDir), ProfilesDir: "/nix/var/nix/profiles/per-stack", RoutesDir: "/var/lib/homelab-stack-routes",
		MirrorsDir: "/var/lib/homelab-daemon/stack-mirrors", GitHubTokenFiles: DefaultGitHubTokenFiles(),
		SSHKeysDir: "/var/lib/homelab-daemon/stack-ssh-keys",
		BuildsDir:  "/var/lib/homelab-daemon/stack-builds",
		StoreDir:   "/nix/store", StoreFile: "/var/lib/homelab-daemon/nix-store.json", NixpkgsRootsDir: "/nix/var/nix/gcroots/homelab-nixpkgs",
		BasesDir: "/nix/var/nix/gcroots/homelab-stack-bases",
		DiskFile: "/var/lib/homelab-daemon/stack-disk.json",
		VarsDir:  "/run/homelab-stack-vars", AgeKeyFile: DefaultAgeKeyFile,
		NetworkDir: "/run/systemd/network", ProcSys: "/proc/sys", UnitsDir: "/run/homelab-stack-units",
		StackRelay: "/usr/bin/homelab-stack-relay", SystemdBus: true,
		StoreGate: NewStoreGate(defaultCollectDelay),
	}
}

const (
	buildTimeout = 2 * time.Hour
	startTimeout = 5 * time.Minute
	linkPoll     = 200 * time.Millisecond // how often a booting stack's veth is looked for
	stopTimeout  = 5 * time.Minute
	// haltTimeout is how long systemd gives a container to halt before it
	// kills it, at a stop and at a shutdown.
	haltTimeout   = 2 * time.Minute
	switchTimeout = 15 * time.Minute

	// Paths inside a stack.
	stackProfile = "/nix/var/nix/profiles"
	stackNetFile = "/run/systemd/network/10-homelab-host0.network"
	stackNetDir  = "/run/homelab/net"
	stackVarsDir = "/run/secrets"
	// stackRelayBin is where the relay binary is bound in a stack with
	// discovery protocols; stack-base.nix runs it from there.
	stackRelayBin = "/run/homelab/stack-relay"

	// Files in a stack's state directory on the host.
	netFileName   = "host0.network"
	netDirName    = "net"
	hostsFileName = "hosts"
)

func unitName(name string) string { return "homelab-stack-" + name + ".service" }

func (s *Service) profileDir(name string) string { return filepath.Join(s.host.ProfilesDir, name) }
func (s *Service) profile(name string) string    { return filepath.Join(s.profileDir(name), "system") }
func netFileAt(stateDir string) string           { return filepath.Join(stateDir, netFileName) }
func netDirAt(stateDir string) string            { return filepath.Join(stateDir, netDirName) }
func hostsFileAt(stateDir string) string         { return filepath.Join(netDirAt(stateDir), hostsFileName) }

func (s *Service) run(ctx context.Context, timeout time.Duration, name string, args ...string) (cmdrunner.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return s.r.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: name, Args: args})
}

// hostBind is one host directory bound into a stack: a version 4 storage
// grant, a version 5 path variable with its resolved host path, or an added
// folder.
type hostBind struct {
	Host, Mount string
	ReadOnly    bool
}

// hostBinds are the binds manifest m gives with the stored values vars:
// storage as declared, each path variable at the host path it resolves to
// (read-only when the manifest or the operator says so), then the added
// folders whose mount none of those claims. An optional path with no value
// has no bind; a required one is an error, since the stack would write into
// its own root instead.
func hostBinds(m Manifest, vars []storedVar, folders []storedFolder, stateDir string) ([]hostBind, error) {
	var out []hostBind
	for _, sg := range grantsOf[StorageGrant](containerEnforcer.selectFrom(m.GrantEntries())) {
		d := sg.Variable
		value, src := resolve(d, vars, stateDir)
		if src == SourceUnset {
			if d.Required {
				return nil, fmt.Errorf("the path %s has no value", d.Name)
			}
			continue
		}
		out = append(out, hostBind{value, d.Mount, d.ReadOnly || narrowed(d, vars)})
	}
	return withFolders(m, out, folders), nil
}

// narrowed reports whether the operator binds the declared path d
// read-only.
func narrowed(d Variable, vars []storedVar) bool {
	i := slices.IndexFunc(vars, func(v storedVar) bool { return v.Name == d.Name })
	return i >= 0 && vars[i].ReadOnly
}

// withFolders adds the added folders to the binds m gives. A folder whose
// mount clashes with one the manifest claims is left out: the manifest wins.
func withFolders(m Manifest, binds []hostBind, folders []storedFolder) []hostBind {
	for _, f := range folders {
		if shadowedBy(m, f.Mount) == "" {
			binds = append(binds, hostBind{f.Host, f.Mount, f.ReadOnly})
		}
	}
	return binds
}

// claimedMounts are the mounts manifest m binds or the host binds into
// every stack it boots, each with what claims it.
func claimedMounts(m Manifest) map[string]string {
	out := map[string]string{
		stackVarsDir: "the stack's variables",
		stackAPIDir:  "the stack's API token",
		stackNetDir:  "the stack's network files",
	}
	for _, d := range m.pathVars() {
		out[d.Mount] = "its path " + d.Name
	}
	for _, d := range m.Scratch {
		out[d.Path] = "its scratch folder " + d.Path
	}
	return out
}

// mountsClash reports whether a mount at a would be at, above or under one
// at b.
func mountsClash(a, b string) bool {
	_, under1 := under(a, []string{b})
	_, under2 := under(b, []string{a})
	return under1 || under2
}

// shadowedBy is what in manifest m claims mount, or overlaps it; "" when
// nothing does.
func shadowedBy(m Manifest, mount string) string {
	claimed := claimedMounts(m)
	keys := make([]string, 0, len(claimed))
	for k := range claimed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if mountsClash(mount, k) {
			return claimed[k]
		}
	}
	return ""
}

// namingScheme is the interface naming scheme nspawn runs under. A host
// interface name is at most 15 bytes, so nspawn shortens `ve-<name>` when a
// stack's name is longer than 12 characters. From scheme v245 on it keeps 11
// bytes and adds a hash; before that it keeps the first 15, which is
// HostIface, the name the firewall rules and the link's address are given.
// nspawn reads no other part of the scheme, so a short name's link is the
// same under either.
const namingScheme = "v241"

// nspawnArgs is the systemd-run command line that boots a stack as the
// transient unit homelab-stack-<name>.service: a picked user namespace with
// ID-mapped ownership, a veth, the store read-only and the stack's own
// profile directory. Grants add binds: the host directories with `:idmap`
// (the stack shares uids with the data on disk), the GPU as /dev/dri, and
// containers the system calls podman needs, and an API grant the directory
// with the stack's token file. A stack of manifest version 4 or later gets
// its variables at /run/secrets; keyed off the version, so the update to
// version 4 changes the arguments and restarts the container, which gains
// the bind. Storage and path binds give the same flag, so moving one to the
// other changes nothing here. unitsDir, when not empty, is the directory of
// the stack's disabled services, bound where its systemd reads masks.
func nspawnArgs(name, stateDir, profileDir, varsDir, unitsDir string, m Manifest, binds []hostBind) []string {
	a := []string{
		"--unit=" + strings.TrimSuffix(unitName(name), ".service"),
		"--description=Stack " + name,
		"-p", "Type=notify", "-p", "NotifyAccess=all", "-p", "KillMode=mixed", "-p", "Delegate=yes",
		"-p", fmt.Sprintf("TimeoutStartSec=%d", int(startTimeout.Seconds())),
		"-p", fmt.Sprintf("TimeoutStopSec=%d", int(haltTimeout.Seconds())),
		"-p", "Environment=NET_NAMING_SCHEME=" + namingScheme,
	}
	// At a shutdown systemd stops units in the reverse of their start
	// order: the stack's state directory and any bound path's mount (an
	// array at /pool or /cache) are unmounted only once the container is
	// down. Wants, not Requires: unmounting a pool by hand must not stop
	// the stack.
	if stateDir != "" {
		a = append(a, "-p", "WantsMountsFor="+stateDir)
	}
	for _, b := range binds {
		a = append(a, "-p", "WantsMountsFor="+b.Host)
	}
	a = append(a,
		"systemd-nspawn", "-M", name, "-D", filepath.Join(stateDir, "root"),
		"--notify-ready=yes", "--kill-signal=SIGRTMIN+3",
		"--private-users=pick", "--private-users-ownership=auto", "--network-veth",
		"--bind-ro=/nix/store",
		"--bind-ro="+profileDir+":"+stackProfile,
		"--bind-ro="+filepath.Join(stateDir, netFileName)+":"+stackNetFile,
		"--bind-ro="+filepath.Join(stateDir, netDirName)+":"+stackNetDir,
		"--bind-ro="+varsDir+":"+stackVarsDir+":idmap",
	)
	active := containerEnforcer.selectFrom(m.GrantEntries())
	if len(grantsOf[GPUGrant](active)) > 0 {
		a = append(a, "--bind=/dev/dri", "--property=DeviceAllow=char-drm rwm")
	}
	if len(grantsOf[ContainersGrant](active)) > 0 {
		a = append(a, "--system-call-filter=bpf add_key keyctl")
	}
	if len(grantsOf[APIGrant](active)) > 0 {
		a = append(a, "--bind-ro="+filepath.Join(stateDir, apiEnvDirName)+":"+stackAPIDir+":idmap")
	}
	for _, b := range binds {
		flag := "--bind="
		if b.ReadOnly {
			flag = "--bind-ro="
		}
		a = append(a, flag+b.Host+":"+b.Mount+":idmap")
	}
	if unitsDir != "" {
		a = append(a, "--bind-ro="+unitsDir+":"+stackMaskDir)
	}
	// No journal link: with a user namespace nspawn links the host's
	// /var/log/journal/<id> to a temporary path that is gone after the
	// stop. `journalctl -M <name>` reads the stack's journal without it.
	return append(a, "--link-journal=no", stackProfile+"/system/init")
}

// sameBoot reports whether two boot command lines boot the same container.
// Only the arguments from systemd-nspawn on count: the unit's properties
// before them (timeouts, ordering) change no container, and a stack is not
// restarted for them. Nor is it for the bind of its disabled services: a
// service is disabled or enabled in the running stack at once (maskLive).
// A scratch folder counts by its place in the stack alone (scratchKey).
func sameBoot(a, b []string) bool {
	return slices.Equal(nspawnPart(a), nspawnPart(b))
}

func nspawnPart(args []string) []string {
	if i := slices.Index(args, "systemd-nspawn"); i >= 0 {
		args = args[i:]
	}
	out := slices.DeleteFunc(slices.Clone(args), isMaskBind)
	stateDir := ""
	if i := slices.Index(out, "-D"); i >= 0 && i+1 < len(out) {
		stateDir = filepath.Dir(out[i+1])
	}
	for i, a := range out {
		if k, ok := scratchKey(a, stateDir); ok {
			out[i] = k
		}
	}
	return out
}

// bootArgs is the command line the stack boots ev's manifest with under the
// values stored now, its scratch placed by the RAM lent now.
func (s *Service) bootArgs(name string, ev enabledView) ([]string, error) {
	return s.bootArgsWith(name, ev, s.scratchPlan(ev.effective))
}

// bootArgsWith is bootArgs with the scratch placed by plan.
func (s *Service) bootArgsWith(name string, ev enabledView, plan []scratchMount) ([]string, error) {
	stateDir, err := s.stateDirWrite(context.Background(), name)
	if err != nil {
		return nil, err
	}
	vars, folders, err := s.loadBinds(name)
	if err != nil {
		return nil, err
	}
	eff := ev.effective
	binds, err := hostBinds(eff, vars, folders, s.host.StateDir)
	if err != nil {
		return nil, err
	}
	unitsDir := ""
	if s.host.UnitsDir != "" && len(ev.masks) > 0 {
		unitsDir = s.unitsDir(name)
	}
	a := nspawnArgs(name, stateDir, s.profileDir(name), s.varsDir(name), unitsDir, eff, binds)
	if s.host.StackRelay != "" && len(ev.manifest.discoveryProtocols()) > 0 {
		a = withStackRelay(a, s.host.StackRelay)
	}
	return withScratch(a, stateDir, plan), nil
}

// withStackRelay binds the relay binary into the stack, where the base
// module's homelab-stack-relay unit runs it (stack-base.nix). The stack
// keeps the binary it booted with until its restart, past a core update.
func withStackRelay(args []string, bin string) []string {
	last := len(args) - 1
	return append(slices.Clone(args[:last]), "--bind-ro="+bin+":"+stackRelayBin, args[last])
}

// bootedArgs are the arguments the stack's container was last booted with,
// or nil when that is not recorded (booted by a daemon before the record).
func bootedArgs(r store.Stack) []string { return decodeStringList(r.BootedArgs) }

// prepare creates what nspawn needs before the first boot: the profile
// directory, a root it accepts as an OS tree and the network file. The stack's
// state directory must already exist (created only at Add or Restore).
func (s *Service) prepare(ctx context.Context, name, subnet string) error {
	if err := s.ownLinks(ctx); err != nil {
		return err
	}
	stateDir, err := s.stateDirWrite(ctx, name)
	if err != nil {
		return err
	}
	root := filepath.Join(stateDir, "root")
	// World-readable on purpose: inside the stack the profile belongs to
	// nobody, and the root must be open to the stack's own users.
	if err := mkdirs(0o755, s.host.ProfilesDir, s.profileDir(name)); err != nil {
		return err
	}
	// The root is the stack's to write once it has booted, so the daemon
	// fills it in only when creating it: a later path-based mkdir or chmod
	// as host root would follow a symlink the stack left there.
	if !exists(root) {
		if err := mkdirs(0o755, root, filepath.Join(root, "etc"), filepath.Join(root, "usr"),
			filepath.Join(root, "var"), filepath.Join(root, "var/lib")); err != nil {
			return err
		}
		if err := writeFile(filepath.Join(root, "etc/os-release"), "", 0o644); err != nil {
			return err
		}
	}
	nf, err := networkFile(subnet)
	if err != nil {
		return err
	}
	if err := writeFile(netFileAt(stateDir), nf, 0o644); err != nil {
		return err
	}
	return s.writeHosts(ctx, name, subnet)
}

// mkdirs creates the directories with exactly mode, whatever the daemon's
// umask is.
func mkdirs(mode os.FileMode, paths ...string) error {
	for _, p := range paths {
		if err := os.MkdirAll(p, mode); err != nil {
			return err
		}
		if err := os.Chmod(p, mode); err != nil {
			return err
		}
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// unitState is systemd's state of the stack's unit ("active", "inactive",
// "failed", "activating", …), or "" when systemd did not answer.
func (s *Service) unitState(ctx context.Context, name string) string {
	if s.bus != nil {
		if st, err := s.bus.unitState(ctx, name); err == nil {
			return st
		}
	}
	return s.unitStateExec(ctx, name)
}

func (s *Service) unitStateExec(ctx context.Context, name string) string {
	res, _ := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "systemctl", Args: []string{"is-active", unitName(name)}, ExpectExit: []int{3, 4},
	})
	return strings.TrimSpace(res.Stdout)
}

// isRunning reports whether the stack's unit is active.
func (s *Service) isRunning(ctx context.Context, name string) bool {
	return s.unitState(ctx, name) == "active"
}

// isStopped reports whether the stack's container is known to be gone. No
// answer, or a unit that is starting or stopping, is not stopped: the
// stack's firewall may only be removed once nothing can use its interface.
func (s *Service) isStopped(ctx context.Context, name string) bool {
	st := s.unitState(ctx, name)
	return (st == "inactive" || st == "failed") && !s.machineRegistered(ctx, name)
}

// machineRegistered reports whether systemd still knows a container of this
// name. The container's own processes live in a scope beside the stack's
// unit, so they can outlive it when nspawn itself is killed.
func (s *Service) machineRegistered(ctx context.Context, name string) bool {
	_, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "machinectl", Args: []string{"show", name, "--property=State"}, ExpectExit: []int{1},
	})
	return err == nil
}

// reap ends a container that outlived its unit, so the name, the interface
// and the root are free for a new one.
func (s *Service) reap(ctx context.Context, name string) error {
	if !s.machineRegistered(ctx, name) {
		return nil
	}
	s.log.Warn("ending a stack container that outlived its unit", "stack", name)
	_, _ = s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "machinectl", Args: []string{"terminate", name}, ExpectExit: []int{1},
	})
	deadline := time.Now().Add(30 * time.Second)
	for s.machineRegistered(ctx, name) {
		if time.Now().After(deadline) {
			return fmt.Errorf("container %s is still registered after it was terminated", name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.healthEvery):
		}
	}
	return nil
}

// boot starts the stack's container and returns when its system is up.
func (s *Service) boot(ctx context.Context, name, subnet string, ev enabledView) error {
	s.mu.Lock()
	goingDown := s.goingDown
	s.mu.Unlock()
	if goingDown {
		return shuttingDown()
	}
	if err := s.reap(ctx, name); err != nil {
		return err
	}
	// A unit left over from a failed start would block the new one.
	_, _ = s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "systemctl", Args: []string{"reset-failed", unitName(name)}, ExpectExit: []int{1},
	})
	// The token file is written again when it went missing; the directory
	// is bound whenever the generation asks for an approved API scope.
	if err := s.syncAPIToken(ctx, name); err != nil {
		return fmt.Errorf("issuing the stack's API token: %w", err)
	}
	eff := ev.effective
	if len(grantsOf[APIGrant](containerEnforcer.selectFrom(eff.GrantEntries()))) > 0 {
		stateDir, err := s.stateDirWrite(ctx, name)
		if err != nil {
			return err
		}
		if err := mkdirs(0o700, apiEnvDirAt(stateDir)); err != nil {
			return err
		}
	}
	// The variables are rendered again on every boot: /run is empty after
	// a reboot, and a value may have changed while the stack was stopped.
	if err := s.renderVars(ctx, name, ev.manifest); err != nil {
		return fmt.Errorf("delivering the stack's variables: %w", err)
	}
	// A path the approval could not store gets its default stored now, so
	// the directory booted with is the one kept.
	s.materializePathsLogged(name, eff)
	// The hosts file and its directory are written on every boot so the
	// directory bind always exists and holds the current links.
	if err := s.writeHosts(ctx, name, subnet); err != nil {
		return fmt.Errorf("writing the stack's hosts file: %w", err)
	}
	// The journald drop-in beside it follows the host's memory profile.
	if dir, err := s.stateDirWrite(ctx, name); err == nil {
		if _, err := s.writeJournald(dir); err != nil {
			return fmt.Errorf("writing the stack's journald settings: %w", err)
		}
	}
	// The disabled services are written again on every boot too, for the
	// same reason, and so is a manifest that dropped one of them.
	if err := s.writeMasks(name, ev.masks); err != nil {
		return fmt.Errorf("writing the stack's disabled services: %w", err)
	}
	// The scratch folders are placed once, by the RAM lent now: the
	// folders on disk are emptied and made, then bound.
	plan := s.scratchPlan(ev.effective)
	if len(plan) > 0 {
		dir, err := s.stateDirWrite(ctx, name)
		if err == nil {
			err = prepareScratch(dir, plan)
		}
		if err != nil {
			return fmt.Errorf("preparing the stack's scratch folders: %w", err)
		}
	}
	args, err := s.bootArgsWith(name, ev, plan)
	if err != nil {
		return fmt.Errorf("binding the stack's paths: %w", err)
	}
	booted := make(chan error, 1)
	go func() {
		_, err := s.run(ctx, startTimeout+time.Minute, "systemd-run", args...)
		booted <- err
	}()
	if err := s.awaitBoot(ctx, name, subnet, booted); err != nil {
		return fmt.Errorf("starting the container: %w", err)
	}
	b, _ := json.Marshal(args)
	if err := s.st.Queries().SetStackBootedArgs(ctx, store.SetStackBootedArgsParams{Name: name, Args: string(b)}); err != nil {
		s.log.Warn("the stack's boot arguments not recorded", "stack", name, "error", err)
	}
	if err := s.st.Queries().SetStackBootedVars(ctx, store.SetStackBootedVarsParams{Name: name, Digest: s.deliveredDigest(name)}); err != nil {
		s.log.Warn("the stack's delivered values not recorded", "stack", name, "error", err)
	}
	return nil
}

// awaitBoot waits for systemd-run to return, which it does once the
// container reports ready. A stack whose units wait for the network is not
// ready until its link has an address at both ends, so the host end gets
// its address as soon as nspawn has created the interface, while the boot
// is still under way. Without it the stack sits out its network timeout
// first. connect configures the link again after the boot, so a link that
// could not be configured here is not an error.
func (s *Service) awaitBoot(ctx context.Context, name, subnet string, booted <-chan error) error {
	t := time.NewTicker(linkPoll)
	defer t.Stop()
	for {
		select {
		case err := <-booted:
			return err
		case <-t.C:
			// Exit code 1 is `ip` not finding the interface yet.
			if s.linkUp(ctx, name, subnet, 1) == nil {
				return <-booted
			}
		}
	}
}

// halt stops the stack's container. A unit systemd no longer knows (exit
// code 5: a transient unit is forgotten once it has stopped) is stopped.
func (s *Service) halt(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	s.thaw(ctx, name)
	_, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "systemctl", Args: []string{"stop", unitName(name)}, ExpectExit: []int{5},
	})
	var ce *cmdrunner.Error
	if err != nil && !(errors.As(err, &ce) && ce.Result.ExitCode == 5) {
		return fmt.Errorf("stopping the container: %w", err)
	}
	return s.reap(ctx, name)
}

// buildPath is the one store path `nix build --print-out-paths` prints.
func buildPath(stdout string) (string, error) {
	path := strings.TrimSpace(stdout)
	if !strings.HasPrefix(path, "/nix/store/") || strings.ContainsAny(path, " \n") {
		return "", errors.New("building: nix did not print one store path")
	}
	return path, nil
}

var currentGenRE = regexp.MustCompile(`(?m)^\s*(\d+)\s.*\(current\)\s*$`)

// runProfile runs nix-env with args on the stack's profile, and writes it to
// the context's command log first.
func (s *Service) runProfile(ctx context.Context, timeout time.Duration, name string, args ...string) (cmdrunner.Result, error) {
	const cmd = "nix-env"
	args = append([]string{"--profile", s.profile(name)}, args...)
	logCommand(ctx, cmd, args)
	return s.run(ctx, timeout, cmd, args...)
}

// setProfile makes system the newest generation of the stack's profile and
// returns its number.
func (s *Service) setProfile(ctx context.Context, name, system string) (int64, error) {
	if err := mkdirs(0o755, s.host.ProfilesDir, s.profileDir(name)); err != nil {
		return 0, err
	}
	if _, err := s.runProfile(ctx, 5*time.Minute, name, "--set", system); err != nil {
		return 0, fmt.Errorf("setting the profile: %w", err)
	}
	res, err := s.runProfile(ctx, time.Minute, name, "--list-generations")
	if err != nil {
		return 0, fmt.Errorf("reading the profile: %w", err)
	}
	m := currentGenRE.FindStringSubmatch(res.Stdout)
	if m == nil {
		return 0, errors.New("reading the profile: no current generation")
	}
	return strconv.ParseInt(m[1], 10, 64)
}

var profileLinkRE = regexp.MustCompile(`^system-(\d+)-link$`)

// profileGate refuses to boot a stack whose profile is at another generation
// than the database: its binds, grants and variables would be those of a
// different system. That happens when the database was restored after a
// rollback of the Live Extension (store/rollback.go).
func (s *Service) profileGate(name string, generation int64) error {
	link, err := os.Readlink(s.profile(name))
	if err != nil {
		return nil // no profile to compare; booting says what is wrong
	}
	m := profileLinkRE.FindStringSubmatch(filepath.Base(link))
	if m == nil || m[1] == strconv.FormatInt(generation, 10) {
		return nil
	}
	return httpx.Conflict("generation_mismatch",
		"the stack has generation %s installed, and the database records generation %d; check the stack for updates, or roll it back to another generation",
		m[1], generation)
}

// switchProfile points the stack's profile at an earlier generation.
func (s *Service) switchProfile(ctx context.Context, name string, generation int64) error {
	if _, err := s.runProfile(ctx, 5*time.Minute, name,
		"--switch-generation", strconv.FormatInt(generation, 10)); err != nil {
		return fmt.Errorf("switching the profile: %w", err)
	}
	return nil
}

// switchSystem activates the profile's current generation inside the
// running stack.
func (s *Service) switchSystem(ctx context.Context, name string) error {
	if _, err := s.run(ctx, switchTimeout, "systemd-run", "--machine="+name, "--wait", "--collect", "--quiet", "--",
		stackProfile+"/system/bin/switch-to-configuration", "switch"); err != nil {
		return fmt.Errorf("switching the system: %w", err)
	}
	return nil
}

// checkHealth runs the manifest's health check once. A manifest without one
// is healthy as soon as the container is up. A disabled service is not
// checked: it is meant to be stopped. A unit systemd skipped via Condition*=
// or ExecCondition= also passes without running.
func (s *Service) checkHealth(ctx context.Context, name, addr string, ev enabledView) error {
	h := ev.manifest.Health
	for _, u := range ev.enabledUnits(h.Units) {
		res, _ := s.r.Run(ctx, cmdrunner.Cmd{
			Module: "stacks", Name: "systemctl", Args: []string{"--machine=" + name, "is-active", "--", u}, ExpectExit: []int{1, 3, 4},
		})
		st := strings.TrimSpace(res.Stdout)
		if st == "active" {
			continue
		}
		if st == "inactive" {
			if state, ok := s.unitStates(ctx, name, []string{u})[u]; ok && (state.ActiveState == "active" || state.Skipped) {
				continue
			}
		}
		if st == "" {
			st = "unknown"
		}
		return fmt.Errorf("%s is %s", u, st)
	}
	if h.HTTP != nil {
		url := fmt.Sprintf("http://%s:%d%s", addr, h.HTTP.Port, h.HTTP.Path)
		if err := s.probe(ctx, url); err != nil {
			return fmt.Errorf("%s: %w", url, err)
		}
	}
	return nil
}

// waitHealthy polls the health check until it passes or healthTimeout runs
// out, and then returns the last failure.
func (s *Service) waitHealthy(ctx context.Context, name, addr string, ev enabledView) error {
	deadline := s.now().Add(s.healthTimeout)
	for {
		err := s.checkHealth(ctx, name, addr, ev)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !s.now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.healthEvery):
		}
	}
}

// probeClient does not follow redirects: the answer comes from the stack,
// and a redirect would send the daemon to an address the stack itself is
// not allowed to reach.
var probeClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// httpProbe is the default probe: a GET that must answer 2xx.
func httpProbe(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := probeClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

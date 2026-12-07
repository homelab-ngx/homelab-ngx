package stacks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"homelab-ngx.com/core/internal/mcast"
	"homelab-ngx.com/core/internal/storage"
)

// ManifestFile is the manifest's path in a stack repo.
const ManifestFile = "homelab-stack.json"

// ManifestVersion is the current stable manifest version ("major.minor").
// Every 1.x daemon reads every earlier 1.x manifest with the meaning it had;
// a breaking change raises the major version. Legacy integer versions 1 to 15
// remain readable for one transition release so installed stacks can move to
// 1.0 with homelab stacks migrate.
const ManifestVersion = "1.0"

// ManifestMajor is the major version of the stable manifest format.
const ManifestMajor = 1

// ManifestSchemaURL is the public JSON Schema URL for version 1.x manifests.
const ManifestSchemaURL = "https://homelab-ngx.com/schema/stack-1.json"

// MinBuildVersion is the oldest legacy integer manifest a stack is built from.
const MinBuildVersion = 7

// FlakeFile is the flake a buildable stack repo exposes its module in.
const FlakeFile = "flake.nix"

// Manifest is the daemon's model of what a stack repo declares about itself
// and asks of the host. File-format readers (manifest_v1.go for 1.x, and
// manifest_legacy.go temporarily for legacy integer versions 1 to 15) decode,
// validate and fill this model, including the named format facts below;
// nothing outside the readers compares Version.
//
// Routes, storage, path variables, GPU, egress, ports, containers, discovery,
// announce and API scopes are grants the operator approves; the health check,
// secrets, env variables, icons, services and the backup section are not.
// Name is the repo's own name: it suggests the name a stack is installed
// under, which the operator may choose instead.
type Manifest struct {
	Version string
	Name    string
	// Nixpkgs is the nixpkgs the repo recommends: a channel
	// (nixos-unstable, nixos-YY.MM) or a NixOS/nixpkgs commit.
	Nixpkgs string
	Routes  []Route
	Storage []Storage
	GPU     bool
	Egress  []Egress
	Ports   []Port
	// Containers lets the stack run podman, which needs the bpf, add_key
	// and keyctl system calls nspawn refuses by default.
	Containers bool
	Health     Health
	// API is the daemon API scopes (APIRead, APIControl) the stack may call
	// on the stack listener with its token.
	API []string
	// Secrets are the version 4 secret declarations. Not a grant.
	Secrets []Secret
	// Variables are the values the stack gets from the host: env, secret,
	// path and address variables.
	Variables []Variable
	// Backup is what the stack recommends backing up and the unit that
	// prepares it. Not a grant.
	Backup *Backup
	// Icon is the stack's icon, for the dashboard: an https URL, a file in
	// the repo or a slug (IconKind). Not a grant.
	Icon string
	// Services describe the stack's services, each by its unit inside the
	// stack. Not a grant.
	Services []ServiceMeta
	// AppsPinned says the stack's apps come from its own definition, such
	// as a container image pinned by digest or a package in the repo, so a
	// moved nixpkgs brings only dependencies (appversions.go). Not a grant.
	AppsPinned bool
	// Discovery is the UDP broadcast ports and multicast protocols the host
	// relays between its LAN and the stack (discovery.go, mcast.go). A grant.
	Discovery []Discovery
	// Announce is the DNS-SD services the host announces by mDNS on its LAN
	// for the stack (announce.go). A grant.
	Announce []Announce
	// AddedFolders tells the dashboard what the folders the operator adds
	// are to the stack, such as shares, and where they go. A hint, not a
	// grant.
	AddedFolders *AddedFoldersHint

	// Named facts set by the manifest reader. Code outside the readers
	// checks these instead of comparing Version.
	//
	// Present is true for every manifest returned by a reader and false for
	// the zero Manifest.
	Present bool
	// HasSecretsBind reports whether /run/secrets is rendered and bound
	// into the container.
	HasSecretsBind bool
	// SecretsInEnv reports whether /run/secrets/env includes secret values
	// alongside env values. When false, /run/secrets/env holds env values
	// only and secrets stay in their own files.
	SecretsInEnv bool
	// Buildable reports whether this manifest format can be built as a new
	// generation on the daemon's base module.
	Buildable bool
	// HasNixpkgs reports whether the stack builds with a daemon-managed
	// nixpkgs (from Nixpkgs or the operator's choice) rather than a pin
	// inside the repo's flake.
	HasNixpkgs bool
	// HasHostModule reports whether the build wrapper includes the daemon's
	// host module (folder owner IDs, firewall ports and host GPU drivers).
	HasHostModule bool
	// ResolvesAddresses reports whether egress destinations and port
	// clients may name "lan" or $VAR address variables resolved against the
	// host's networks and stored variables.
	ResolvesAddresses bool
	// HasHostBuiltins reports whether the host delivers HOMELAB_DOMAIN,
	// HOMELAB_DASHBOARD_URL and HOMELAB_GATEWAY into /run/secrets/env.
	HasHostBuiltins bool
	// GuessesIcons reports whether a missing stack or service icon defaults
	// to the slug named like the stack or the unit.
	GuessesIcons bool

	// legacyVersion is non-zero (1..15) when this Manifest was decoded from a
	// legacy integer manifest, so encodeManifest keeps its stored wire shape.
	legacyVersion int
}

// AddedFoldersHint is a manifest's hint for added folders: each one is named,
// and mounted at Under/<name>.
type AddedFoldersHint struct {
	// Under is the directory in the stack the named folders are mounted in.
	Under string
	// Label is what the stack calls them, such as "Shares".
	Label string
	// Description says what the stack does with them.
	Description string
	// ReadOnly is the default for a new folder; the operator may change it.
	ReadOnly bool
}

// ServiceMeta is what a manifest says about one of its services.
type ServiceMeta struct {
	// Unit is the service's main unit inside the stack, such as plex.service.
	Unit string
	// Icon is the service's icon, in the same forms as Manifest.Icon.
	Icon string
	// Package is the nixpkgs attribute the service's app is, such as mealie
	// or python3Packages.example. The update check reads its version at
	// each nixpkgs commit (appversions.go). Not a grant. Empty: not named.
	Package string
	// Label is the name shown for the service, such as "Deluge".
	Label string
	// Units are other units switched together with Unit, including helper
	// units (.service, .timer, .path, .socket).
	Units []string
	// Needs are other services (by main unit) this service cannot work
	// without.
	Needs []string
	// Required marks a service the operator cannot disable.
	Required bool
}

// AllUnits returns the service's main unit followed by any units switched
// with it.
func (s ServiceMeta) AllUnits() []string {
	out := make([]string, 0, 1+len(s.Units))
	out = append(out, s.Unit)
	return append(out, s.Units...)
}

// guessedUnitIcon returns the dashboard-icons slug guessed from a .service
// unit name (e.g. sonarr.service -> sonarr), or "" if the unit name is not a
// valid icon slug.
func guessedUnitIcon(unit string) string {
	base, ok := strings.CutSuffix(unit, ".service")
	if !ok {
		return ""
	}
	slug := strings.ToLower(base)
	if !slugRE.MatchString(slug) {
		return ""
	}
	return slug
}

// ResolvedServices returns every service of m in health.units order: each
// health unit is covered by its declared ServiceMeta, or stands as a service
// of its own when no service names it. A health unit listed in another
// service's Units belongs to that service rather than standing on its own.
func (m Manifest) ResolvedServices() []ServiceMeta {
	byUnit := make(map[string]ServiceMeta, len(m.Services))
	grouped := map[string]bool{}
	for _, s := range m.Services {
		byUnit[s.Unit] = s
		for _, u := range s.Units {
			grouped[u] = true
		}
	}
	out := make([]ServiceMeta, 0, len(m.Health.Units))
	for _, u := range m.Health.Units {
		if grouped[u] {
			continue
		}
		if s, ok := byUnit[u]; ok {
			out = append(out, ServiceMeta{
				Unit:     s.Unit,
				Icon:     s.Icon,
				Package:  s.Package,
				Label:    s.Label,
				Units:    slices.Clone(s.Units),
				Needs:    slices.Clone(s.Needs),
				Required: s.Required,
			})
		} else {
			sm := ServiceMeta{Unit: u}
			if m.GuessesIcons {
				sm.Icon = guessedUnitIcon(u)
			}
			out = append(out, sm)
		}
	}
	return out
}

// ServiceFor returns the resolved service that owns unit (either as its main
// Unit or in its Units).
func (m Manifest) ServiceFor(unit string) (ServiceMeta, bool) {
	for _, s := range m.ResolvedServices() {
		if s.Unit == unit || slices.Contains(s.Units, unit) {
			return s, true
		}
	}
	return ServiceMeta{}, false
}

// Backup is a manifest's backup section.
type Backup struct {
	// Prepare is a oneshot unit inside the stack (its dump job) that is
	// started and waited for before the stack's folders are copied.
	Prepare string
	// Folders are the directories worth backing up.
	Folders []BackupDir
}

// BackupDir is one recommended folder: a path inside the stack, or the host
// directory of one of its path variables.
type BackupDir struct {
	Label    string
	Path     string
	Variable string
	Exclude  []BackupIgnore
}

// Key names the folder within its stack: its path, or its variable's name.
// A backup refers to the folder by it, so a folder whose path changes is a
// new folder.
func (d BackupDir) Key() string {
	if d.Variable != "" {
		return d.Variable
	}
	return d.Path
}

// BackupIgnore is a pattern left out of a recommended folder, and why.
type BackupIgnore struct {
	Pattern string
	Reason  string
}

// BackupDirs are the recommended folders m declares.
func (m Manifest) BackupDirs() []BackupDir {
	if m.Backup == nil {
		return nil
	}
	return m.Backup.Folders
}

// Secret is one secret a version 4 manifest declares by name. The value
// never comes from the repo.
type Secret struct {
	Name        string
	Description string
}

// Variable kinds.
const (
	// VarEnv is a plain value.
	VarEnv = "env"
	// VarSecret is a write-only value. It has no default.
	VarSecret = "secret"
	// VarPath is a host directory bound into the stack at Mount.
	VarPath = "path"
	// VarAddress is a list of IPv4 addresses, CIDRs and the words lan, vpn
	// and tailnet (Nets) the operator gives: an egress destination or the
	// clients of a port grant that name it ($NAME) take their addresses
	// from it, and the stack reads it like an env value, with the words as
	// CIDRs.
	VarAddress = "address"
)

// Variable is one value a manifest declares. Its value never comes from the
// repo; a default is what an env (pre-version 7) or path variable resolves
// to while the operator has stored none.
type Variable struct {
	Name        string
	Kind        string
	Description string
	Required    bool
	Default     *string
	// Mount and ReadOnly are a path's bind inside the stack.
	Mount    string
	ReadOnly bool
	// Type (env only) is what the value is, for the dashboard's input:
	// string, number or boolean. Values are not checked against it.
	Type string
	// Enum (env only) lists the values allowed; a value outside it is
	// refused.
	Enum []string
	// Owner and Group (path only) name a user and a group of the stack that
	// take the uid and gid of the host directory, so the stack pins no host
	// ids. The stack declares the user or group itself.
	Owner string
	Group string
	// Single (address only) is whether the value is one IPv4 address: no
	// CIDR, no network word and no list.
	Single bool
}

// Types of an env variable.
const (
	TypeString  = "string"
	TypeNumber  = "number"
	TypeBoolean = "boolean"
)

// maxEnum bounds a variable's allowed values.
const maxEnum = 64

// Vars are the variables m declares. A version 4 secret reads as a required
// secret; storage stays a fixed bind and is not a variable.
func (m Manifest) Vars() []Variable {
	if len(m.Secrets) == 0 {
		return m.Variables
	}
	out := make([]Variable, 0, len(m.Secrets))
	for _, sec := range m.Secrets {
		out = append(out, Variable{Name: sec.Name, Kind: VarSecret, Description: sec.Description, Required: true})
	}
	return out
}

// Variable returns the variable m declares under name.
func (m Manifest) Variable(name string) (Variable, bool) {
	for _, v := range m.Vars() {
		if v.Name == name {
			return v, true
		}
	}
	return Variable{}, false
}

// addressVar checks that name is an address variable m declares.
func (m Manifest) addressVar(name string) error {
	if v, ok := m.Variable(name); !ok || v.Kind != VarAddress {
		return fmt.Errorf("$%s is not an address variable this manifest declares", name)
	}
	return nil
}

// pathVars are m's path variables, in manifest order.
func (m Manifest) pathVars() []Variable {
	var out []Variable
	for _, v := range m.Variables {
		if v.Kind == VarPath {
			out = append(out, v)
		}
	}
	return out
}

// API scopes a manifest may ask for. They are the scopes of the same name
// the daemon registers its operations with.
const (
	// APIRead is every GET on the stack listener.
	APIRead = "read"
	// APIControl starts, stops and restarts stack units and stacks.
	APIControl = "control"
)

// HasAPI reports whether the manifest grants scope.
func (m Manifest) HasAPI(scope string) bool { return slices.Contains(m.API, scope) }

// Route publishes one hostname through Caddy to a port in the stack. Host
// may be a single label, which the host serves under its private domain
// (SetPrivateDomain): "immich" is immich.<domain>.
type Route struct {
	Host string
	Port int
	// MaxBody raises Caddy's request body limit, e.g. "50GB". Empty keeps
	// the default.
	MaxBody string
	// Reason is why the stack asks for this route, as the manifest states it.
	Reason string
}

// Storage binds a host path into the stack. The stack's root has full
// control of a writable path.
type Storage struct {
	HostPath string
	Mount    string
	ReadOnly bool
}

// Egress opens one destination beyond the default (the internet and Caddy
// on 443). To is "host", a CIDR, or $NAME, an address variable whose value
// the operator gives. PortEnd is internal-only (for operator-added egress
// port ranges) and is never read from a manifest.
type Egress struct {
	To      string
	Port    int
	PortEnd int
	Proto   string
	Reason  string
}

// Port forwards a port on the host's own addresses to a port in the stack,
// for clients in From only: CIDRs, "lan" (the host's LAN) and $NAME (an
// address variable). It is for protocols Caddy cannot carry, such as Plex's
// direct connections or RTSP.
type Port struct {
	Port   int
	To     int
	Proto  string
	From   []string
	Reason string
}

// Discovery is one way LAN devices find the stack. Port is a UDP port whose
// IPv4 broadcasts the host relays both ways between its LAN and the stack,
// for local discovery such as Syncthing's (21027). Protocol is a multicast
// discovery protocol (mcast.Protocols) the host tunnels to the stack's
// relay, which puts the host's LAN address in place of the stack's own
// (mcast.go). An entry has one or the other.
type Discovery struct {
	Port     int
	Protocol string
	Reason   string
}

// discoveryPorts are m's broadcast ports.
func (m Manifest) discoveryPorts() []int {
	var out []int
	for _, d := range m.Discovery {
		if d.Protocol == "" {
			out = append(out, d.Port)
		}
	}
	return out
}

// discoveryProtocols are m's multicast discovery protocols.
func (m Manifest) discoveryProtocols() []string {
	var out []string
	for _, d := range m.Discovery {
		if d.Protocol != "" {
			out = append(out, d.Protocol)
		}
	}
	return out
}

// discoveryDenied are ports whose broadcasts are the host's own network:
// DNS and DHCP.
var discoveryDenied = map[int]bool{53: true, 67: true, 68: true}

// Health decides whether a generation is kept after a switch.
type Health struct {
	// Units must all be active.
	Units []string
	HTTP  *HTTPProbe
}

// HTTPProbe must answer 2xx on the stack's address.
type HTTPProbe struct {
	Port int
	Path string
}

// EgressHost is the Egress.To value for the host itself.
const EgressHost = "host"

// FromLAN is the Port.From value for the host's LAN.
const FromLAN = "lan"

// varRef is the address variable an egress destination or port client names
// ($NAME), if it names one.
func varRef(s string) (string, bool) {
	n, ok := strings.CutPrefix(s, "$")
	return n, ok && ValidVariableName(n)
}

// privateDomain is the host's private domain, under which a route label is
// served. The daemon sets it once at startup; without it a label stays a
// label, which is fine for reading a manifest (the CLI) but not for serving
// one.
var privateDomain atomic.Pointer[string]

// SetPrivateDomain sets the domain route labels are served under.
func SetPrivateDomain(d string) {
	d = strings.TrimSuffix(strings.ToLower(d), ".")
	privateDomain.Store(&d)
}

// PrivateDomain is the domain route labels are served under, or "".
func PrivateDomain() string {
	if d := privateDomain.Load(); d != nil {
		return *d
	}
	return ""
}

// IsLabel reports whether a route host is a single label, not a full
// hostname.
func IsLabel(host string) bool { return labelRE.MatchString(host) }

// builtinNames are the variables the host fills in itself.
var builtinNames = []string{BuiltinToken, "HOMELAB_API_URL", BuiltinDomain, BuiltinDashboardURL, BuiltinGateway}

// IsBuiltin reports whether name is a variable the host fills in.
func IsBuiltin(name string) bool { return slices.Contains(builtinNames, name) }

var (
	// A stack name is also the machine name, the container's hostname and
	// part of its unit and firewall table names; 32 fits all of them. The
	// host interface takes only its first 12 characters (HostIface).
	nameRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	hostRE  = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,}$`)
	labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// A user or group name inside the stack.
	accountRE     = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	unitRE        = regexp.MustCompile(`^[A-Za-z0-9:_.@-]+\.service$`)
	serviceUnitRE = regexp.MustCompile(`^[A-Za-z0-9:_.@-]+\.(service|timer|path|socket)$`)
	maxBodyRE     = regexp.MustCompile(`^[1-9][0-9]{0,5}(KB|MB|GB)$`)
	// A stack variable's name is also a file name, a URL segment and an
	// environment variable.
	varNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	// A nixpkgs channel a manifest may name.
	channelRE = regexp.MustCompile(`^nixos-(unstable|[0-9]{2}\.[0-9]{2})$`)
	// A full git commit.
	commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// maxSecretDescription bounds a declared variable's description.
const maxSecretDescription = 300

// maxBackupLabel bounds a recommended folder's label and an exclude's reason
// and pattern.
const maxBackupLabel = 300

// maxAddedLabel bounds the added folders hint's label, a heading.
const maxAddedLabel = 40

// StacksStateDir holds every stack's container root and stored variables:
// appdata/stacks under the host's cache directory (SetCacheDir).
var StacksStateDir = StateDirIn("/var/lib/homelab") // config.DefaultCacheDir

// StateDirIn is the stacks' state directory under the cache directory cache.
func StateDirIn(cache string) string { return path.Join(cache, "appdata", "stacks") }

// SetCacheDir puts the stacks' state under the host's cache directory. The
// daemon and the CLI call it once at start, before any stack is touched.
func SetCacheDir(cache string) { StacksStateDir = StateDirIn(cache) }

// hostPathDenied are host trees no stack may be given: the store, the
// host's own state and configuration, kernel filesystems, and the other
// stacks' state.
func hostPathDenied() []string {
	return []string{StacksStateDir, "/nix", "/etc", "/run", "/var", "/proc", "/sys", "/dev", "/boot", "/root", "/home", "/tmp", "/usr", "/bin"}
}

// portDenied are host ports a stack may not take over: SSH, DNS, and
// Caddy's HTTP and HTTPS.
var portDenied = map[int]bool{22: true, 53: true, 80: true, 443: true}

// mountDenied are paths inside the stack a bind may not cover.
var mountDenied = []string{"/nix", "/etc", "/run", "/proc", "/sys", "/dev", "/usr", "/bin"}

// hostUnitsClash refuses health units that the host would show under one
// name (<stack>-<unit>) when the stack is installed as stack.
func hostUnitsClash(stack string, m Manifest) error {
	hostNames := map[string]bool{}
	for i, u := range m.Health.Units {
		n := hostUnitName(stack, u)
		if hostNames[n] {
			return fmt.Errorf("health.units[%d]: %q and another unit are both shown as %s", i, u, n)
		}
		hostNames[n] = true
	}
	return nil
}

// ValidName reports whether s can name a stack.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// ValidVariableName reports whether s can name a stack variable: 1-64
// characters of A-Z, 0-9 and '_', starting with a letter.
func ValidVariableName(s string) bool { return varNameRE.MatchString(s) }

// ValidNixpkgs reports whether s names a nixpkgs: a channel or a commit.
func ValidNixpkgs(s string) bool { return channelRE.MatchString(s) || commitRE.MatchString(s) }

var majorMinorRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// parseMajorMinor splits a "major.minor" version string such as "1.0".
func parseMajorMinor(s string) (major, minor int, ok bool) {
	parts := majorMinorRE.FindStringSubmatch(s)
	if parts == nil {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(parts[1])
	min, err2 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return maj, min, true
}

type manifestVersion struct {
	isStr  bool
	major  int
	minor  int
	raw    string
	legacy int
}

// peekManifestVersion reads the version field from a JSON manifest without
// rejecting format-specific fields, so ParseManifest can pick the reader for
// that version.
func peekManifestVersion(data []byte) (manifestVersion, error) {
	var head struct {
		Version json.RawMessage `json:"version"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&head); err != nil {
		return manifestVersion{}, fmt.Errorf("decode: %w", err)
	}
	if dec.More() {
		return manifestVersion{}, errors.New("decode: trailing data after the manifest")
	}
	raw := bytes.TrimSpace(head.Version)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return manifestVersion{}, fmt.Errorf("version: is required (use %q)", ManifestVersion)
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return manifestVersion{}, fmt.Errorf("version: %w", err)
		}
		maj, min, ok := parseMajorMinor(s)
		if !ok {
			return manifestVersion{}, fmt.Errorf("version: %q must be \"major.minor\" (such as %q)", s, ManifestVersion)
		}
		return manifestVersion{isStr: true, major: maj, minor: min, raw: s}, nil
	}
	if raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9') {
		var n int
		if err := json.Unmarshal(raw, &n); err != nil {
			return manifestVersion{}, fmt.Errorf("version: must be a string (such as %q), not a decimal number", ManifestVersion)
		}
		return manifestVersion{legacy: n}, nil
	}
	return manifestVersion{}, fmt.Errorf("version: must be a string (such as %q)", ManifestVersion)
}

// ParseManifest picks the reader for data's version, decodes and validates
// it, and returns the daemon's Manifest model. Unknown fields are an error:
// a field this daemon does not know could be a grant it would otherwise
// skip without asking.
func ParseManifest(data []byte) (Manifest, error) {
	v, err := peekManifestVersion(data)
	if err != nil {
		return Manifest{}, err
	}
	if v.isStr {
		if v.major != ManifestMajor {
			return Manifest{}, fmt.Errorf("version: %q is not supported (this daemon reads version %d.x)", v.raw, ManifestMajor)
		}
		return parseV1Manifest(data)
	}
	if v.legacy >= 1 && v.legacy <= legacyManifestMaxVersion {
		return parseLegacyManifest(data)
	}
	return Manifest{}, fmt.Errorf("version: %d is not supported (this daemon reads version %q and legacy versions 1 to %d)", v.legacy, ManifestVersion, legacyManifestMaxVersion)
}

// encodeManifest serializes m in the wire shape of its version, so stored
// manifests in SQLite and stacks.lock.json keep the format they were
// decoded from.
func encodeManifest(m Manifest) (string, error) {
	if m.legacyVersion >= 1 && m.legacyVersion <= legacyManifestMaxVersion {
		return encodeLegacyManifest(m)
	}
	if maj, _, ok := parseMajorMinor(m.Version); ok && maj == ManifestMajor {
		return encodeV1Manifest(m)
	}
	return "", fmt.Errorf("manifest version %q cannot be encoded", m.Version)
}

// manifestToAPI converts the daemon's Manifest model to the API's
// StackManifest view.
func manifestToAPI(m Manifest) StackManifest {
	routes := make([]StackManifestRoute, len(m.Routes))
	for i, r := range m.Routes {
		routes[i] = StackManifestRoute{Host: r.Host, Port: r.Port, MaxBody: r.MaxBody, Reason: r.Reason}
	}
	stor := make([]StackManifestStorage, len(m.Storage))
	for i, s := range m.Storage {
		stor[i] = StackManifestStorage{HostPath: s.HostPath, Mount: s.Mount, ReadOnly: s.ReadOnly}
	}
	egress := make([]StackManifestEgress, len(m.Egress))
	for i, e := range m.Egress {
		egress[i] = StackManifestEgress{To: e.To, Port: e.Port, Proto: StackManifestEgressProto(e.Proto), Reason: e.Reason}
	}
	ports := make([]StackManifestPort, len(m.Ports))
	for i, p := range m.Ports {
		from := slices.Clone(p.From)
		if from == nil {
			from = []string{}
		}
		ports[i] = StackManifestPort{Port: p.Port, To: p.To, Proto: StackManifestPortsProto(p.Proto), From: from, Reason: p.Reason}
	}
	healthUnits := slices.Clone(m.Health.Units)
	if healthUnits == nil {
		healthUnits = []string{}
	}
	var healthHTTP *StackManifestHealthHttp
	if m.Health.HTTP != nil {
		healthHTTP = &StackManifestHealthHttp{Port: m.Health.HTTP.Port, Path: m.Health.HTTP.Path}
	}
	var api []string
	if len(m.API) > 0 {
		api = slices.Clone(m.API)
	}
	var secrets []StackManifestSecret
	if len(m.Secrets) > 0 {
		secrets = make([]StackManifestSecret, len(m.Secrets))
		for i, s := range m.Secrets {
			secrets[i] = StackManifestSecret{Name: s.Name, Description: s.Description}
		}
	}
	var vars []StackManifestVariable
	if len(m.Variables) > 0 {
		vars = make([]StackManifestVariable, len(m.Variables))
		for i, v := range m.Variables {
			var def *string
			if v.Default != nil {
				d := *v.Default
				def = &d
			}
			vars[i] = StackManifestVariable{
				Name:        v.Name,
				Kind:        StackVariableKind(v.Kind),
				Description: v.Description,
				Required:    v.Required,
				Default:     def,
				Mount:       v.Mount,
				ReadOnly:    v.ReadOnly,
				Type:        v.Type,
				Enum:        slices.Clone(v.Enum),
				Owner:       v.Owner,
				Group:       v.Group,
				Single:      v.Single,
			}
		}
	}
	var backup *StackManifestBackup
	if m.Backup != nil && (m.Backup.Prepare != "" || len(m.Backup.Folders) > 0) {
		var folders []StackManifestBackupFolder
		if len(m.Backup.Folders) > 0 {
			folders = make([]StackManifestBackupFolder, len(m.Backup.Folders))
			for i, f := range m.Backup.Folders {
				var ex []StackManifestBackupExclude
				if len(f.Exclude) > 0 {
					ex = make([]StackManifestBackupExclude, len(f.Exclude))
					for j, x := range f.Exclude {
						ex[j] = StackManifestBackupExclude{Pattern: x.Pattern, Reason: x.Reason}
					}
				}
				folders[i] = StackManifestBackupFolder{Label: f.Label, Path: f.Path, Variable: f.Variable, Exclude: ex}
			}
		}
		backup = &StackManifestBackup{Prepare: m.Backup.Prepare, Folders: folders}
	}
	var services []StackManifestService
	if len(m.Services) > 0 {
		services = make([]StackManifestService, len(m.Services))
		for i, s := range m.Services {
			services[i] = manifestServiceView(s)
		}
	}
	var discovery []StackManifestDiscovery
	if len(m.Discovery) > 0 {
		discovery = make([]StackManifestDiscovery, len(m.Discovery))
		for i, d := range m.Discovery {
			discovery[i] = StackManifestDiscovery{Port: d.Port, Protocol: d.Protocol, Reason: d.Reason}
		}
	}
	var announce []StackManifestAnnounce
	if len(m.Announce) > 0 {
		announce = make([]StackManifestAnnounce, len(m.Announce))
		for i, a := range m.Announce {
			announce[i] = StackManifestAnnounce{Name: a.Name, Type: a.Type, Port: a.Port, TXT: slices.Clone(a.TXT), Reason: a.Reason}
		}
	}
	var addedFolders *StackManifestAddedFolders
	if m.AddedFolders != nil {
		addedFolders = &StackManifestAddedFolders{
			Under:       m.AddedFolders.Under,
			Label:       m.AddedFolders.Label,
			Description: m.AddedFolders.Description,
			ReadOnly:    m.AddedFolders.ReadOnly,
		}
	}
	return StackManifest{
		Version:      m.Version,
		Name:         m.Name,
		Nixpkgs:      m.Nixpkgs,
		Routes:       routes,
		Storage:      stor,
		Gpu:          m.GPU,
		Egress:       egress,
		Ports:        ports,
		Containers:   m.Containers,
		Health:       StackManifestHealth{Units: healthUnits, Http: healthHTTP},
		Api:          api,
		Secrets:      secrets,
		Variables:    vars,
		Backup:       backup,
		Icon:         m.Icon,
		Services:     services,
		AppsPinned:   m.AppsPinned,
		Discovery:    discovery,
		Announce:     announce,
		AddedFolders: addedFolders,
	}
}

// ValidBackupPattern checks a pattern that leaves files out of a backed-up
// folder. It is anchored, starting with "/" (the folder itself) or "**/"
// (any depth), and uses only literal characters, "*", "**" and "?", so one
// pattern means the same to rclone and to restic.
func ValidBackupPattern(p string) error {
	rest, ok := strings.CutPrefix(p, "**/")
	if !ok {
		rest, ok = strings.CutPrefix(p, "/")
	}
	if !ok {
		return fmt.Errorf("%q must start with / (the folder itself) or **/ (any depth)", p)
	}
	if rest == "" {
		return fmt.Errorf("%q names nothing", p)
	}
	if len(p) > maxBackupLabel {
		return fmt.Errorf("pattern longer than %d bytes", maxBackupLabel)
	}
	if strings.Contains(p, "***") {
		return fmt.Errorf("%q: use * or **", p)
	}
	for _, r := range p {
		if strings.ContainsRune("[]{}\\", r) || r < 0x20 || r == 0x7f {
			return fmt.Errorf("%q may use only plain characters, *, ** and ?", p)
		}
	}
	return nil
}

func validPort(p int) error {
	if p < 1 || p > 65535 {
		return fmt.Errorf("%d is not a port", p)
	}
	return nil
}

// cleanAbs accepts only an absolute path already in its shortest form, so a
// path cannot hide a parent step or be written two ways.
func cleanAbs(p string) error {
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("%q must be absolute", p)
	}
	if path.Clean(p) != p || strings.ContainsAny(p, ":\\\n\x00") {
		return fmt.Errorf("%q must be a plain path without '.', '..', a trailing slash, ':' or '\\'", p)
	}
	return nil
}

func under(p string, roots []string) (string, bool) {
	for _, r := range roots {
		if p == r || strings.HasPrefix(p, r+"/") {
			return r, true
		}
	}
	return "", false
}

func validHostPath(p string) error {
	if err := cleanAbs(p); err != nil {
		return err
	}
	// The pools are under /var, which is otherwise the host's own.
	if rest, ok := strings.CutPrefix(p, storage.MountRoot+"/"); ok {
		if !strings.Contains(rest, "/") {
			return fmt.Errorf("%q is a whole pool; name the directory the stack needs", p)
		}
		return nil
	}
	if r, ok := under(p, hostPathDenied()); ok {
		return fmt.Errorf("%q is under %s, which no stack may be given", p, r)
	}
	// A whole top-level tree such as /srv is never the narrowest path.
	if strings.Count(p, "/") < 2 {
		return fmt.Errorf("%q is a whole top-level directory; name the directory the stack needs", p)
	}
	return nil
}

func validMount(p string) error {
	if err := cleanAbs(p); err != nil {
		return err
	}
	if p == "/" {
		return errors.New("\"/\" cannot be a mount point")
	}
	if r, ok := under(p, mountDenied); ok {
		return fmt.Errorf("%q is under %s, which the stack's own system owns", p, r)
	}
	return nil
}

// ── grants ──────────────────────────────────────────────────────────────

// Grant kinds.
const (
	GrantRoute      = "route"
	GrantStorage    = "storage"
	GrantGPU        = "gpu"
	GrantEgress     = "egress"
	GrantPort       = "port"
	GrantContainers = "containers"
	GrantAPI        = "api"
	GrantDiscovery  = "discovery"
	GrantAnnounce   = "announce"
)

// GrantField is one named value of a grant.
type GrantField struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Grant is one thing a manifest asks of the host, as structured fields.
// Key is a stable identifier for the grant; Subject is the primary value
// naming it (host, path, variable, port, service type, protocol or scope).
type Grant struct {
	Key     string       `json:"key"`
	Kind    string       `json:"kind"`
	Subject string       `json:"subject"`
	Fields  []GrantField `json:"fields"`
	Reason  string       `json:"reason,omitempty"`
}

// Summary formats g as a compact single line for notification text.
func (g Grant) Summary() string {
	if len(g.Fields) == 0 {
		return g.Subject
	}
	parts := make([]string, 0, len(g.Fields))
	for _, f := range g.Fields {
		v := f.Value
		if v == "" && g.Kind == GrantAnnounce && f.Name == "name" {
			v = "stack name"
		}
		if v != "" {
			parts = append(parts, f.Name+"="+v)
		}
	}
	if len(parts) == 0 {
		return g.Subject
	}
	return g.Subject + " (" + strings.Join(parts, ", ") + ")"
}

// MayFail reports whether declining this grant (storage, GPU or containers)
// may keep the stack from starting.
func (g Grant) MayFail() bool {
	return g.Kind == GrantStorage || g.Kind == GrantGPU || g.Kind == GrantContainers
}

// RequiresRestart reports whether changing this grant after install takes
// effect at the next restart rather than live.
func (g Grant) RequiresRestart() bool {
	return g.Kind == GrantStorage || g.Kind == GrantGPU || g.Kind == GrantContainers || g.Kind == GrantAPI
}

func (r Route) grantKey() string    { return "route:" + r.Host }
func (s Storage) grantKey() string  { return "storage:" + s.HostPath }
func (v Variable) grantKey() string { return "storage:" + v.Name }
func (e Egress) grantKey() string {
	return "egress:" + e.To + ":" + FormatPortSpec(e.Port, e.PortEnd, e.Proto)
}
func (p Port) grantKey() string { return fmt.Sprintf("port:%d/%s", p.Port, p.Proto) }
func (d Discovery) grantKey() string {
	if d.Protocol != "" {
		return "discovery:" + d.Protocol
	}
	return fmt.Sprintf("discovery:%d", d.Port)
}

// Grants lists everything m asks for, in manifest order.
func (m Manifest) Grants() []Grant {
	out := []Grant{}
	for _, r := range m.Routes {
		out = append(out, r.grant())
	}
	for _, s := range m.Storage {
		out = append(out, s.grant())
	}
	for _, v := range m.pathVars() {
		out = append(out, v.grant())
	}
	if m.GPU {
		out = append(out, Grant{Key: "gpu", Kind: GrantGPU, Subject: "/dev/dri", Fields: []GrantField{}})
	}
	for _, e := range m.Egress {
		out = append(out, e.grant())
	}
	for _, p := range m.Ports {
		out = append(out, p.grant())
	}
	for _, d := range m.Discovery {
		out = append(out, d.grant())
	}
	for _, a := range m.Announce {
		out = append(out, a.grant())
	}
	if m.Containers {
		out = append(out, Grant{
			Key:     "containers",
			Kind:    GrantContainers,
			Subject: "podman",
			Fields:  []GrantField{{Name: "syscalls", Value: "bpf, add_key, keyctl"}},
		})
	}
	for _, a := range m.API {
		out = append(out, Grant{Key: "api:" + a, Kind: GrantAPI, Subject: a, Fields: []GrantField{}})
	}
	return out
}

func (r Route) grant() Grant {
	fields := []GrantField{}
	if r.Port > 0 {
		fields = append(fields, GrantField{Name: "port", Value: fmt.Sprintf("%d", r.Port)})
	}
	if r.MaxBody != "" {
		fields = append(fields, GrantField{Name: "max_body", Value: r.MaxBody})
	}
	return Grant{Key: r.grantKey(), Kind: GrantRoute, Subject: r.Host, Fields: fields, Reason: r.Reason}
}

func (s Storage) grant() Grant {
	mode := "read-write"
	if s.ReadOnly {
		mode = "read-only"
	}
	return Grant{
		Key:     s.grantKey(),
		Kind:    GrantStorage,
		Subject: s.HostPath,
		Fields: []GrantField{
			{Name: "mount", Value: s.Mount},
			{Name: "mode", Value: mode},
		},
	}
}

func (v Variable) grant() Grant {
	mode := "read-write"
	if v.ReadOnly {
		mode = "read-only"
	}
	fields := []GrantField{
		{Name: "mount", Value: v.Mount},
		{Name: "mode", Value: mode},
	}
	if v.Default != nil {
		fields = append(fields, GrantField{Name: "default", Value: *v.Default})
	}
	return Grant{Key: v.grantKey(), Kind: GrantStorage, Subject: v.Name, Fields: fields}
}

func (e Egress) grant() Grant {
	return Grant{
		Key:     e.grantKey(),
		Kind:    GrantEgress,
		Subject: addrValue(e.To),
		Fields:  []GrantField{{Name: "port", Value: FormatPortSpec(e.Port, e.PortEnd, e.Proto)}},
		Reason:  e.Reason,
	}
}

func (d Discovery) grant() Grant {
	if p, ok := mcast.Protocols[d.Protocol]; ok {
		mode := "searches, announcements"
		if p.Announces == nil {
			mode = "searches"
		}
		return Grant{
			Key:     d.grantKey(),
			Kind:    GrantDiscovery,
			Subject: d.Protocol,
			Fields: []GrantField{
				{Name: "group", Value: p.Group.String()},
				{Name: "mode", Value: mode},
			},
			Reason: d.Reason,
		}
	}
	return Grant{
		Key:     d.grantKey(),
		Kind:    GrantDiscovery,
		Subject: fmt.Sprintf("%d/udp", d.Port),
		Fields:  []GrantField{{Name: "mode", Value: "broadcast"}},
		Reason:  d.Reason,
	}
}

func (p Port) grant() Grant {
	from := make([]string, len(p.From))
	for i, c := range p.From {
		from[i] = addrValue(c)
	}
	return Grant{
		Key:     p.grantKey(),
		Kind:    GrantPort,
		Subject: fmt.Sprintf("%d/%s", p.Port, p.Proto),
		Fields: []GrantField{
			{Name: "from", Value: strings.Join(from, ", ")},
			{Name: "stack_port", Value: fmt.Sprintf("%d", p.To)},
		},
		Reason: p.Reason,
	}
}

// addrValue is an egress destination or port client as a verbatim identifier:
// a variable reference drops its leading $, while network words and CIDRs stay
// as written.
func addrValue(s string) string {
	if n, ok := varRef(s); ok {
		return n
	}
	return s
}

// NewGrants returns what next asks for that approved does not already
// allow. An empty result means next can replace approved without asking.
// Dropping a grant, and going from read-write to read-only on the same
// paths, need no approval. A path variable is new unless approved already
// binds its mount: as a path variable, whose host path the operator chose,
// or as storage from the path's default, so moving storage to a path
// variable with the same bind asks nothing.
func NewGrants(approved, next Manifest) []Grant {
	routes := map[string]bool{}
	for _, r := range approved.Routes {
		routes[r.Host] = true
	}
	type bind struct{ host, mount string }
	binds := map[bind]bool{} // value: writable
	for _, s := range approved.Storage {
		binds[bind{s.HostPath, s.Mount}] = !s.ReadOnly
	}
	paths := map[string]bool{} // mount of an approved path variable: writable
	for _, v := range approved.pathVars() {
		paths[v.Mount] = !v.ReadOnly
	}
	type egressKey struct {
		to            string
		port, portEnd int
		proto         string
	}
	egress := map[egressKey]bool{}
	for _, e := range approved.Egress {
		egress[egressKey{e.To, e.Port, e.PortEnd, e.Proto}] = true
	}

	out := []Grant{}
	all := next.Grants()
	i := 0
	take := func() Grant { g := all[i]; i++; return g }
	for _, r := range next.Routes {
		if g := take(); !routes[r.Host] {
			out = append(out, g)
		}
	}
	for _, s := range next.Storage {
		g := take()
		writable, ok := binds[bind{s.HostPath, s.Mount}]
		if !ok || (!s.ReadOnly && !writable) {
			out = append(out, g)
		}
	}
	for _, v := range next.pathVars() {
		g := take()
		writable, ok := paths[v.Mount]
		if !ok && v.Default != nil {
			writable, ok = binds[bind{*v.Default, v.Mount}]
		}
		if !ok || (!v.ReadOnly && !writable) {
			out = append(out, g)
		}
	}
	if next.GPU {
		if g := take(); !approved.GPU {
			out = append(out, g)
		}
	}
	for _, e := range next.Egress {
		if g := take(); !egress[egressKey{e.To, e.Port, e.PortEnd, e.Proto}] {
			out = append(out, g)
		}
	}
	for _, p := range next.Ports {
		if g := take(); !portAllowed(approved.Ports, p) {
			out = append(out, g)
		}
	}
	for _, d := range next.Discovery {
		if g := take(); !slices.ContainsFunc(approved.Discovery, func(a Discovery) bool { return a.Port == d.Port && a.Protocol == d.Protocol }) {
			out = append(out, g)
		}
	}
	for _, a := range next.Announce {
		if g := take(); !slices.ContainsFunc(approved.Announce, a.equal) {
			out = append(out, g)
		}
	}
	if next.Containers {
		if g := take(); !approved.Containers {
			out = append(out, g)
		}
	}
	for _, a := range next.API {
		if g := take(); !approved.HasAPI(a) {
			out = append(out, g)
		}
	}
	return out
}

// NewServices returns the resolved services next introduces that approved does
// not already have (by main unit). An empty result means next adds no service.
func NewServices(approved, next Manifest) []ServiceMeta {
	known := make(map[string]bool)
	for _, s := range approved.ResolvedServices() {
		known[s.Unit] = true
	}
	out := []ServiceMeta{}
	for _, s := range next.ResolvedServices() {
		if !known[s.Unit] {
			out = append(out, s)
		}
	}
	return out
}

// portAllowed reports whether an approved port forward already covers p:
// the same host port, protocol and target, and every client range of p
// inside one the operator approved.
func portAllowed(approved []Port, p Port) bool {
	for _, a := range approved {
		if a.Port != p.Port || a.Proto != p.Proto || a.To != p.To {
			continue
		}
		covered := true
		for _, c := range p.From {
			if !prefixCovered(a.From, c) {
				covered = false
				break
			}
		}
		return covered
	}
	return false
}

func prefixCovered(ranges []string, c string) bool {
	if _, ok := varRef(c); ok || c == FromLAN {
		return slices.Contains(ranges, c)
	}
	cp, err := netip.ParsePrefix(c)
	if err != nil {
		return false
	}
	for _, r := range ranges {
		rp, err := netip.ParsePrefix(r)
		if err == nil && rp.Bits() <= cp.Bits() && rp.Contains(cp.Addr()) {
			return true
		}
	}
	return false
}

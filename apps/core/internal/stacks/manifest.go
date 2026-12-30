package stacks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/nixbuild"
	"homelab-ngx.com/core/internal/storage"
)

// ManifestFile is the manifest's path in a stack repo.
const ManifestFile = "homelab-stack.json"

// ManifestMajor is the major version of the stable manifest format. Every
// 1.x host reads every earlier 1.x manifest with the meaning it had; a
// breaking change raises the major version. The newest minor a host reads is
// HostManifestMinor, from the embedded schema.
const ManifestMajor = 1

// ManifestSchemaURL is the public JSON Schema URL for version 1.x manifests.
const ManifestSchemaURL = "https://homelab-ngx.com/schema/stack-1.json"

// FlakeFile is the flake a stack repo exposes its module in.
const FlakeFile = "flake.nix"

// Manifest is the daemon's model of what a stack repo declares about itself
// and asks of the host. The version 1.x reader (manifest_v1.go) decodes,
// validates and fills this model.
//
// Routes, path variables, GPU, egress, ports, containers, discovery,
// announce and API scopes are grants the operator approves; the health check,
// env, secret and address variables, icons, services and the backup section
// are not.
// Name is the repo's own name: it suggests the name a stack is installed
// under, which the operator may choose instead.
type Manifest struct {
	Version string
	Name    string
	// Description is one sentence on what the stack is. Not a grant.
	Description string
	// Nixpkgs is the nixpkgs the repo recommends: a channel
	// (nixos-unstable, nixos-YY.MM) or a NixOS/nixpkgs commit.
	Nixpkgs string
	// grants holds every grant this manifest asks of the host in manifest order.
	grants []GrantEntry
	Health Health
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
	// AddedFolders tells the dashboard what the folders the operator adds
	// are to the stack, such as shares, and where they go. A hint, not a
	// grant.
	AddedFolders *AddedFoldersHint
	// Scratch are folders in the stack for throwaway files, such as a
	// transcoder's segments. Not a grant.
	Scratch []ScratchDir

	// Present is true for every manifest returned by a reader and false for
	// the zero Manifest.
	Present bool
}

// AddedFoldersHint is a manifest's hint for added folders: each one is named,
// and mounted at Under/<name>.
type AddedFoldersHint struct {
	// Under is the directory in the stack the named folders are mounted in.
	Under string `json:"under"`
	// Label is what the stack calls them, such as "Shares".
	Label string `json:"label"`
	// Description says what the stack does with them.
	Description string `json:"description,omitempty"`
	// ReadOnly is the default for a new folder; the operator may change it.
	ReadOnly bool `json:"read_only,omitempty"`
}

// ScratchDir is a folder in the stack for files nothing keeps: a tmpfs of
// its own when the host has RAM to spare (between MinMB and MaxMB), else a
// folder on disk, beside the stack's root, emptied at every start. Never
// backed up.
type ScratchDir struct {
	// Path is where the folder is in the stack.
	Path string
	// MinMB is the smallest tmpfs worth having, MiB; with less RAM to
	// spare the folder is on disk.
	MinMB int
	// MaxMB is the most RAM the folder takes, MiB.
	MaxMB int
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
	// Description says what the app does, from the upstream project's own tagline.
	Description string
	// Upstream is the upstream project's homepage (https URL).
	Upstream string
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
				Unit:        s.Unit,
				Icon:        s.Icon,
				Package:     s.Package,
				Label:       s.Label,
				Description: s.Description,
				Upstream:    s.Upstream,
				Units:       slices.Clone(s.Units),
				Needs:       slices.Clone(s.Needs),
				Required:    s.Required,
			})
		} else {
			out = append(out, ServiceMeta{Unit: u, Icon: guessedUnitIcon(u)})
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
	Prepare string `json:"prepare,omitempty"`
	// After is a oneshot unit inside the stack that is started and waited
	// for after the stack's snapshots finish, whether they succeeded or
	// failed.
	After string `json:"after,omitempty"`
	// Restored is a oneshot unit inside the stack that is started once
	// after a restore, once the stack is running.
	Restored string `json:"restored,omitempty"`
	// Folders are the directories worth backing up.
	Folders []BackupDir `json:"folders,omitempty"`
}

func (b *Backup) empty() bool {
	return b == nil || (b.Prepare == "" && b.After == "" && b.Restored == "" && len(b.Folders) == 0)
}

// BackupDir is one recommended folder: a path inside the stack, or the host
// directory of one of its path variables.
type BackupDir struct {
	Label    string         `json:"label"`
	Path     string         `json:"path,omitempty"`
	Variable string         `json:"variable,omitempty"`
	Exclude  []BackupIgnore `json:"exclude,omitempty"`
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
	Pattern string `json:"pattern"`
	Reason  string `json:"reason"`
}

// BackupDirs are the recommended folders m declares.
func (m Manifest) BackupDirs() []BackupDir {
	if m.Backup == nil {
		return nil
	}
	return m.Backup.Folders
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
// repo; a default is what a path variable resolves to while the operator has
// stored none.
type Variable struct {
	Name        string  `json:"name"`
	Kind        string  `json:"kind"`
	Description string  `json:"description,omitempty"`
	Required    bool    `json:"required,omitempty"`
	Default     *string `json:"default,omitempty"`
	// Mount and ReadOnly are a path's bind inside the stack.
	Mount    string `json:"mount,omitempty"`
	ReadOnly bool   `json:"read_only,omitempty"`
	// Type (env only) is what the value is, for the dashboard's input:
	// string, number or boolean. Values are not checked against it.
	Type string `json:"type,omitempty"`
	// Enum (env only) lists the values allowed; a value outside it is
	// refused.
	Enum []string `json:"enum,omitempty"`
	// Owner and Group (path only) name a user and a group of the stack that
	// take the uid and gid of the host directory, so the stack pins no host
	// ids. The stack declares the user or group itself.
	Owner string `json:"owner,omitempty"`
	Group string `json:"group,omitempty"`
	// Single (address only) is whether the value is one IPv4 address: no
	// CIDR, no network word and no list.
	Single bool `json:"single,omitempty"`
}

// Types of an env variable.
const (
	TypeString  = "string"
	TypeNumber  = "number"
	TypeBoolean = "boolean"
)

// maxEnum bounds a variable's allowed values.
const maxEnum = 64

// Vars are the variables m declares.
func (m Manifest) Vars() []Variable { return m.Variables }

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

// GrantEntries returns every grant entry m asks of the host, in manifest order.
func (m Manifest) GrantEntries() []GrantEntry { return m.grants }

// pathVars are m's active path variables (from its storage grants), in manifest order.
func (m Manifest) pathVars() []Variable {
	sg := grantsOf[StorageGrant](m.grants)
	if len(sg) == 0 {
		return nil
	}
	out := make([]Variable, len(sg))
	for i, s := range sg {
		out[i] = s.Variable
	}
	return out
}

// HasAPI reports whether the manifest grants scope.
func (m Manifest) HasAPI(scope string) bool {
	return slices.ContainsFunc(grantsOf[APIGrant](m.grants), func(a APIGrant) bool { return a.Scope == scope })
}

// discoveryProtocols are m's multicast discovery protocols.
func (m Manifest) discoveryProtocols() []string {
	return discoveryProtocolsFrom(m.grants)
}

func discoveryPortsFrom(entries []GrantEntry) []int {
	var out []int
	for _, d := range grantsOf[Discovery](entries) {
		if d.Protocol == "" {
			out = append(out, d.Port)
		}
	}
	return out
}

func discoveryProtocolsFrom(entries []GrantEntry) []string {
	var out []string
	for _, d := range grantsOf[Discovery](entries) {
		if d.Protocol != "" {
			out = append(out, d.Protocol)
		}
	}
	return out
}

// Health decides whether a generation is kept after a switch.
type Health struct {
	// Units must all be active.
	Units []string   `json:"units,omitempty"`
	HTTP  *HTTPProbe `json:"http,omitempty"`
}

// HTTPProbe must answer 2xx on the stack's address.
type HTTPProbe struct {
	Port int    `json:"port"`
	Path string `json:"path"`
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

// normalizeDomain canonicalizes a host private domain (lower-case, no trailing dot).
func normalizeDomain(d string) string {
	return strings.TrimSuffix(strings.ToLower(d), ".")
}

// IsLabel reports whether a route host is a single label, not a full
// hostname.
func IsLabel(host string) bool { return labelRE.MatchString(host) }

// BuiltinURLPrefix is the prefix of the built-in variables carrying the real
// https:// URL of each suggested host route: HOMELAB_URL_<LABEL>, where
// <LABEL> is the manifest's first label in upper case with '-' replaced by '_'.
const BuiltinURLPrefix = "HOMELAB_URL_"

// builtinNames are the variables the host fills in itself.
var builtinNames = []string{BuiltinToken, "HOMELAB_API_URL", BuiltinDomain, BuiltinDashboardURL, BuiltinGateway}

// IsBuiltin reports whether name is a variable the host fills in.
func IsBuiltin(name string) bool { return slices.Contains(builtinNames, name) }

// isRouteURLVar reports whether name has the prefix of the route URL
// built-ins. Manifests may still declare such a name (the manifest rules
// stay as they were); the operator cannot set one by hand.
func isRouteURLVar(name string) bool { return strings.HasPrefix(name, BuiltinURLPrefix) }

// RouteURLVarName returns the built-in variable name (HOMELAB_URL_<LABEL>) for
// a manifest route grant host, or "" if host has no label.
func RouteURLVarName(host string) string {
	label, _, _ := strings.Cut(normalizeDomain(host), ".")
	if label == "" {
		return ""
	}
	return BuiltinURLPrefix + strings.ReplaceAll(strings.ToUpper(label), "-", "_")
}

var (
	// A stack name is also the machine name, the container's hostname and
	// part of its unit and firewall table names; 32 fits all of them. The
	// host interface takes only its first 12 characters (HostIface).
	nameRE  = regexp.MustCompile(nixbuild.StackNamePattern)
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
	commitRE = regexp.MustCompile(nixbuild.CommitPattern)
)

// maxSecretDescription bounds a declared variable's description.
const maxSecretDescription = 300

// maxBackupLabel bounds a recommended folder's label and an exclude's reason
// and pattern.
const maxBackupLabel = 300

// maxAddedLabel bounds the added folders hint's label, a heading.
const maxAddedLabel = 40

// StateDirIn is the stacks' state directory under the cache directory cache.
func StateDirIn(cache string) string { return path.Join(cache, "appdata", "stacks") }

// hostPathDenied are fixed host trees no stack may be given: the store, the
// host's own state and configuration, and kernel filesystems.
var hostPathDenied = []string{"/nix", "/etc", "/run", "/var", "/proc", "/sys", "/dev", "/boot", "/root", "/home", "/tmp", "/usr", "/bin"}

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
// rejecting format-specific fields, so a reader can check the version for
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
		return manifestVersion{}, fmt.Errorf("version: is required (use %q)", "1.0")
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return manifestVersion{}, fmt.Errorf("version: %w", err)
		}
		maj, min, ok := parseMajorMinor(s)
		if !ok {
			return manifestVersion{}, fmt.Errorf("version: %q must be \"major.minor\" (such as %q)", s, "1.0")
		}
		return manifestVersion{isStr: true, major: maj, minor: min, raw: s}, nil
	}
	if raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9') {
		var n int
		if err := json.Unmarshal(raw, &n); err != nil {
			return manifestVersion{}, fmt.Errorf("version: must be a string (such as %q), not a decimal number", "1.0")
		}
		return manifestVersion{legacy: n}, nil
	}
	return manifestVersion{}, fmt.Errorf("version: must be a string (such as %q)", "1.0")
}

// encodeManifest serializes m in the version 1.x wire shape for SQLite and
// stacks.lock.json.
func encodeManifest(m Manifest) (string, error) {
	if maj, _, ok := parseMajorMinor(m.Version); ok && maj == ManifestMajor {
		return encodeV1Manifest(m)
	}
	return "", fmt.Errorf("manifest version %q cannot be encoded", m.Version)
}

// manifestToAPI converts the daemon's Manifest model to the API's
// StackManifest view (non-grant metadata only; grants live in StackRevision.Grants).
func manifestToAPI(m Manifest) StackManifest {
	healthUnits := slices.Clone(m.Health.Units)
	if healthUnits == nil {
		healthUnits = []string{}
	}
	var healthHTTP *StackManifestHealthHttp
	if m.Health.HTTP != nil {
		healthHTTP = &StackManifestHealthHttp{Port: m.Health.HTTP.Port, Path: m.Health.HTTP.Path}
	}
	var vars []StackManifestVariable
	if len(m.Variables) > 0 {
		vars = make([]StackManifestVariable, len(m.Variables))
		for i, v := range m.Variables {
			vars[i] = StackManifestVariable{
				Name:        v.Name,
				Kind:        StackVariableKind(v.Kind),
				Description: v.Description,
				Required:    v.Required,
				Default:     clonePtr(v.Default),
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
	if !m.Backup.empty() {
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
		backup = &StackManifestBackup{
			Prepare:  m.Backup.Prepare,
			After:    m.Backup.After,
			Restored: m.Backup.Restored,
			Folders:  folders,
		}
	}
	var services []StackManifestService
	if len(m.Services) > 0 {
		services = make([]StackManifestService, len(m.Services))
		for i, s := range m.Services {
			services[i] = manifestServiceView(s)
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
		Description:  m.Description,
		Nixpkgs:      m.Nixpkgs,
		Health:       StackManifestHealth{Units: healthUnits, Http: healthHTTP},
		Variables:    vars,
		Backup:       backup,
		Icon:         m.Icon,
		Services:     services,
		AppsPinned:   m.AppsPinned,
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

// validHostPath checks a host path a manifest declares, or a stored value
// as it resolves: it may be on an array (/pool/<sub>, /cache2/<sub> …) or, as
// a path a stack had before partitions were refused, under MountRoot.
// Neither a whole array nor its appdata or .snapshots folder is accepted.
func validHostPath(p, stateDir string) error {
	return hostPath(p, stateDir, nil, true)
}

// hostPath checks p as a stack's host folder. arrays are where the host's
// arrays mount (an array made before roles still under MountRoot among
// them); a path that is under MountRoot and on none of them is on a plain
// partition, accepted only when partitions is true. extraDenied lists any
// additional forbidden roots (such as a custom configured app-data folder).
func hostPath(p, stateDir string, arrays []string, partitions bool, extraDenied ...string) error {
	if err := cleanAbs(p); err != nil {
		return err
	}
	for _, d := range extraDenied {
		if d == "" {
			continue
		}
		if r, ok := under(p, []string{d}); ok {
			return fmt.Errorf("%q is under %s, where stacks keep their state, which no stack may be given", p, r)
		}
	}
	root := ""
	if first, _, _ := strings.Cut(p[1:], "/"); storage.IsArrayPath("/" + first) {
		root = "/" + first
	}
	for _, a := range arrays {
		if p == a || strings.HasPrefix(p, a+"/") {
			root = a
		}
	}
	if root != "" {
		if p == root {
			return fmt.Errorf("%q is a whole Pool or Cache; name the directory the stack needs", p)
		}
		top, _, _ := strings.Cut(strings.TrimPrefix(p, root+"/"), "/")
		switch top {
		case storage.AppdataDir:
			return fmt.Errorf("%q is under %s/%s, where stacks keep their state, which no stack may be given", p, root, top)
		case storage.SnapshotsDir:
			return fmt.Errorf("%q is under %s/%s, where backups keep their snapshots, which no stack may be given", p, root, top)
		}
		return nil
	}
	if rest, ok := strings.CutPrefix(p, storage.MountRoot+"/"); ok {
		if !partitions {
			return fmt.Errorf("%q is on a partition, which is for copying files only; pick a folder on a Pool or Cache", p)
		}
		if !strings.Contains(rest, "/") {
			return fmt.Errorf("%q is a whole partition; name the directory the stack needs", p)
		}
		return nil
	}
	if stateDir == "" {
		stateDir = defaultStateDir
	}
	stateDenied := []string{stateDir}
	if path.Base(stateDir) == "stacks" && path.Base(path.Dir(stateDir)) == storage.AppdataDir {
		stateDenied = append(stateDenied, path.Dir(stateDir))
	}
	if r, ok := under(p, stateDenied); ok {
		return fmt.Errorf("%q is under %s, which no stack may be given", p, r)
	}
	if r, ok := under(p, hostPathDenied); ok {
		return fmt.Errorf("%q is under %s, which no stack may be given", p, r)
	}
	// A whole top-level tree such as /srv is never the narrowest path.
	if strings.Count(p, "/") < 2 {
		return fmt.Errorf("%q is a whole top-level directory; name the directory the stack needs", p)
	}
	return nil
}

// onPartition reports whether p, a valid host path, is on a plain partition
// rather than on one of arrays.
func onPartition(p string, arrays []string) bool {
	if _, ok := strings.CutPrefix(p, storage.MountRoot+"/"); !ok {
		return false
	}
	return !slices.ContainsFunc(arrays, func(a string) bool { return p == a || strings.HasPrefix(p, a+"/") })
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
	Name  StackGrantFieldName `json:"name"`
	Value string              `json:"value"`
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
		if v == "" && g.Kind == GrantAnnounce && f.Name == GrantFieldName {
			v = "stack name"
		}
		if v != "" {
			parts = append(parts, string(f.Name)+"="+v)
		}
	}
	if len(parts) == 0 {
		return g.Subject
	}
	return g.Subject + " (" + strings.Join(parts, ", ") + ")"
}

// MayFail reports whether declining this grant may keep the stack from starting.
func (g Grant) MayFail() bool {
	return grantMayFail(StackGrantKind(g.Kind))
}

// RequiresRestart reports whether changing this grant after install takes
// effect at the next restart rather than live.
func (g Grant) RequiresRestart() bool {
	return grantRequiresRestart(StackGrantKind(g.Kind))
}

// Grants lists everything m asks for, in manifest order.
func (m Manifest) Grants() []Grant {
	out := make([]Grant, 0, len(m.grants))
	for _, e := range m.grants {
		out = append(out, grantOf(e))
	}
	return out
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
// Dropping a grant, and narrowing an approved grant (such as read-write to
// read-only or narrower port client ranges), need no approval.
func NewGrants(approved, next Manifest) []Grant {
	approvedEntries := approved.GrantEntries()
	out := []Grant{}
	for _, want := range next.GrantEntries() {
		covered := false
		for _, have := range approvedEntries {
			if have.GrantKind() == want.GrantKind() && want.CoveredBy(have) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, grantOf(want))
		}
	}
	return out
}

// Apps returns the services of m that are apps, in manifest order: the
// resolved services with a description. The other services support the apps.
// The check's preselection uses it, and the marketplace listing will too, so
// both name the same services as apps.
func Apps(m Manifest) []ServiceMeta {
	out := []ServiceMeta{}
	for _, s := range m.ResolvedServices() {
		if strings.TrimSpace(s.Description) != "" {
			out = append(out, s)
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

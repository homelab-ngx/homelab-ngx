package stacks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/mcast"
)

// legacyManifestMaxVersion is the last integer manifest version read by the
// transition parser. Versions 1 to 15 stay here only for the release that
// introduces version "1.0" so installed stacks keep running until they move.
const legacyManifestMaxVersion = 15

// legacyManifest is the JSON wire shape of manifest versions 1 to 15.
type legacyManifest struct {
	Version      int                     `json:"version"`
	Name         string                  `json:"name"`
	Nixpkgs      string                  `json:"nixpkgs,omitempty"`
	Routes       []legacyRoute           `json:"routes"`
	Storage      []legacyStorage         `json:"storage"`
	GPU          bool                    `json:"gpu"`
	Egress       []legacyEgress          `json:"egress"`
	Ports        []legacyPort            `json:"ports"`
	Containers   bool                    `json:"containers"`
	Health       legacyHealth            `json:"health"`
	API          []string                `json:"api,omitempty"`
	Secrets      []legacySecret          `json:"secrets,omitempty"`
	Variables    []legacyVariable        `json:"variables,omitempty"`
	Backup       *legacyBackup           `json:"backup,omitempty"`
	Icon         string                  `json:"icon,omitempty"`
	Services     []legacyServiceMeta     `json:"services,omitempty"`
	AppsPinned   bool                    `json:"apps_pinned,omitempty"`
	Discovery    []legacyDiscovery       `json:"discovery,omitempty"`
	Announce     []legacyAnnounce        `json:"announce,omitempty"`
	AddedFolders *legacyAddedFoldersHint `json:"added_folders,omitempty"`
}

type legacyAddedFoldersHint struct {
	Under       string `json:"under"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	ReadOnly    bool   `json:"read_only"`
}

type legacyServiceMeta struct {
	Unit     string   `json:"unit"`
	Icon     string   `json:"icon,omitempty"`
	Package  string   `json:"package,omitempty"`
	Label    string   `json:"label,omitempty"`
	Units    []string `json:"units,omitempty"`
	Needs    []string `json:"needs,omitempty"`
	Required bool     `json:"required,omitempty"`
}

type legacyBackup struct {
	Prepare string            `json:"prepare,omitempty"`
	Folders []legacyBackupDir `json:"folders,omitempty"`
}

type legacyBackupDir struct {
	Label    string               `json:"label"`
	Path     string               `json:"path,omitempty"`
	Variable string               `json:"variable,omitempty"`
	Exclude  []legacyBackupIgnore `json:"exclude,omitempty"`
}

func (d legacyBackupDir) key() string {
	if d.Variable != "" {
		return d.Variable
	}
	return d.Path
}

type legacyBackupIgnore struct {
	Pattern string `json:"pattern"`
	Reason  string `json:"reason"`
}

type legacySecret struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type legacyVariable struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Description string   `json:"description"`
	Required    bool     `json:"required"`
	Default     *string  `json:"default,omitempty"`
	Mount       string   `json:"mount,omitempty"`
	ReadOnly    bool     `json:"read_only,omitempty"`
	Type        string   `json:"type,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	Group       string   `json:"group,omitempty"`
	Single      bool     `json:"single,omitempty"`
}

type legacyRoute struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	MaxBody string `json:"max_body,omitempty"`
}

type legacyStorage struct {
	HostPath string `json:"host_path"`
	Mount    string `json:"mount"`
	ReadOnly bool   `json:"read_only"`
}

type legacyEgress struct {
	To    string `json:"to"`
	Port  int    `json:"port"`
	Proto string `json:"proto"`
}

type legacyPort struct {
	Port  int      `json:"port"`
	To    int      `json:"to"`
	Proto string   `json:"proto"`
	From  []string `json:"from"`
}

type legacyDiscovery struct {
	Port     int    `json:"port,omitempty"`
	Protocol string `json:"protocol,omitempty"`
}

type legacyAnnounce struct {
	Name string   `json:"name,omitempty"`
	Type string   `json:"type"`
	Port int      `json:"port,omitempty"`
	TXT  []string `json:"txt,omitempty"`
}

func (a legacyAnnounce) nameVar() (string, bool) {
	return strings.CutPrefix(a.Name, "$")
}

func (a legacyAnnounce) instance(stack string) string {
	if a.Name != "" {
		return a.Name
	}
	return stack
}

func (a legacyAnnounce) proto() string {
	return a.Type[strings.LastIndexByte(a.Type, '_')+1:]
}

type legacyHealth struct {
	Units []string         `json:"units"`
	HTTP  *legacyHTTPProbe `json:"http,omitempty"`
}

type legacyHTTPProbe struct {
	Port int    `json:"port"`
	Path string `json:"path"`
}

// parseLegacyManifest decodes, normalizes and validates a version 1 to 15
// manifest and fills the daemon's Manifest model.
func parseLegacyManifest(data []byte) (Manifest, error) {
	var l legacyManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return Manifest{}, fmt.Errorf("decode: %w", err)
	}
	if dec.More() {
		return Manifest{}, errors.New("decode: trailing data after the manifest")
	}
	l.normalize()
	m := l.toManifest()
	if err := l.validate(m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// normalize fills defaults so two legacy manifests that mean the same compare
// equal and encode without nulls.
func (l *legacyManifest) normalize() {
	if l.Routes == nil {
		l.Routes = []legacyRoute{}
	}
	if domain := PrivateDomain(); l.Version >= 8 && domain != "" {
		for i := range l.Routes {
			if IsLabel(l.Routes[i].Host) {
				l.Routes[i].Host += "." + domain
			}
		}
	}
	if l.Storage == nil {
		l.Storage = []legacyStorage{}
	}
	if l.Egress == nil {
		l.Egress = []legacyEgress{}
	}
	if l.Ports == nil {
		l.Ports = []legacyPort{}
	}
	if l.Health.Units == nil {
		l.Health.Units = []string{}
	}
	if len(l.API) == 0 {
		l.API = nil
	}
	if len(l.Secrets) == 0 {
		l.Secrets = nil
	}
	if len(l.Variables) == 0 {
		l.Variables = nil
	}
	if len(l.Services) == 0 {
		l.Services = nil
	} else {
		for i := range l.Services {
			if len(l.Services[i].Units) == 0 {
				l.Services[i].Units = nil
			}
			if len(l.Services[i].Needs) == 0 {
				l.Services[i].Needs = nil
			}
		}
	}
	if len(l.Discovery) == 0 {
		l.Discovery = nil
	}
	if len(l.Announce) == 0 {
		l.Announce = nil
	}
	if b := l.Backup; b != nil {
		if b.Prepare == "" && len(b.Folders) == 0 {
			l.Backup = nil
		} else {
			if len(b.Folders) == 0 {
				b.Folders = nil
			}
			for i := range b.Folders {
				if len(b.Folders[i].Exclude) == 0 {
					b.Folders[i].Exclude = nil
				}
			}
		}
	}
	for i := range l.Ports {
		p := &l.Ports[i]
		if p.To == 0 {
			p.To = p.Port
		}
		if p.Proto == "" {
			p.Proto = "tcp"
		}
		if p.From == nil {
			p.From = []string{}
		}
		for j, c := range p.From {
			if pr, err := netip.ParsePrefix(c); err == nil {
				p.From[j] = pr.Masked().String()
			}
		}
	}
	for i := range l.Egress {
		if l.Egress[i].Proto == "" {
			l.Egress[i].Proto = "tcp"
		}
		if p, err := netip.ParsePrefix(l.Egress[i].To); err == nil {
			l.Egress[i].To = p.Masked().String()
		}
	}
}

func (l legacyManifest) toManifest() Manifest {
	routes := make([]Route, len(l.Routes))
	for i, r := range l.Routes {
		routes[i] = Route{Host: r.Host, Port: r.Port, MaxBody: r.MaxBody}
	}
	stor := make([]Storage, len(l.Storage))
	for i, s := range l.Storage {
		stor[i] = Storage{HostPath: s.HostPath, Mount: s.Mount, ReadOnly: s.ReadOnly}
	}
	egress := make([]Egress, len(l.Egress))
	for i, e := range l.Egress {
		egress[i] = Egress{To: e.To, Port: e.Port, Proto: e.Proto}
	}
	ports := make([]Port, len(l.Ports))
	for i, p := range l.Ports {
		from := slices.Clone(p.From)
		if from == nil {
			from = []string{}
		}
		ports[i] = Port{Port: p.Port, To: p.To, Proto: p.Proto, From: from}
	}
	healthUnits := slices.Clone(l.Health.Units)
	if healthUnits == nil {
		healthUnits = []string{}
	}
	var httpProbe *HTTPProbe
	if l.Health.HTTP != nil {
		httpProbe = &HTTPProbe{Port: l.Health.HTTP.Port, Path: l.Health.HTTP.Path}
	}
	var secrets []Secret
	if len(l.Secrets) > 0 {
		secrets = make([]Secret, len(l.Secrets))
		for i, s := range l.Secrets {
			secrets[i] = Secret{Name: s.Name, Description: s.Description}
		}
	}
	var vars []Variable
	if len(l.Variables) > 0 {
		vars = make([]Variable, len(l.Variables))
		for i, v := range l.Variables {
			var def *string
			if v.Default != nil {
				d := *v.Default
				def = &d
			}
			vars[i] = Variable{
				Name:        v.Name,
				Kind:        v.Kind,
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
	var backup *Backup
	if l.Backup != nil {
		var folders []BackupDir
		if len(l.Backup.Folders) > 0 {
			folders = make([]BackupDir, len(l.Backup.Folders))
			for i, f := range l.Backup.Folders {
				var ex []BackupIgnore
				if len(f.Exclude) > 0 {
					ex = make([]BackupIgnore, len(f.Exclude))
					for j, x := range f.Exclude {
						ex[j] = BackupIgnore{Pattern: x.Pattern, Reason: x.Reason}
					}
				}
				folders[i] = BackupDir{Label: f.Label, Path: f.Path, Variable: f.Variable, Exclude: ex}
			}
		}
		backup = &Backup{Prepare: l.Backup.Prepare, Folders: folders}
	}
	var services []ServiceMeta
	if len(l.Services) > 0 {
		services = make([]ServiceMeta, len(l.Services))
		for i, s := range l.Services {
			sm := ServiceMeta{Unit: s.Unit, Icon: s.Icon, Package: s.Package}
			if l.Version >= 14 {
				sm.Label = s.Label
				sm.Units = slices.Clone(s.Units)
				sm.Needs = slices.Clone(s.Needs)
				sm.Required = s.Required
			}
			services[i] = sm
		}
	}
	var discovery []Discovery
	if len(l.Discovery) > 0 {
		discovery = make([]Discovery, len(l.Discovery))
		for i, d := range l.Discovery {
			discovery[i] = Discovery{Port: d.Port, Protocol: d.Protocol}
		}
	}
	var announce []Announce
	if len(l.Announce) > 0 {
		announce = make([]Announce, len(l.Announce))
		for i, a := range l.Announce {
			announce[i] = Announce{Name: a.Name, Type: a.Type, Port: a.Port, TXT: slices.Clone(a.TXT)}
		}
	}
	var addedFolders *AddedFoldersHint
	if l.AddedFolders != nil {
		addedFolders = &AddedFoldersHint{
			Under:       l.AddedFolders.Under,
			Label:       l.AddedFolders.Label,
			Description: l.AddedFolders.Description,
			ReadOnly:    l.AddedFolders.ReadOnly,
		}
	}
	return Manifest{
		Version:      strconv.Itoa(l.Version),
		Name:         l.Name,
		Nixpkgs:      l.Nixpkgs,
		Routes:       routes,
		Storage:      stor,
		GPU:          l.GPU,
		Egress:       egress,
		Ports:        ports,
		Containers:   l.Containers,
		Health:       Health{Units: healthUnits, HTTP: httpProbe},
		API:          slices.Clone(l.API),
		Secrets:      secrets,
		Variables:    vars,
		Backup:       backup,
		Icon:         l.Icon,
		Services:     services,
		AppsPinned:   l.AppsPinned,
		Discovery:    discovery,
		Announce:     announce,
		AddedFolders: addedFolders,

		Present:           true,
		HasSecretsBind:    l.Version >= 4,
		SecretsInEnv:      l.Version < 7,
		Buildable:         l.Version >= MinBuildVersion,
		HasNixpkgs:        l.Version >= 7,
		HasHostModule:     l.Version >= 8,
		ResolvesAddresses: l.Version >= 8,
		HasHostBuiltins:   l.Version >= 8,

		legacyVersion: l.Version,
	}
}

// encodeLegacyManifest encodes m in the version 1 to 15 JSON shape so stored
// manifests keep the exact shape of their version.
func encodeLegacyManifest(m Manifest) (string, error) {
	routes := make([]legacyRoute, len(m.Routes))
	for i, r := range m.Routes {
		routes[i] = legacyRoute{Host: r.Host, Port: r.Port, MaxBody: r.MaxBody}
	}
	stor := make([]legacyStorage, len(m.Storage))
	for i, s := range m.Storage {
		stor[i] = legacyStorage{HostPath: s.HostPath, Mount: s.Mount, ReadOnly: s.ReadOnly}
	}
	egress := make([]legacyEgress, len(m.Egress))
	for i, e := range m.Egress {
		egress[i] = legacyEgress{To: e.To, Port: e.Port, Proto: e.Proto}
	}
	ports := make([]legacyPort, len(m.Ports))
	for i, p := range m.Ports {
		from := slices.Clone(p.From)
		if from == nil {
			from = []string{}
		}
		ports[i] = legacyPort{Port: p.Port, To: p.To, Proto: p.Proto, From: from}
	}
	healthUnits := slices.Clone(m.Health.Units)
	if healthUnits == nil {
		healthUnits = []string{}
	}
	var httpProbe *legacyHTTPProbe
	if m.Health.HTTP != nil {
		httpProbe = &legacyHTTPProbe{Port: m.Health.HTTP.Port, Path: m.Health.HTTP.Path}
	}
	var api []string
	if len(m.API) > 0 {
		api = slices.Clone(m.API)
	}
	var secrets []legacySecret
	if len(m.Secrets) > 0 {
		secrets = make([]legacySecret, len(m.Secrets))
		for i, s := range m.Secrets {
			secrets[i] = legacySecret{Name: s.Name, Description: s.Description}
		}
	}
	var vars []legacyVariable
	if len(m.Variables) > 0 {
		vars = make([]legacyVariable, len(m.Variables))
		for i, v := range m.Variables {
			var def *string
			if v.Default != nil {
				d := *v.Default
				def = &d
			}
			vars[i] = legacyVariable{
				Name:        v.Name,
				Kind:        v.Kind,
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
	var backup *legacyBackup
	if m.Backup != nil && (m.Backup.Prepare != "" || len(m.Backup.Folders) > 0) {
		var folders []legacyBackupDir
		if len(m.Backup.Folders) > 0 {
			folders = make([]legacyBackupDir, len(m.Backup.Folders))
			for i, f := range m.Backup.Folders {
				var ex []legacyBackupIgnore
				if len(f.Exclude) > 0 {
					ex = make([]legacyBackupIgnore, len(f.Exclude))
					for j, x := range f.Exclude {
						ex[j] = legacyBackupIgnore{Pattern: x.Pattern, Reason: x.Reason}
					}
				}
				folders[i] = legacyBackupDir{Label: f.Label, Path: f.Path, Variable: f.Variable, Exclude: ex}
			}
		}
		backup = &legacyBackup{Prepare: m.Backup.Prepare, Folders: folders}
	}
	var services []legacyServiceMeta
	if len(m.Services) > 0 {
		services = make([]legacyServiceMeta, len(m.Services))
		for i, s := range m.Services {
			var units, needs []string
			if len(s.Units) > 0 {
				units = slices.Clone(s.Units)
			}
			if len(s.Needs) > 0 {
				needs = slices.Clone(s.Needs)
			}
			services[i] = legacyServiceMeta{
				Unit:     s.Unit,
				Icon:     s.Icon,
				Package:  s.Package,
				Label:    s.Label,
				Units:    units,
				Needs:    needs,
				Required: s.Required,
			}
		}
	}
	var discovery []legacyDiscovery
	if len(m.Discovery) > 0 {
		discovery = make([]legacyDiscovery, len(m.Discovery))
		for i, d := range m.Discovery {
			discovery[i] = legacyDiscovery{Port: d.Port, Protocol: d.Protocol}
		}
	}
	var announce []legacyAnnounce
	if len(m.Announce) > 0 {
		announce = make([]legacyAnnounce, len(m.Announce))
		for i, a := range m.Announce {
			announce[i] = legacyAnnounce{Name: a.Name, Type: a.Type, Port: a.Port, TXT: slices.Clone(a.TXT)}
		}
	}
	var addedFolders *legacyAddedFoldersHint
	if m.AddedFolders != nil {
		addedFolders = &legacyAddedFoldersHint{
			Under:       m.AddedFolders.Under,
			Label:       m.AddedFolders.Label,
			Description: m.AddedFolders.Description,
			ReadOnly:    m.AddedFolders.ReadOnly,
		}
	}
	l := legacyManifest{
		Version:      m.legacyVersion,
		Name:         m.Name,
		Nixpkgs:      m.Nixpkgs,
		Routes:       routes,
		Storage:      stor,
		GPU:          m.GPU,
		Egress:       egress,
		Ports:        ports,
		Containers:   m.Containers,
		Health:       legacyHealth{Units: healthUnits, HTTP: httpProbe},
		API:          api,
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
	b, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// validate checks every field of a version 1 to 15 manifest. The first
// problem is returned, prefixed with the field it is in.
func (l legacyManifest) validate(m Manifest) error {
	if l.Version < 1 || l.Version > legacyManifestMaxVersion {
		return fmt.Errorf("version: %d is not supported (this daemon reads version %q and legacy versions 1 to %d)", l.Version, ManifestVersion, legacyManifestMaxVersion)
	}
	if l.Version < 2 && (len(l.Ports) > 0 || l.Containers) {
		return errors.New("version: ports and containers need version 2")
	}
	if l.Version < 3 && len(l.API) > 0 {
		return errors.New("version: api needs version 3")
	}
	for i, a := range l.API {
		if a != APIRead && a != APIControl {
			return fmt.Errorf("api[%d]: %q must be %q or %q", i, a, APIRead, APIControl)
		}
		if slices.Contains(l.API[:i], a) {
			return fmt.Errorf("api[%d]: %q is listed twice", i, a)
		}
	}
	if l.Version < 4 && len(l.Secrets) > 0 {
		return errors.New("version: secrets need version 4")
	}
	for i, sec := range l.Secrets {
		if !ValidVariableName(sec.Name) {
			return fmt.Errorf("secrets[%d].name: %q must be 1-64 characters of A-Z, 0-9 and '_', starting with a letter", i, sec.Name)
		}
		if slices.ContainsFunc(l.Secrets[:i], func(o legacySecret) bool { return o.Name == sec.Name }) {
			return fmt.Errorf("secrets[%d].name: %q is listed twice", i, sec.Name)
		}
		if len(sec.Description) > maxSecretDescription {
			return fmt.Errorf("secrets[%d].description: longer than %d bytes", i, maxSecretDescription)
		}
	}
	if err := l.validateVariables(); err != nil {
		return err
	}
	if err := l.validateBackup(m); err != nil {
		return err
	}
	if err := l.validateNixpkgs(); err != nil {
		return err
	}
	if err := l.validateIcons(m); err != nil {
		return err
	}
	if err := l.validateAddedFolders(m); err != nil {
		return err
	}
	if !ValidName(l.Name) {
		return fmt.Errorf("name: %q must be 1-32 characters of a-z, 0-9 and '-', starting with a letter", l.Name)
	}
	seenHost := map[string]bool{}
	for i, r := range l.Routes {
		f := fmt.Sprintf("routes[%d]", i)
		label := l.Version >= 8 && IsLabel(r.Host)
		if !label && (!hostRE.MatchString(r.Host) || len(r.Host) > 253) {
			if l.Version >= 8 {
				return fmt.Errorf("%s.host: %q is not a lower-case label such as \"photos\" or a hostname", f, r.Host)
			}
			return fmt.Errorf("%s.host: %q is not a lower-case hostname", f, r.Host)
		}
		if seenHost[r.Host] {
			return fmt.Errorf("%s.host: %q is listed twice", f, r.Host)
		}
		seenHost[r.Host] = true
		if err := validPort(r.Port); err != nil {
			return fmt.Errorf("%s.port: %w", f, err)
		}
		if r.MaxBody != "" && !maxBodyRE.MatchString(r.MaxBody) {
			return fmt.Errorf("%s.max_body: %q must look like 500MB or 50GB", f, r.MaxBody)
		}
	}
	seenMount := map[string]bool{}
	for i, s := range l.Storage {
		f := fmt.Sprintf("storage[%d]", i)
		if err := validHostPath(s.HostPath); err != nil {
			return fmt.Errorf("%s.host_path: %w", f, err)
		}
		if err := validMount(s.Mount); err != nil {
			return fmt.Errorf("%s.mount: %w", f, err)
		}
		if seenMount[s.Mount] {
			return fmt.Errorf("%s.mount: %q is used twice", f, s.Mount)
		}
		seenMount[s.Mount] = true
	}
	for i, e := range l.Egress {
		f := fmt.Sprintf("egress[%d]", i)
		if n, ok := varRef(e.To); ok && l.Version >= 8 {
			if err := m.addressVar(n); err != nil {
				return fmt.Errorf("%s.to: %w", f, err)
			}
		} else if e.To != EgressHost {
			p, err := netip.ParsePrefix(e.To)
			if err != nil {
				return fmt.Errorf("%s.to: %q must be \"host\" or a CIDR such as 10.0.0.5/32", f, e.To)
			}
			if p.Bits() == 0 {
				return fmt.Errorf("%s.to: %q covers every address", f, e.To)
			}
		}
		if err := validPort(e.Port); err != nil {
			return fmt.Errorf("%s.port: %w", f, err)
		}
		if e.Proto != "tcp" && e.Proto != "udp" {
			return fmt.Errorf("%s.proto: %q must be tcp or udp", f, e.Proto)
		}
	}
	type portKey struct {
		port  int
		proto string
	}
	seenPort := map[portKey]bool{}
	for i, p := range l.Ports {
		f := fmt.Sprintf("ports[%d]", i)
		if err := validPort(p.Port); err != nil {
			return fmt.Errorf("%s.port: %w", f, err)
		}
		if portDenied[p.Port] {
			return fmt.Errorf("%s.port: %d belongs to the host", f, p.Port)
		}
		if err := validPort(p.To); err != nil {
			return fmt.Errorf("%s.to: %w", f, err)
		}
		if p.Proto != "tcp" && p.Proto != "udp" {
			return fmt.Errorf("%s.proto: %q must be tcp or udp", f, p.Proto)
		}
		k := portKey{p.Port, p.Proto}
		if seenPort[k] {
			return fmt.Errorf("%s: %d/%s is listed twice", f, p.Port, p.Proto)
		}
		seenPort[k] = true
		if len(p.From) == 0 {
			return fmt.Errorf("%s.from: name the clients, such as 192.168.1.0/24", f)
		}
		for j, c := range p.From {
			if l.Version >= 8 && c == FromLAN {
				continue
			}
			if n, ok := varRef(c); ok && l.Version >= 8 {
				if err := m.addressVar(n); err != nil {
					return fmt.Errorf("%s.from[%d]: %w", f, j, err)
				}
				continue
			}
			if slices.Contains(p.From[:j], c) {
				return fmt.Errorf("%s.from[%d]: %q is listed twice", f, j, c)
			}
			pr, err := netip.ParsePrefix(c)
			if err != nil || !pr.Addr().Is4() {
				return fmt.Errorf("%s.from[%d]: %q must be an IPv4 CIDR such as 192.168.1.0/24", f, j, c)
			}
			if pr.Bits() == 0 {
				return fmt.Errorf("%s.from[%d]: %q covers every address", f, j, c)
			}
		}
	}
	if l.Version < 11 && len(l.Discovery) > 0 {
		return errors.New("version: discovery needs version 11")
	}
	for i, d := range l.Discovery {
		if d.Protocol != "" {
			f := fmt.Sprintf("discovery[%d]", i)
			switch {
			case l.Version < 12:
				return fmt.Errorf("version: %s.protocol needs version 12", f)
			case d.Port != 0:
				return fmt.Errorf("%s: give a port or a protocol, not both", f)
			}
			if _, ok := mcast.Protocols[d.Protocol]; !ok {
				return fmt.Errorf("%s.protocol: %q is not one of %s", f, d.Protocol, strings.Join(mcast.ProtocolNames(), ", "))
			}
			if slices.Contains(l.Discovery[:i], d) {
				return fmt.Errorf("%s.protocol: %s is listed twice", f, d.Protocol)
			}
			continue
		}
		f := fmt.Sprintf("discovery[%d].port", i)
		if err := validPort(d.Port); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		if discoveryDenied[d.Port] {
			return fmt.Errorf("%s: %d belongs to the host", f, d.Port)
		}
		if slices.Contains(l.Discovery[:i], d) {
			return fmt.Errorf("%s: %d is listed twice", f, d.Port)
		}
	}
	if err := l.validAnnounce(m); err != nil {
		return err
	}
	for i, u := range l.Health.Units {
		if !unitRE.MatchString(u) {
			return fmt.Errorf("health.units[%d]: %q is not a .service unit name", i, u)
		}
	}
	if err := hostUnitsClash(l.Name, m); err != nil {
		return err
	}
	if err := l.validateServiceGraph(); err != nil {
		return err
	}
	if h := l.Health.HTTP; h != nil {
		if err := validPort(h.Port); err != nil {
			return fmt.Errorf("health.http.port: %w", err)
		}
		if !strings.HasPrefix(h.Path, "/") || strings.ContainsAny(h.Path, " \t\r\n") {
			return fmt.Errorf("health.http.path: %q must start with / and contain no whitespace", h.Path)
		}
	}
	return nil
}

// validateVariables checks variables, and that version 5 declares secrets
// and host binds only as variables.
func (l legacyManifest) validateVariables() error {
	if l.Version < 5 && len(l.Variables) > 0 {
		return errors.New("version: variables need version 5")
	}
	if l.Version >= 5 && len(l.Secrets) > 0 {
		return errors.New("secrets: version 5 declares a secret as a variable of kind \"secret\"")
	}
	if l.Version >= 5 && len(l.Storage) > 0 {
		return errors.New("storage: version 5 declares a host directory as a variable of kind \"path\"")
	}
	for i, v := range l.Variables {
		f := fmt.Sprintf("variables[%d]", i)
		if !ValidVariableName(v.Name) {
			return fmt.Errorf("%s.name: %q must be 1-64 characters of A-Z, 0-9 and '_', starting with a letter", f, v.Name)
		}
		if slices.ContainsFunc(l.Variables[:i], func(o legacyVariable) bool { return o.Name == v.Name }) {
			return fmt.Errorf("%s.name: %q is listed twice", f, v.Name)
		}
		if len(v.Description) > maxSecretDescription {
			return fmt.Errorf("%s.description: longer than %d bytes", f, maxSecretDescription)
		}
		switch v.Kind {
		case VarEnv, VarSecret, VarPath:
		case VarAddress:
			if l.Version < 8 {
				return fmt.Errorf("version: %s.kind %q needs version 8", f, v.Kind)
			}
			if v.Default != nil {
				return fmt.Errorf("%s.default: an address is the operator's; it has no default", f)
			}
		default:
			return fmt.Errorf("%s.kind: %q must be %q, %q, %q or %q", f, v.Kind, VarEnv, VarSecret, VarPath, VarAddress)
		}
		if l.Version >= 8 && IsBuiltin(v.Name) {
			return fmt.Errorf("%s.name: %s is filled in by the host", f, v.Name)
		}
		if v.Owner != "" || v.Group != "" {
			switch {
			case l.Version < 8:
				return fmt.Errorf("version: %s.owner and group need version 8", f)
			case v.Kind != VarPath:
				return fmt.Errorf("%s: owner and group are only for a path", f)
			case v.Owner != "" && !accountRE.MatchString(v.Owner):
				return fmt.Errorf("%s.owner: %q is not a user name", f, v.Owner)
			case v.Group != "" && !accountRE.MatchString(v.Group):
				return fmt.Errorf("%s.group: %q is not a group name", f, v.Group)
			case v.Owner == "root" || v.Group == "root":
				return fmt.Errorf("%s: root cannot take a host directory's ids", f)
			}
		}
		if v.Single {
			switch {
			case l.Version < 10:
				return fmt.Errorf("version: %s.single needs version 10", f)
			case v.Kind != VarAddress:
				return fmt.Errorf("%s: single is only for an address", f)
			}
		}
		if v.Kind != VarPath && (v.Mount != "" || v.ReadOnly) {
			return fmt.Errorf("%s: mount and read_only are only for a path", f)
		}
		if err := l.validateEnvShape(f, v); err != nil {
			return err
		}
		if d := v.Default; d != nil {
			switch {
			case v.Kind == VarSecret:
				return fmt.Errorf("%s.default: a secret has no default", f)
			case *d == "":
				return fmt.Errorf("%s.default: empty; leave it out for no default", f)
			case len(*d) > maxVarValue:
				return fmt.Errorf("%s.default: longer than %d bytes", f, maxVarValue)
			case v.Kind == VarPath:
				if err := validHostPath(*d); err != nil {
					return fmt.Errorf("%s.default: %w", f, err)
				}
			}
		}
		if v.Kind == VarPath {
			if v.Mount == "" {
				return fmt.Errorf("%s.mount: a path needs the mount point inside the stack", f)
			}
			if err := validMount(v.Mount); err != nil {
				return fmt.Errorf("%s.mount: %w", f, err)
			}
			if slices.ContainsFunc(l.Variables[:i], func(o legacyVariable) bool { return o.Kind == VarPath && o.Mount == v.Mount }) {
				return fmt.Errorf("%s.mount: %q is used twice", f, v.Mount)
			}
		}
	}
	return nil
}

// validateEnvShape checks a variable's version 7 fields: an env variable has
// no default (the stack's flake holds it) and may have a type and allowed
// values.
func (l legacyManifest) validateEnvShape(f string, v legacyVariable) error {
	if l.Version < 7 {
		if v.Type != "" || len(v.Enum) > 0 {
			return fmt.Errorf("version: %s.type and enum need version 7", f)
		}
		return nil
	}
	if v.Kind != VarEnv && (v.Type != "" || len(v.Enum) > 0) {
		return fmt.Errorf("%s: type and enum are only for an env variable", f)
	}
	if v.Kind == VarEnv && v.Default != nil {
		return fmt.Errorf("%s.default: from version 7 an env variable's default is the value the stack's flake sets", f)
	}
	switch v.Type {
	case "", TypeString, TypeNumber, TypeBoolean:
	default:
		return fmt.Errorf("%s.type: %q must be %q, %q or %q", f, v.Type, TypeString, TypeNumber, TypeBoolean)
	}
	if len(v.Enum) > maxEnum {
		return fmt.Errorf("%s.enum: more than %d values", f, maxEnum)
	}
	for i, e := range v.Enum {
		if e == "" || len(e) > maxVarValue {
			return fmt.Errorf("%s.enum[%d]: must be 1-%d bytes", f, i, maxVarValue)
		}
		if slices.Contains(v.Enum[:i], e) {
			return fmt.Errorf("%s.enum[%d]: %q is listed twice", f, i, e)
		}
	}
	return nil
}

// validateNixpkgs checks the version 7 nixpkgs field.
func (l legacyManifest) validateNixpkgs() error {
	if l.Version < 7 {
		if l.Nixpkgs != "" {
			return errors.New("version: nixpkgs needs version 7")
		}
		return nil
	}
	if !ValidNixpkgs(l.Nixpkgs) {
		return fmt.Errorf("nixpkgs: %q must be nixos-unstable, nixos-YY.MM or a 40-character NixOS/nixpkgs commit", l.Nixpkgs)
	}
	return nil
}

// validateBackup checks the backup section.
func (l legacyManifest) validateBackup(m Manifest) error {
	b := l.Backup
	if b == nil {
		return nil
	}
	if l.Version < 6 {
		return errors.New("version: backup needs version 6")
	}
	if b.Prepare != "" && !unitRE.MatchString(b.Prepare) {
		return fmt.Errorf("backup.prepare: %q is not a .service unit name", b.Prepare)
	}
	for i, d := range b.Folders {
		f := fmt.Sprintf("backup.folders[%d]", i)
		if strings.TrimSpace(d.Label) == "" {
			return fmt.Errorf("%s.label: a folder needs a label", f)
		}
		if len(d.Label) > maxBackupLabel || strings.ContainsAny(d.Label, "\n\x00") {
			return fmt.Errorf("%s.label: must be one line of at most %d bytes", f, maxBackupLabel)
		}
		switch {
		case d.Path != "" && d.Variable != "":
			return fmt.Errorf("%s: give path or variable, not both", f)
		case d.Path == "" && d.Variable == "":
			return fmt.Errorf("%s: needs a path inside the stack or the variable of a host path", f)
		case d.Path != "":
			if err := cleanAbs(d.Path); err != nil {
				return fmt.Errorf("%s.path: %w", f, err)
			}
			if d.Path == "/" {
				return fmt.Errorf("%s.path: \"/\" is the whole stack; name the directory that holds the data", f)
			}
		default:
			if v, ok := m.Variable(d.Variable); !ok || v.Kind != VarPath {
				return fmt.Errorf("%s.variable: %q is not a path variable this manifest declares", f, d.Variable)
			}
		}
		if slices.ContainsFunc(b.Folders[:i], func(o legacyBackupDir) bool { return o.key() == d.key() }) {
			return fmt.Errorf("%s: %q is listed twice", f, d.key())
		}
		for j, x := range d.Exclude {
			xf := fmt.Sprintf("%s.exclude[%d]", f, j)
			if err := ValidBackupPattern(x.Pattern); err != nil {
				return fmt.Errorf("%s.pattern: %w", xf, err)
			}
			if strings.TrimSpace(x.Reason) == "" {
				return fmt.Errorf("%s.reason: say why %q is left out", xf, x.Pattern)
			}
			if len(x.Reason) > maxBackupLabel || strings.ContainsAny(x.Reason, "\n\x00") {
				return fmt.Errorf("%s.reason: must be one line of at most %d bytes", xf, maxBackupLabel)
			}
		}
	}
	return nil
}

// validateAddedFolders checks the version 9 added folders hint: a mount
// directory no declared mount claims, and a one-line label.
func (l legacyManifest) validateAddedFolders(m Manifest) error {
	h := l.AddedFolders
	if h == nil {
		return nil
	}
	if l.Version < 9 {
		return errors.New("version: added_folders needs version 9")
	}
	if err := validMount(h.Under); err != nil {
		return fmt.Errorf("added_folders.under: %w", err)
	}
	if by := shadowedBy(m, h.Under); by != "" {
		return fmt.Errorf("added_folders.under: %q clashes with %s", h.Under, by)
	}
	if strings.TrimSpace(h.Label) == "" {
		return errors.New("added_folders.label: needs a label, such as \"Shares\"")
	}
	if len(h.Label) > maxAddedLabel || strings.ContainsAny(h.Label, "\n\x00") {
		return fmt.Errorf("added_folders.label: must be one line of at most %d bytes", maxAddedLabel)
	}
	if len(h.Description) > maxSecretDescription {
		return fmt.Errorf("added_folders.description: longer than %d bytes", maxSecretDescription)
	}
	return nil
}

// validateIcons checks apps_pinned, icon and per-service fields of services[].
func (l legacyManifest) validateIcons(m Manifest) error {
	if l.AppsPinned {
		if l.Version < 13 {
			return errors.New("version: apps_pinned needs version 13")
		}
		if len(m.appPackages()) > 0 {
			return errors.New("apps_pinned: the stack names a service's package, which comes from nixpkgs; give one or the other")
		}
	}
	if l.Version < 9 {
		if l.Icon != "" || len(l.Services) > 0 {
			return errors.New("version: icon and services need version 9")
		}
		return nil
	}
	if l.Icon != "" {
		if err := validIcon(l.Icon); err != nil {
			return fmt.Errorf("icon: %w", err)
		}
	}
	for i, s := range l.Services {
		f := fmt.Sprintf("services[%d]", i)
		if !unitRE.MatchString(s.Unit) {
			return fmt.Errorf("%s.unit: %q is not a .service unit name", f, s.Unit)
		}
		if slices.ContainsFunc(l.Services[:i], func(o legacyServiceMeta) bool { return o.Unit == s.Unit }) {
			return fmt.Errorf("%s.unit: %q is listed twice", f, s.Unit)
		}
		if s.Icon == "" {
			if l.Version < 14 {
				return fmt.Errorf("%s.icon: a service needs an icon", f)
			}
		} else if err := validIcon(s.Icon); err != nil {
			return fmt.Errorf("%s.icon: %w", f, err)
		}
		if s.Package != "" {
			if l.Version < 13 {
				return fmt.Errorf("version: %s.package needs version 13", f)
			}
			if !packageRE.MatchString(s.Package) {
				return fmt.Errorf("%s.package: %q is not a nixpkgs attribute, such as mealie or python3Packages.example", f, s.Package)
			}
		}
		if s.Label != "" {
			if l.Version < 14 {
				return fmt.Errorf("version: %s.label needs version 14", f)
			}
			if strings.TrimSpace(s.Label) == "" {
				return fmt.Errorf("%s.label: label cannot be blank", f)
			}
			if len(s.Label) > maxServiceLabel || !plainText(s.Label) {
				return fmt.Errorf("%s.label: must be one line of at most %d bytes without control characters", f, maxServiceLabel)
			}
		}
		if len(s.Units) > 0 {
			if l.Version < 14 {
				return fmt.Errorf("version: %s.units needs version 14", f)
			}
			for j, u := range s.Units {
				if !serviceUnitRE.MatchString(u) {
					return fmt.Errorf("%s.units[%d]: %q is not a .service, .timer, .path or .socket unit name", f, j, u)
				}
				if u == s.Unit {
					return fmt.Errorf("%s.units[%d]: %q is the service's own unit", f, j, u)
				}
				if slices.Contains(s.Units[:j], u) {
					return fmt.Errorf("%s.units[%d]: %q is listed twice", f, j, u)
				}
			}
		}
		if len(s.Needs) > 0 {
			if l.Version < 14 {
				return fmt.Errorf("version: %s.needs needs version 14", f)
			}
			for j, n := range s.Needs {
				if !unitRE.MatchString(n) {
					return fmt.Errorf("%s.needs[%d]: %q is not a .service unit name", f, j, n)
				}
				if n == s.Unit {
					return fmt.Errorf("%s.needs[%d]: a service cannot need itself", f, j)
				}
				if slices.Contains(s.Needs[:j], n) {
					return fmt.Errorf("%s.needs[%d]: %q is listed twice", f, j, n)
				}
			}
		}
		if s.Required && l.Version < 14 {
			return fmt.Errorf("version: %s.required needs version 14", f)
		}
	}
	return nil
}

// validateServiceGraph checks the version 14 relationships across services[]
// and health.units: every declared service's main unit is in health.units,
// no unit belongs to two services, needs name services of the manifest, a
// required service only needs required services, and needs have no cycles.
func (l legacyManifest) validateServiceGraph() error {
	if l.Version < 14 || len(l.Services) == 0 {
		return nil
	}
	healthSet := make(map[string]bool, len(l.Health.Units))
	for _, u := range l.Health.Units {
		healthSet[u] = true
	}
	owner := make(map[string]string, len(l.Services))
	for i, s := range l.Services {
		if !healthSet[s.Unit] {
			return fmt.Errorf("services[%d].unit: %q is not in health.units", i, s.Unit)
		}
		owner[s.Unit] = s.Unit
	}
	for i, s := range l.Services {
		for j, u := range s.Units {
			if prev, ok := owner[u]; ok {
				return fmt.Errorf("services[%d].units[%d]: %q already belongs to service %q", i, j, u, prev)
			}
			owner[u] = s.Unit
		}
	}
	serviceSet := make(map[string]bool, len(l.Health.Units))
	requiredSet := map[string]bool{}
	needsOf := make(map[string][]string, len(l.Services))
	for _, s := range l.Services {
		serviceSet[s.Unit] = true
		if s.Required {
			requiredSet[s.Unit] = true
		}
		if len(s.Needs) > 0 {
			needsOf[s.Unit] = s.Needs
		}
	}
	for _, u := range l.Health.Units {
		if _, claimed := owner[u]; !claimed {
			serviceSet[u] = true
		}
	}
	for i, s := range l.Services {
		for j, n := range s.Needs {
			if !serviceSet[n] {
				if own, ok := owner[n]; ok {
					return fmt.Errorf("services[%d].needs[%d]: %q belongs to service %q; name %q instead", i, j, n, own, own)
				}
				return fmt.Errorf("services[%d].needs[%d]: %q is not a service of this manifest", i, j, n)
			}
			if s.Required && !requiredSet[n] {
				return fmt.Errorf("services[%d].needs[%d]: required service %q needs %q, which must also be required", i, j, s.Unit, n)
			}
		}
	}
	// Cycle check on needs (0 = unvisited, 1 = visiting, 2 = done).
	state := make(map[string]int, len(l.Services))
	var path []string
	var visit func(u string) error
	visit = func(u string) error {
		state[u] = 1
		path = append(path, u)
		for _, n := range needsOf[u] {
			if state[n] == 1 {
				start := slices.Index(path, n)
				cycle := append(slices.Clone(path[start:]), n)
				return fmt.Errorf("services: needs cycle: %s", strings.Join(cycle, " -> "))
			}
			if state[n] == 0 {
				if err := visit(n); err != nil {
					return err
				}
			}
		}
		path = path[:len(path)-1]
		state[u] = 2
		return nil
	}
	for _, s := range l.Services {
		if state[s.Unit] == 0 {
			if err := visit(s.Unit); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l legacyManifest) validAnnounce(m Manifest) error {
	if len(l.Announce) > 0 && l.Version < 14 {
		return fmt.Errorf("version: announce needs version 14")
	}
	for i, a := range l.Announce {
		f := fmt.Sprintf("announce[%d]", i)
		if !announceTypeRE.MatchString(a.Type) {
			return fmt.Errorf("%s.type: %q must be _name._tcp or _name._udp, such as _smb._tcp", f, a.Type)
		}
		if v, ok := a.nameVar(); ok {
			d, declared := m.Variable(v)
			switch {
			case l.Version < 15:
				return fmt.Errorf("version: %s.name as a variable needs version 15", f)
			case !declared || d.Kind != VarEnv || (d.Type != "" && d.Type != TypeString):
				return fmt.Errorf("%s.name: %s must be a declared env variable of type string", f, a.Name)
			}
		} else if a.Name != "" && (len(a.Name) > announceNameMax || !plainText(a.Name)) {
			return fmt.Errorf("%s.name: at most %d bytes of text without control characters", f, announceNameMax)
		}
		if announceMeta[a.Type] {
			if a.Port != 0 {
				return fmt.Errorf("%s.port: %s describes another service and takes no port", f, a.Type)
			}
		} else {
			if err := validPort(a.Port); err != nil {
				return fmt.Errorf("%s.port: %w", f, err)
			}
			if !slices.ContainsFunc(l.Ports, func(p legacyPort) bool {
				return p.Port == a.Port && p.Proto == a.proto() && slices.Contains(p.From, FromLAN)
			}) {
				return fmt.Errorf("%s.port: announcing port %d needs a ports grant from lan on host port %d/%s", f, a.Port, a.Port, a.proto())
			}
		}
		keys, total := map[string]bool{}, 0
		for j, t := range a.TXT {
			g := fmt.Sprintf("%s.txt[%d]", f, j)
			key, _, _ := strings.Cut(t, "=")
			switch {
			case key == "":
				return fmt.Errorf("%s: %q needs a key before any =", g, t)
			case len(t) > announceTXTMax:
				return fmt.Errorf("%s: at most %d bytes", g, announceTXTMax)
			case strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r > 0x7e }):
				return fmt.Errorf("%s: the key %q must be printable ASCII", g, key)
			case !plainText(t):
				return fmt.Errorf("%s: no control characters", g)
			case keys[strings.ToLower(key)]:
				return fmt.Errorf("%s: the key %q is given twice", g, key)
			}
			keys[strings.ToLower(key)] = true
			total += len(t) + 1
		}
		if total > announceTXTTotal {
			return fmt.Errorf("%s.txt: at most %d bytes in all", f, announceTXTTotal)
		}
		for _, b := range l.Announce[:i] {
			if b.Name == a.Name && b.Type == a.Type {
				return fmt.Errorf("%s: %s as %s is listed twice", f, a.instance("the stack's name"), a.Type)
			}
		}
	}
	return nil
}

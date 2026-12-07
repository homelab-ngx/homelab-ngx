package stacks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"homelab-ngx.com/core/internal/mcast"
)

// maxGrantReason bounds a grant entry's optional author reason.
const maxGrantReason = 300

// v1Manifest is the JSON wire shape of manifest version 1.x.
type v1Manifest struct {
	Schema       string              `json:"$schema,omitempty"`
	Version      string              `json:"version"`
	Name         string              `json:"name"`
	Nixpkgs      string              `json:"nixpkgs"`
	Icon         string              `json:"icon,omitempty"`
	AppsPinned   bool                `json:"apps_pinned,omitempty"`
	Services     []v1ServiceMeta     `json:"services,omitempty"`
	Grants       *v1Grants           `json:"grants,omitempty"`
	Variables    []v1Variable        `json:"variables,omitempty"`
	AddedFolders *v1AddedFoldersHint `json:"added_folders,omitempty"`
	Backup       *v1Backup           `json:"backup,omitempty"`
	Health       *v1Health           `json:"health,omitempty"`
}

type v1Grants struct {
	Routes     []v1Route     `json:"routes,omitempty"`
	Ports      []v1Port      `json:"ports,omitempty"`
	Egress     []v1Egress    `json:"egress,omitempty"`
	Discovery  []v1Discovery `json:"discovery,omitempty"`
	Announce   []v1Announce  `json:"announce,omitempty"`
	GPU        bool          `json:"gpu,omitempty"`
	Containers bool          `json:"containers,omitempty"`
	API        []string      `json:"api,omitempty"`
}

type v1ServiceMeta struct {
	Unit     string   `json:"unit"`
	Icon     string   `json:"icon,omitempty"`
	Package  string   `json:"package,omitempty"`
	Label    string   `json:"label,omitempty"`
	With     []string `json:"with,omitempty"`
	Needs    []string `json:"needs,omitempty"`
	Required bool     `json:"required,omitempty"`
}

type v1Route struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	MaxBody string `json:"max_body,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

type v1Port struct {
	Port      int      `json:"port"`
	StackPort int      `json:"stack_port,omitempty"`
	Proto     string   `json:"proto,omitempty"`
	From      []string `json:"from"`
	Reason    string   `json:"reason,omitempty"`
}

type v1Egress struct {
	To     string `json:"to"`
	Port   int    `json:"port"`
	Proto  string `json:"proto,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type v1Discovery struct {
	Port     int    `json:"port,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

type v1Announce struct {
	Name   string   `json:"name,omitempty"`
	Type   string   `json:"type"`
	Port   int      `json:"port,omitempty"`
	TXT    []string `json:"txt,omitempty"`
	Reason string   `json:"reason,omitempty"`
}

func (a v1Announce) nameVar() (string, bool) { return strings.CutPrefix(a.Name, "$") }

func (a v1Announce) instance(stack string) string {
	if a.Name != "" {
		return a.Name
	}
	return stack
}

func (a v1Announce) proto() string { return a.Type[strings.LastIndexByte(a.Type, '_')+1:] }

type v1Variable struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Description string   `json:"description,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Default     *string  `json:"default,omitempty"`
	Mount       string   `json:"mount,omitempty"`
	ReadOnly    bool     `json:"read_only,omitempty"`
	Type        string   `json:"type,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	Group       string   `json:"group,omitempty"`
	Single      bool     `json:"single,omitempty"`
}

type v1AddedFoldersHint struct {
	Under       string `json:"under"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	ReadOnly    bool   `json:"read_only,omitempty"`
}

type v1Backup struct {
	Prepare string        `json:"prepare,omitempty"`
	Folders []v1BackupDir `json:"folders,omitempty"`
}

type v1BackupDir struct {
	Label    string           `json:"label"`
	Path     string           `json:"path,omitempty"`
	Variable string           `json:"variable,omitempty"`
	Exclude  []v1BackupIgnore `json:"exclude,omitempty"`
}

func (d v1BackupDir) key() string {
	if d.Variable != "" {
		return d.Variable
	}
	return d.Path
}

type v1BackupIgnore struct {
	Pattern string `json:"pattern"`
	Reason  string `json:"reason"`
}

type v1Health struct {
	Units []string     `json:"units,omitempty"`
	HTTP  *v1HTTPProbe `json:"http,omitempty"`
}

type v1HTTPProbe struct {
	Port int    `json:"port"`
	Path string `json:"path"`
}

// defaultV1HealthUnits derives health.units when a version 1.x manifest omits
// them: each service's main unit followed by every .service entry in its with.
func defaultV1HealthUnits(services []v1ServiceMeta) []string {
	out := make([]string, 0, len(services))
	for _, s := range services {
		out = append(out, s.Unit)
		for _, u := range s.With {
			if strings.HasSuffix(u, ".service") {
				out = append(out, u)
			}
		}
	}
	return out
}

func defaultServiceHealthUnits(services []ServiceMeta) []string {
	out := make([]string, 0, len(services))
	for _, s := range services {
		out = append(out, s.Unit)
		for _, u := range s.Units {
			if strings.HasSuffix(u, ".service") {
				out = append(out, u)
			}
		}
	}
	return out
}

// parseV1Manifest decodes, normalizes and validates a version 1.x manifest
// and fills the daemon's Manifest model.
func parseV1Manifest(data []byte) (Manifest, error) {
	var v v1Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return Manifest{}, fmt.Errorf("decode: %w", err)
	}
	if dec.More() {
		return Manifest{}, errors.New("decode: trailing data after the manifest")
	}
	v.normalize()
	m := v.toManifest()
	if err := v.validate(m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func (v *v1Manifest) normalize() {
	if g := v.Grants; g != nil {
		if domain := PrivateDomain(); domain != "" {
			for i := range g.Routes {
				if IsLabel(g.Routes[i].Host) {
					g.Routes[i].Host += "." + domain
				}
			}
		}
		for i := range g.Ports {
			p := &g.Ports[i]
			if p.StackPort == 0 {
				p.StackPort = p.Port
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
		for i := range g.Egress {
			if g.Egress[i].Proto == "" {
				g.Egress[i].Proto = "tcp"
			}
			if p, err := netip.ParsePrefix(g.Egress[i].To); err == nil {
				g.Egress[i].To = p.Masked().String()
			}
		}
		if len(g.API) == 0 {
			g.API = nil
		}
		if len(g.Discovery) == 0 {
			g.Discovery = nil
		}
		if len(g.Announce) == 0 {
			g.Announce = nil
		}
	}
	if len(v.Variables) == 0 {
		v.Variables = nil
	}
	if len(v.Services) == 0 {
		v.Services = nil
	} else {
		for i := range v.Services {
			if len(v.Services[i].With) == 0 {
				v.Services[i].With = nil
			}
			if len(v.Services[i].Needs) == 0 {
				v.Services[i].Needs = nil
			}
		}
	}
	if b := v.Backup; b != nil {
		if b.Prepare == "" && len(b.Folders) == 0 {
			v.Backup = nil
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
}

func (v v1Manifest) toManifest() Manifest {
	routes := []Route{}
	egress := []Egress{}
	ports := []Port{}
	var gpu, containers bool
	var api []string
	var discovery []Discovery
	var announce []Announce

	if g := v.Grants; g != nil {
		routes = make([]Route, len(g.Routes))
		for i, r := range g.Routes {
			routes[i] = Route{Host: r.Host, Port: r.Port, MaxBody: r.MaxBody, Reason: r.Reason}
		}
		egress = make([]Egress, len(g.Egress))
		for i, e := range g.Egress {
			egress[i] = Egress{To: e.To, Port: e.Port, Proto: e.Proto, Reason: e.Reason}
		}
		ports = make([]Port, len(g.Ports))
		for i, p := range g.Ports {
			from := slices.Clone(p.From)
			if from == nil {
				from = []string{}
			}
			ports[i] = Port{Port: p.Port, To: p.StackPort, Proto: p.Proto, From: from, Reason: p.Reason}
		}
		gpu = g.GPU
		containers = g.Containers
		if len(g.API) > 0 {
			api = slices.Clone(g.API)
		}
		if len(g.Discovery) > 0 {
			discovery = make([]Discovery, len(g.Discovery))
			for i, d := range g.Discovery {
				discovery[i] = Discovery{Port: d.Port, Protocol: d.Protocol, Reason: d.Reason}
			}
		}
		if len(g.Announce) > 0 {
			announce = make([]Announce, len(g.Announce))
			for i, a := range g.Announce {
				announce[i] = Announce{Name: a.Name, Type: a.Type, Port: a.Port, TXT: slices.Clone(a.TXT), Reason: a.Reason}
			}
		}
	}

	var vars []Variable
	if len(v.Variables) > 0 {
		vars = make([]Variable, len(v.Variables))
		for i, vr := range v.Variables {
			var def *string
			if vr.Default != nil {
				d := *vr.Default
				def = &d
			}
			vars[i] = Variable{
				Name:        vr.Name,
				Kind:        vr.Kind,
				Description: vr.Description,
				Required:    vr.Required,
				Default:     def,
				Mount:       vr.Mount,
				ReadOnly:    vr.ReadOnly,
				Type:        vr.Type,
				Enum:        slices.Clone(vr.Enum),
				Owner:       vr.Owner,
				Group:       vr.Group,
				Single:      vr.Single,
			}
		}
	}

	var backup *Backup
	if v.Backup != nil {
		var folders []BackupDir
		if len(v.Backup.Folders) > 0 {
			folders = make([]BackupDir, len(v.Backup.Folders))
			for i, f := range v.Backup.Folders {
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
		backup = &Backup{Prepare: v.Backup.Prepare, Folders: folders}
	}

	icon := v.Icon
	if icon == "" && slugRE.MatchString(v.Name) {
		icon = v.Name
	}

	var services []ServiceMeta
	if len(v.Services) > 0 {
		services = make([]ServiceMeta, len(v.Services))
		for i, s := range v.Services {
			sIcon := s.Icon
			if sIcon == "" {
				sIcon = guessedUnitIcon(s.Unit)
			}
			services[i] = ServiceMeta{
				Unit:     s.Unit,
				Icon:     sIcon,
				Package:  s.Package,
				Label:    s.Label,
				Units:    slices.Clone(s.With),
				Needs:    slices.Clone(s.Needs),
				Required: s.Required,
			}
		}
	}

	var addedFolders *AddedFoldersHint
	if v.AddedFolders != nil {
		addedFolders = &AddedFoldersHint{
			Under:       v.AddedFolders.Under,
			Label:       v.AddedFolders.Label,
			Description: v.AddedFolders.Description,
			ReadOnly:    v.AddedFolders.ReadOnly,
		}
	}

	var healthUnits []string
	var httpProbe *HTTPProbe
	if v.Health != nil {
		if len(v.Health.Units) > 0 {
			healthUnits = slices.Clone(v.Health.Units)
		}
		if v.Health.HTTP != nil {
			httpProbe = &HTTPProbe{Port: v.Health.HTTP.Port, Path: v.Health.HTTP.Path}
		}
	}
	if len(healthUnits) == 0 {
		healthUnits = defaultV1HealthUnits(v.Services)
	}

	return Manifest{
		Version:      v.Version,
		Name:         v.Name,
		Nixpkgs:      v.Nixpkgs,
		Routes:       routes,
		Storage:      []Storage{},
		GPU:          gpu,
		Egress:       egress,
		Ports:        ports,
		Containers:   containers,
		Health:       Health{Units: healthUnits, HTTP: httpProbe},
		API:          api,
		Variables:    vars,
		Backup:       backup,
		Icon:         icon,
		Services:     services,
		AppsPinned:   v.AppsPinned,
		Discovery:    discovery,
		Announce:     announce,
		AddedFolders: addedFolders,

		Present:           true,
		HasSecretsBind:    true,
		SecretsInEnv:      false,
		Buildable:         true,
		HasNixpkgs:        true,
		HasHostModule:     true,
		ResolvesAddresses: true,
		HasHostBuiltins:   true,
		GuessesIcons:      true,
	}
}

// encodeV1Manifest encodes m in the version 1.x JSON shape so stored
// manifests keep the shape of version 1.x.
func encodeV1Manifest(m Manifest) (string, error) {
	v := v1FromManifest(m, "")
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// v1FromManifest builds the version 1.x wire struct from the daemon's model.
// Guessed icons and default health.units are omitted so the encoded form stays
// minimal and round-trips identically through parseV1Manifest.
func v1FromManifest(m Manifest, schema string) v1Manifest {
	icon := m.Icon
	if icon == m.Name {
		icon = ""
	}
	var services []v1ServiceMeta
	if len(m.Services) > 0 {
		services = make([]v1ServiceMeta, len(m.Services))
		for i, s := range m.Services {
			sIcon := s.Icon
			if sIcon == guessedUnitIcon(s.Unit) {
				sIcon = ""
			}
			var with, needs []string
			if len(s.Units) > 0 {
				with = slices.Clone(s.Units)
			}
			if len(s.Needs) > 0 {
				needs = slices.Clone(s.Needs)
			}
			services[i] = v1ServiceMeta{
				Unit:     s.Unit,
				Icon:     sIcon,
				Package:  s.Package,
				Label:    s.Label,
				With:     with,
				Needs:    needs,
				Required: s.Required,
			}
		}
	}

	var grants *v1Grants
	if len(m.Routes) > 0 || len(m.Ports) > 0 || len(m.Egress) > 0 ||
		len(m.Discovery) > 0 || len(m.Announce) > 0 || m.GPU || m.Containers || len(m.API) > 0 {
		g := &v1Grants{
			GPU:        m.GPU,
			Containers: m.Containers,
		}
		if len(m.Routes) > 0 {
			g.Routes = make([]v1Route, len(m.Routes))
			for i, r := range m.Routes {
				g.Routes[i] = v1Route{Host: r.Host, Port: r.Port, MaxBody: r.MaxBody, Reason: r.Reason}
			}
		}
		if len(m.Ports) > 0 {
			g.Ports = make([]v1Port, len(m.Ports))
			for i, p := range m.Ports {
				sp := p.To
				if sp == p.Port {
					sp = 0
				}
				proto := p.Proto
				if proto == "tcp" {
					proto = ""
				}
				g.Ports[i] = v1Port{Port: p.Port, StackPort: sp, Proto: proto, From: slices.Clone(p.From), Reason: p.Reason}
			}
		}
		if len(m.Egress) > 0 {
			g.Egress = make([]v1Egress, len(m.Egress))
			for i, e := range m.Egress {
				proto := e.Proto
				if proto == "tcp" {
					proto = ""
				}
				g.Egress[i] = v1Egress{To: e.To, Port: e.Port, Proto: proto, Reason: e.Reason}
			}
		}
		if len(m.Discovery) > 0 {
			g.Discovery = make([]v1Discovery, len(m.Discovery))
			for i, d := range m.Discovery {
				g.Discovery[i] = v1Discovery{Port: d.Port, Protocol: d.Protocol, Reason: d.Reason}
			}
		}
		if len(m.Announce) > 0 {
			g.Announce = make([]v1Announce, len(m.Announce))
			for i, a := range m.Announce {
				g.Announce[i] = v1Announce{Name: a.Name, Type: a.Type, Port: a.Port, TXT: slices.Clone(a.TXT), Reason: a.Reason}
			}
		}
		if len(m.API) > 0 {
			g.API = slices.Clone(m.API)
		}
		grants = g
	}

	var vars []v1Variable
	if len(m.Variables) > 0 {
		vars = make([]v1Variable, len(m.Variables))
		for i, vr := range m.Variables {
			var def *string
			if vr.Default != nil {
				d := *vr.Default
				def = &d
			}
			vars[i] = v1Variable{
				Name:        vr.Name,
				Kind:        vr.Kind,
				Description: vr.Description,
				Required:    vr.Required,
				Default:     def,
				Mount:       vr.Mount,
				ReadOnly:    vr.ReadOnly,
				Type:        vr.Type,
				Enum:        slices.Clone(vr.Enum),
				Owner:       vr.Owner,
				Group:       vr.Group,
				Single:      vr.Single,
			}
		}
	}

	var addedFolders *v1AddedFoldersHint
	if m.AddedFolders != nil {
		addedFolders = &v1AddedFoldersHint{
			Under:       m.AddedFolders.Under,
			Label:       m.AddedFolders.Label,
			Description: m.AddedFolders.Description,
			ReadOnly:    m.AddedFolders.ReadOnly,
		}
	}

	var backup *v1Backup
	if m.Backup != nil && (m.Backup.Prepare != "" || len(m.Backup.Folders) > 0) {
		var folders []v1BackupDir
		if len(m.Backup.Folders) > 0 {
			folders = make([]v1BackupDir, len(m.Backup.Folders))
			for i, f := range m.Backup.Folders {
				var ex []v1BackupIgnore
				if len(f.Exclude) > 0 {
					ex = make([]v1BackupIgnore, len(f.Exclude))
					for j, x := range f.Exclude {
						ex[j] = v1BackupIgnore{Pattern: x.Pattern, Reason: x.Reason}
					}
				}
				folders[i] = v1BackupDir{Label: f.Label, Path: f.Path, Variable: f.Variable, Exclude: ex}
			}
		}
		backup = &v1Backup{Prepare: m.Backup.Prepare, Folders: folders}
	}

	var health *v1Health
	var healthUnits []string
	defUnits := defaultServiceHealthUnits(m.Services)
	if !slices.Equal(m.Health.Units, defUnits) {
		healthUnits = slices.Clone(m.Health.Units)
	}
	var httpProbe *v1HTTPProbe
	if m.Health.HTTP != nil {
		httpProbe = &v1HTTPProbe{Port: m.Health.HTTP.Port, Path: m.Health.HTTP.Path}
	}
	if len(healthUnits) > 0 || httpProbe != nil {
		health = &v1Health{Units: healthUnits, HTTP: httpProbe}
	}

	ver := ManifestVersion
	if maj, _, ok := parseMajorMinor(m.Version); ok && maj == ManifestMajor {
		ver = m.Version
	}
	return v1Manifest{
		Schema:       schema,
		Version:      ver,
		Name:         m.Name,
		Nixpkgs:      m.Nixpkgs,
		Icon:         icon,
		AppsPinned:   m.AppsPinned,
		Services:     services,
		Grants:       grants,
		Variables:    vars,
		AddedFolders: addedFolders,
		Backup:       backup,
		Health:       health,
	}
}

func validGrantReason(field, reason string) error {
	if reason == "" {
		return nil
	}
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("%s.reason: reason cannot be blank", field)
	}
	if len(reason) > maxGrantReason || !plainText(reason) {
		return fmt.Errorf("%s.reason: must be one line of at most %d bytes without control characters", field, maxGrantReason)
	}
	return nil
}

func (v v1Manifest) validate(m Manifest) error {
	if maj, _, ok := parseMajorMinor(v.Version); !ok || maj != ManifestMajor {
		return fmt.Errorf("version: %q is not supported (this daemon reads version %d.x)", v.Version, ManifestMajor)
	}
	if !ValidName(v.Name) {
		return fmt.Errorf("name: %q must be 1-32 characters of a-z, 0-9 and '-', starting with a letter", v.Name)
	}
	if !ValidNixpkgs(v.Nixpkgs) {
		return fmt.Errorf("nixpkgs: %q must be nixos-unstable, nixos-YY.MM or a 40-character NixOS/nixpkgs commit", v.Nixpkgs)
	}
	if err := v.validateVariables(); err != nil {
		return err
	}
	if err := v.validateBackup(m); err != nil {
		return err
	}
	if err := v.validateIcons(m); err != nil {
		return err
	}
	if err := v.validateAddedFolders(m); err != nil {
		return err
	}
	if err := v.validateGrants(m); err != nil {
		return err
	}
	if v.Health != nil {
		for i, u := range v.Health.Units {
			if !unitRE.MatchString(u) {
				return fmt.Errorf("health.units[%d]: %q is not a .service unit name", i, u)
			}
		}
		if h := v.Health.HTTP; h != nil {
			if err := validPort(h.Port); err != nil {
				return fmt.Errorf("health.http.port: %w", err)
			}
			if !strings.HasPrefix(h.Path, "/") || strings.ContainsAny(h.Path, " \t\r\n") {
				return fmt.Errorf("health.http.path: %q must start with / and contain no whitespace", h.Path)
			}
		}
	}
	if err := v.validateServiceGraph(m.Health.Units); err != nil {
		return err
	}
	if err := hostUnitsClash(v.Name, m); err != nil {
		return err
	}
	return nil
}

func (v v1Manifest) validateGrants(m Manifest) error {
	g := v.Grants
	if g == nil {
		return nil
	}
	for i, a := range g.API {
		if a != APIRead && a != APIControl {
			return fmt.Errorf("grants.api[%d]: %q must be %q or %q", i, a, APIRead, APIControl)
		}
		if slices.Contains(g.API[:i], a) {
			return fmt.Errorf("grants.api[%d]: %q is listed twice", i, a)
		}
	}
	seenHost := map[string]bool{}
	for i, r := range g.Routes {
		f := fmt.Sprintf("grants.routes[%d]", i)
		if !IsLabel(r.Host) && (!hostRE.MatchString(r.Host) || len(r.Host) > 253) {
			return fmt.Errorf("%s.host: %q is not a lower-case label such as \"photos\" or a hostname", f, r.Host)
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
		if err := validGrantReason(f, r.Reason); err != nil {
			return err
		}
	}
	for i, e := range g.Egress {
		f := fmt.Sprintf("grants.egress[%d]", i)
		if n, ok := varRef(e.To); ok {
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
		if err := validGrantReason(f, e.Reason); err != nil {
			return err
		}
	}
	type portKey struct {
		port  int
		proto string
	}
	seenPort := map[portKey]bool{}
	for i, p := range g.Ports {
		f := fmt.Sprintf("grants.ports[%d]", i)
		if err := validPort(p.Port); err != nil {
			return fmt.Errorf("%s.port: %w", f, err)
		}
		if portDenied[p.Port] {
			return fmt.Errorf("%s.port: %d belongs to the host", f, p.Port)
		}
		if err := validPort(p.StackPort); err != nil {
			return fmt.Errorf("%s.stack_port: %w", f, err)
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
			if c == FromLAN {
				continue
			}
			if n, ok := varRef(c); ok {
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
		if err := validGrantReason(f, p.Reason); err != nil {
			return err
		}
	}
	for i, d := range g.Discovery {
		f := fmt.Sprintf("grants.discovery[%d]", i)
		if d.Protocol != "" {
			if d.Port != 0 {
				return fmt.Errorf("%s: give a port or a protocol, not both", f)
			}
			if _, ok := mcast.Protocols[d.Protocol]; !ok {
				return fmt.Errorf("%s.protocol: %q is not one of %s", f, d.Protocol, strings.Join(mcast.ProtocolNames(), ", "))
			}
			if slices.ContainsFunc(g.Discovery[:i], func(o v1Discovery) bool { return o.Protocol == d.Protocol }) {
				return fmt.Errorf("%s.protocol: %s is listed twice", f, d.Protocol)
			}
		} else {
			if err := validPort(d.Port); err != nil {
				return fmt.Errorf("%s.port: %w", f, err)
			}
			if discoveryDenied[d.Port] {
				return fmt.Errorf("%s.port: %d belongs to the host", f, d.Port)
			}
			if slices.ContainsFunc(g.Discovery[:i], func(o v1Discovery) bool { return o.Protocol == "" && o.Port == d.Port }) {
				return fmt.Errorf("%s.port: %d is listed twice", f, d.Port)
			}
		}
		if err := validGrantReason(f, d.Reason); err != nil {
			return err
		}
	}
	for i, a := range g.Announce {
		f := fmt.Sprintf("grants.announce[%d]", i)
		if !announceTypeRE.MatchString(a.Type) {
			return fmt.Errorf("%s.type: %q must be _name._tcp or _name._udp, such as _smb._tcp", f, a.Type)
		}
		if nameVar, ok := a.nameVar(); ok {
			d, declared := m.Variable(nameVar)
			if !declared || d.Kind != VarEnv || (d.Type != "" && d.Type != TypeString) {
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
			if !slices.ContainsFunc(g.Ports, func(p v1Port) bool {
				return p.Port == a.Port && p.Proto == a.proto() && slices.Contains(p.From, FromLAN)
			}) {
				return fmt.Errorf("%s.port: announcing port %d needs a ports grant from lan on host port %d/%s", f, a.Port, a.Port, a.proto())
			}
		}
		keys, total := map[string]bool{}, 0
		for j, t := range a.TXT {
			tf := fmt.Sprintf("%s.txt[%d]", f, j)
			key, _, _ := strings.Cut(t, "=")
			switch {
			case key == "":
				return fmt.Errorf("%s: %q needs a key before any =", tf, t)
			case len(t) > announceTXTMax:
				return fmt.Errorf("%s: at most %d bytes", tf, announceTXTMax)
			case strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r > 0x7e }):
				return fmt.Errorf("%s: the key %q must be printable ASCII", tf, key)
			case !plainText(t):
				return fmt.Errorf("%s: no control characters", tf)
			case keys[strings.ToLower(key)]:
				return fmt.Errorf("%s: the key %q is given twice", tf, key)
			}
			keys[strings.ToLower(key)] = true
			total += len(t) + 1
		}
		if total > announceTXTTotal {
			return fmt.Errorf("%s.txt: at most %d bytes in all", f, announceTXTTotal)
		}
		for _, b := range g.Announce[:i] {
			if b.Name == a.Name && b.Type == a.Type {
				return fmt.Errorf("%s: %s as %s is listed twice", f, a.instance("the stack's name"), a.Type)
			}
		}
		if err := validGrantReason(f, a.Reason); err != nil {
			return err
		}
	}
	return nil
}

func (v v1Manifest) validateVariables() error {
	for i, vr := range v.Variables {
		f := fmt.Sprintf("variables[%d]", i)
		if !ValidVariableName(vr.Name) {
			return fmt.Errorf("%s.name: %q must be 1-64 characters of A-Z, 0-9 and '_', starting with a letter", f, vr.Name)
		}
		if slices.ContainsFunc(v.Variables[:i], func(o v1Variable) bool { return o.Name == vr.Name }) {
			return fmt.Errorf("%s.name: %q is listed twice", f, vr.Name)
		}
		if len(vr.Description) > maxSecretDescription {
			return fmt.Errorf("%s.description: longer than %d bytes", f, maxSecretDescription)
		}
		switch vr.Kind {
		case VarEnv, VarSecret, VarPath, VarAddress:
		default:
			return fmt.Errorf("%s.kind: %q must be %q, %q, %q or %q", f, vr.Kind, VarEnv, VarSecret, VarPath, VarAddress)
		}
		if IsBuiltin(vr.Name) {
			return fmt.Errorf("%s.name: %s is filled in by the host", f, vr.Name)
		}
		if vr.Owner != "" || vr.Group != "" {
			switch {
			case vr.Kind != VarPath:
				return fmt.Errorf("%s: owner and group are only for a path", f)
			case vr.Owner != "" && !accountRE.MatchString(vr.Owner):
				return fmt.Errorf("%s.owner: %q is not a user name", f, vr.Owner)
			case vr.Group != "" && !accountRE.MatchString(vr.Group):
				return fmt.Errorf("%s.group: %q is not a group name", f, vr.Group)
			case vr.Owner == "root" || vr.Group == "root":
				return fmt.Errorf("%s: root cannot take a host directory's ids", f)
			}
		}
		if vr.Single && vr.Kind != VarAddress {
			return fmt.Errorf("%s: single is only for an address", f)
		}
		if vr.Kind != VarPath && (vr.Mount != "" || vr.ReadOnly) {
			return fmt.Errorf("%s: mount and read_only are only for a path", f)
		}
		if vr.Kind != VarEnv && (vr.Type != "" || len(vr.Enum) > 0) {
			return fmt.Errorf("%s: type and enum are only for an env variable", f)
		}
		switch vr.Type {
		case "", TypeString, TypeNumber, TypeBoolean:
		default:
			return fmt.Errorf("%s.type: %q must be %q, %q or %q", f, vr.Type, TypeString, TypeNumber, TypeBoolean)
		}
		if len(vr.Enum) > maxEnum {
			return fmt.Errorf("%s.enum: more than %d values", f, maxEnum)
		}
		for j, e := range vr.Enum {
			if e == "" || len(e) > maxVarValue {
				return fmt.Errorf("%s.enum[%d]: must be 1-%d bytes", f, j, maxVarValue)
			}
			if slices.Contains(vr.Enum[:j], e) {
				return fmt.Errorf("%s.enum[%d]: %q is listed twice", f, j, e)
			}
		}
		if d := vr.Default; d != nil {
			switch vr.Kind {
			case VarEnv:
				return fmt.Errorf("%s.default: an env variable's default is the value the stack's flake sets", f)
			case VarSecret:
				return fmt.Errorf("%s.default: a secret has no default", f)
			case VarAddress:
				return fmt.Errorf("%s.default: an address is the operator's; it has no default", f)
			case VarPath:
				if *d == "" {
					return fmt.Errorf("%s.default: empty; leave it out for no default", f)
				}
				if len(*d) > maxVarValue {
					return fmt.Errorf("%s.default: longer than %d bytes", f, maxVarValue)
				}
				if err := validHostPath(*d); err != nil {
					return fmt.Errorf("%s.default: %w", f, err)
				}
			}
		}
		if vr.Kind == VarPath {
			if vr.Mount == "" {
				return fmt.Errorf("%s.mount: a path needs the mount point inside the stack", f)
			}
			if err := validMount(vr.Mount); err != nil {
				return fmt.Errorf("%s.mount: %w", f, err)
			}
			if slices.ContainsFunc(v.Variables[:i], func(o v1Variable) bool { return o.Kind == VarPath && o.Mount == vr.Mount }) {
				return fmt.Errorf("%s.mount: %q is used twice", f, vr.Mount)
			}
		}
	}
	return nil
}

func (v v1Manifest) validateBackup(m Manifest) error {
	b := v.Backup
	if b == nil {
		return nil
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
			if vr, ok := m.Variable(d.Variable); !ok || vr.Kind != VarPath {
				return fmt.Errorf("%s.variable: %q is not a path variable this manifest declares", f, d.Variable)
			}
		}
		if slices.ContainsFunc(b.Folders[:i], func(o v1BackupDir) bool { return o.key() == d.key() }) {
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

func (v v1Manifest) validateIcons(m Manifest) error {
	if v.AppsPinned && len(m.appPackages()) > 0 {
		return errors.New("apps_pinned: the stack names a service's package, which comes from nixpkgs; give one or the other")
	}
	if v.Icon != "" {
		if err := validIcon(v.Icon); err != nil {
			return fmt.Errorf("icon: %w", err)
		}
	}
	for i, s := range v.Services {
		f := fmt.Sprintf("services[%d]", i)
		if !unitRE.MatchString(s.Unit) {
			return fmt.Errorf("%s.unit: %q is not a .service unit name", f, s.Unit)
		}
		if slices.ContainsFunc(v.Services[:i], func(o v1ServiceMeta) bool { return o.Unit == s.Unit }) {
			return fmt.Errorf("%s.unit: %q is listed twice", f, s.Unit)
		}
		if s.Icon != "" {
			if err := validIcon(s.Icon); err != nil {
				return fmt.Errorf("%s.icon: %w", f, err)
			}
		}
		if s.Package != "" && !packageRE.MatchString(s.Package) {
			return fmt.Errorf("%s.package: %q is not a nixpkgs attribute, such as mealie or python3Packages.example", f, s.Package)
		}
		if s.Label != "" {
			if strings.TrimSpace(s.Label) == "" {
				return fmt.Errorf("%s.label: label cannot be blank", f)
			}
			if len(s.Label) > maxServiceLabel || !plainText(s.Label) {
				return fmt.Errorf("%s.label: must be one line of at most %d bytes without control characters", f, maxServiceLabel)
			}
		}
		for j, u := range s.With {
			if !serviceUnitRE.MatchString(u) {
				return fmt.Errorf("%s.with[%d]: %q is not a .service, .timer, .path or .socket unit name", f, j, u)
			}
			if u == s.Unit {
				return fmt.Errorf("%s.with[%d]: %q is the service's own unit", f, j, u)
			}
			if slices.Contains(s.With[:j], u) {
				return fmt.Errorf("%s.with[%d]: %q is listed twice", f, j, u)
			}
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
	return nil
}

func (v v1Manifest) validateServiceGraph(healthUnits []string) error {
	if len(v.Services) == 0 {
		return nil
	}
	healthSet := make(map[string]bool, len(healthUnits))
	for _, u := range healthUnits {
		healthSet[u] = true
	}
	owner := make(map[string]string, len(v.Services))
	for i, s := range v.Services {
		if !healthSet[s.Unit] {
			return fmt.Errorf("services[%d].unit: %q is not in health.units", i, s.Unit)
		}
		owner[s.Unit] = s.Unit
	}
	for i, s := range v.Services {
		for j, u := range s.With {
			if prev, ok := owner[u]; ok {
				return fmt.Errorf("services[%d].with[%d]: %q already belongs to service %q", i, j, u, prev)
			}
			owner[u] = s.Unit
		}
	}
	serviceSet := make(map[string]bool, len(healthUnits))
	requiredSet := map[string]bool{}
	needsOf := make(map[string][]string, len(v.Services))
	for _, s := range v.Services {
		serviceSet[s.Unit] = true
		if s.Required {
			requiredSet[s.Unit] = true
		}
		if len(s.Needs) > 0 {
			needsOf[s.Unit] = s.Needs
		}
	}
	for _, u := range healthUnits {
		if _, claimed := owner[u]; !claimed {
			serviceSet[u] = true
		}
	}
	for i, s := range v.Services {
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
	state := make(map[string]int, len(v.Services))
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
	for _, s := range v.Services {
		if state[s.Unit] == 0 {
			if err := visit(s.Unit); err != nil {
				return err
			}
		}
	}
	return nil
}

func (v v1Manifest) validateAddedFolders(m Manifest) error {
	h := v.AddedFolders
	if h == nil {
		return nil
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

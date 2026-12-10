package stacks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// maxGrantReason bounds a grant entry's optional author reason.
const maxGrantReason = 300

// maxManifestDescription bounds a stack's or service's optional description.
const maxManifestDescription = 200

// maxUpstreamURL bounds a service's optional upstream homepage URL.
const maxUpstreamURL = 200

// v1Manifest is the JSON wire shape of manifest version 1.x.
type v1Manifest struct {
	Schema       string              `json:"$schema,omitempty"`
	Version      string              `json:"version"`
	Name         string              `json:"name"`
	Description  string              `json:"description,omitempty"`
	Nixpkgs      string              `json:"nixpkgs"`
	Icon         string              `json:"icon,omitempty"`
	AppsPinned   bool                `json:"apps_pinned,omitempty"`
	Services     []v1ServiceMeta     `json:"services,omitempty"`
	Grants       json.RawMessage     `json:"grants,omitempty"`
	Variables    []v1Variable        `json:"variables,omitempty"`
	AddedFolders *v1AddedFoldersHint `json:"added_folders,omitempty"`
	Scratch      []v1Scratch         `json:"scratch,omitempty"`
	Backup       *v1Backup           `json:"backup,omitempty"`
	Health       *v1Health           `json:"health,omitempty"`
}

type v1Scratch struct {
	Path  string `json:"path"`
	MinMB int    `json:"min_mb"`
	MaxMB int    `json:"max_mb"`
}

type v1ServiceMeta struct {
	Unit        string   `json:"unit"`
	Icon        string   `json:"icon,omitempty"`
	Package     string   `json:"package,omitempty"`
	Label       string   `json:"label,omitempty"`
	Description string   `json:"description,omitempty"`
	Upstream    string   `json:"upstream,omitempty"`
	With        []string `json:"with,omitempty"`
	Needs       []string `json:"needs,omitempty"`
	Required    bool     `json:"required,omitempty"`
}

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
	Prepare  string        `json:"prepare,omitempty"`
	After    string        `json:"after,omitempty"`
	Restored string        `json:"restored,omitempty"`
	Folders  []v1BackupDir `json:"folders,omitempty"`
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

// UnknownFieldsError reports fields in a version 1.x manifest that this
// version of homelab-ngx does not know. A host ignores them; authoring
// tools report them so typos are caught without silently dropping fields.
type UnknownFieldsError struct {
	Fields []string
}

func (e *UnknownFieldsError) Error() string {
	if len(e.Fields) == 1 {
		return fmt.Sprintf("unknown field %q", e.Fields[0])
	}
	return fmt.Sprintf("unknown fields: %s", strings.Join(e.Fields, ", "))
}

// unknownManifestFields returns the sorted dotted paths of fields in data that
// are not defined by the embedded version 1.x manifest schema (at any depth).
// Returns nil when data is not a JSON object or every field is known.
func unknownManifestFields(data []byte) []string {
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return nil
	}
	schema := embeddedManifestSchema()
	defs, _ := schema["definitions"].(map[string]any)
	resolve := func(s map[string]any) map[string]any {
		if ref, ok := s["$ref"].(string); ok {
			if name, ok := strings.CutPrefix(ref, "#/definitions/"); ok {
				if target, ok := defs[name].(map[string]any); ok {
					return target
				}
			}
		}
		return s
	}

	var unknown []string
	var walk func(prefix string, val any, s map[string]any)
	walk = func(prefix string, val any, s map[string]any) {
		if s == nil {
			return
		}
		s = resolve(s)
		switch node := val.(type) {
		case map[string]any:
			props, _ := s["properties"].(map[string]any)
			if props == nil {
				return
			}
			for k, v := range node {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				prop, ok := props[k].(map[string]any)
				if !ok {
					unknown = append(unknown, p)
					continue
				}
				walk(p, v, prop)
			}
		case []any:
			items, _ := s["items"].(map[string]any)
			if items == nil {
				return
			}
			for i, el := range node {
				walk(fmt.Sprintf("%s[%d]", prefix, i), el, items)
			}
		}
	}
	walk("", obj, schema)
	slices.Sort(unknown)
	return unknown
}

// parseV1Manifest decodes, normalizes and validates a version 1.x manifest
// and fills the daemon's Manifest model. Unknown fields at any depth are
// ignored so newer 1.x manifests read on older daemons.
func parseV1Manifest(data []byte, domain, stateDir string) (Manifest, error) {
	v, m, err := decodeV1Manifest(data, domain)
	if err != nil {
		return Manifest{}, err
	}
	if err := v.validate(m, stateDir); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// decodeV1Manifest decodes and normalizes a version 1.x manifest and fills
// the daemon's model, without the rules: the stored read (storedread.go)
// uses it alone, manifest validation follows it with validate.
func decodeV1Manifest(data []byte, domain string) (v1Manifest, Manifest, error) {
	var v v1Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&v); err != nil {
		return v1Manifest{}, Manifest{}, fmt.Errorf("decode: %w", err)
	}
	if dec.More() {
		return v1Manifest{}, Manifest{}, errors.New("decode: trailing data after the manifest")
	}
	v.normalize()
	m, err := v.toManifest(domain)
	if err != nil {
		return v1Manifest{}, Manifest{}, err
	}
	return v, m, nil
}

func decodeV1Grants(raw json.RawMessage, m Manifest, domain string) ([]GrantEntry, error) {
	var obj map[string]json.RawMessage
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if trimmed[0] != '{' {
			return nil, errors.New("decode: grants must be an object")
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, fmt.Errorf("decode: %w", err)
		}
	}
	var out []GrantEntry
	for _, spec := range grantKindsInOrder() {
		if spec.JSONKey != "" {
			fieldRaw, ok := obj[spec.JSONKey]
			if !ok {
				continue
			}
			entries, err := spec.Decode(fieldRaw, domain)
			if err != nil {
				return nil, err
			}
			out = append(out, entries...)
		} else if spec.FromManifest != nil {
			out = append(out, spec.FromManifest(m)...)
		}
	}
	return out, nil
}

func encodeV1Grants(entries []GrantEntry) (json.RawMessage, error) {
	obj := map[string]json.RawMessage{}
	for _, spec := range grantKindsInOrder() {
		if spec.JSONKey == "" || spec.Encode == nil {
			continue
		}
		raw, ok, err := spec.Encode(entriesOfKind(entries, spec.Kind))
		if err != nil {
			return nil, err
		}
		if ok {
			obj[spec.JSONKey] = raw
		}
	}
	if len(obj) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func (v *v1Manifest) normalize() {
	if len(v.Variables) == 0 {
		v.Variables = nil
	}
	if len(v.Scratch) == 0 {
		v.Scratch = nil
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
		if b.Prepare == "" && b.After == "" && b.Restored == "" && len(b.Folders) == 0 {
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

func (v v1Manifest) toManifest(domain string) (Manifest, error) {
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
		backup = &Backup{
			Prepare:  v.Backup.Prepare,
			After:    v.Backup.After,
			Restored: v.Backup.Restored,
			Folders:  folders,
		}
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
				Unit:        s.Unit,
				Icon:        sIcon,
				Package:     s.Package,
				Label:       s.Label,
				Description: s.Description,
				Upstream:    s.Upstream,
				Units:       slices.Clone(s.With),
				Needs:       slices.Clone(s.Needs),
				Required:    s.Required,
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

	var scratch []ScratchDir
	for _, d := range v.Scratch {
		scratch = append(scratch, ScratchDir(d))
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

	m := Manifest{
		Version:      v.Version,
		Name:         v.Name,
		Description:  v.Description,
		Nixpkgs:      v.Nixpkgs,
		Health:       Health{Units: healthUnits, HTTP: httpProbe},
		Variables:    vars,
		Backup:       backup,
		Icon:         icon,
		Services:     services,
		AppsPinned:   v.AppsPinned,
		AddedFolders: addedFolders,
		Scratch:      scratch,
		Present:      true,
	}
	grants, err := decodeV1Grants(v.Grants, m, domain)
	if err != nil {
		return Manifest{}, err
	}
	m.grants = grants
	return m, nil
}

// encodeV1Manifest encodes m in the version 1.x JSON shape so stored
// manifests keep the shape of version 1.x.
func encodeV1Manifest(m Manifest) (string, error) {
	v, err := v1FromManifest(m, "")
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// v1FromManifest builds the version 1.x wire struct from the daemon's model.
// Guessed icons and default health.units are omitted so the encoded form stays
// minimal and round-trips identically through parseV1Manifest.
func v1FromManifest(m Manifest, schema string) (v1Manifest, error) {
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
				Unit:        s.Unit,
				Icon:        sIcon,
				Package:     s.Package,
				Label:       s.Label,
				Description: s.Description,
				Upstream:    s.Upstream,
				With:        with,
				Needs:       needs,
				Required:    s.Required,
			}
		}
	}

	grants, err := encodeV1Grants(m.grants)
	if err != nil {
		return v1Manifest{}, err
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

	var scratch []v1Scratch
	for _, d := range m.Scratch {
		scratch = append(scratch, v1Scratch(d))
	}

	var backup *v1Backup
	if !m.Backup.empty() {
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
		backup = &v1Backup{
			Prepare:  m.Backup.Prepare,
			After:    m.Backup.After,
			Restored: m.Backup.Restored,
			Folders:  folders,
		}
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

	ver := "1.0"
	if maj, _, ok := parseMajorMinor(m.Version); ok && maj == ManifestMajor {
		ver = m.Version
	}
	return v1Manifest{
		Schema:       schema,
		Version:      ver,
		Name:         m.Name,
		Description:  m.Description,
		Nixpkgs:      m.Nixpkgs,
		Icon:         icon,
		AppsPinned:   m.AppsPinned,
		Services:     services,
		Grants:       grants,
		Variables:    vars,
		AddedFolders: addedFolders,
		Scratch:      scratch,
		Backup:       backup,
		Health:       health,
	}, nil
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

func validDescription(field, desc string) error {
	if desc == "" {
		return nil
	}
	if strings.TrimSpace(desc) == "" {
		return fmt.Errorf("%s: description cannot be blank", field)
	}
	if len(desc) > maxManifestDescription || !plainText(desc) {
		return fmt.Errorf("%s: must be one line of at most %d bytes without control characters", field, maxManifestDescription)
	}
	return nil
}

func validUpstream(s string) error {
	if len(s) > maxUpstreamURL || !plainText(s) || strings.ContainsAny(s, " \t\r\n") || !strings.HasPrefix(s, "https://") {
		return fmt.Errorf("%q must be an https:// URL of at most %d bytes without user info", s, maxUpstreamURL)
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("%q must be an https:// URL of at most %d bytes without user info", s, maxUpstreamURL)
	}
	return nil
}

func (v v1Manifest) validate(m Manifest, stateDir string) error {
	if maj, _, ok := parseMajorMinor(v.Version); !ok || maj != ManifestMajor {
		return fmt.Errorf("version: %q is not supported (this daemon reads version %d.x)", v.Version, ManifestMajor)
	}
	if !ValidName(v.Name) {
		return fmt.Errorf("name: %q must be 1-32 characters of a-z, 0-9 and '-', starting with a letter", v.Name)
	}
	if err := validDescription("description", v.Description); err != nil {
		return err
	}
	if !ValidNixpkgs(v.Nixpkgs) {
		return fmt.Errorf("nixpkgs: %q must be nixos-unstable, nixos-YY.MM or a 40-character NixOS/nixpkgs commit", v.Nixpkgs)
	}
	if err := v.validateVariables(); err != nil {
		return err
	}
	if err := validateGrants(m, stateDir); err != nil {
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
	if err := validateScratch(m); err != nil {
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

func validateGrants(m Manifest, stateDir string) error {
	for _, spec := range grantKindsInOrder() {
		if spec.Validate == nil {
			continue
		}
		if err := spec.Validate(entriesOfKind(m.grants, spec.Kind), m, stateDir); err != nil {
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
		if vr.Kind != VarPath && (vr.Owner != "" || vr.Group != "") {
			return fmt.Errorf("%s: owner and group are only for a path", f)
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
	if b.After != "" && !unitRE.MatchString(b.After) {
		return fmt.Errorf("backup.after: %q is not a .service unit name", b.After)
	}
	if b.Restored != "" && !unitRE.MatchString(b.Restored) {
		return fmt.Errorf("backup.restored: %q is not a .service unit name", b.Restored)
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
		if err := validDescription(f+".description", s.Description); err != nil {
			return err
		}
		if s.Upstream != "" {
			if err := validUpstream(s.Upstream); err != nil {
				return fmt.Errorf("%s.upstream: %w", f, err)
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

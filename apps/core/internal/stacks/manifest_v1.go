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
	Schema       string            `json:"$schema,omitempty"`
	Version      string            `json:"version"`
	Name         string            `json:"name"`
	Description  string            `json:"description,omitempty"`
	Nixpkgs      string            `json:"nixpkgs"`
	Icon         string            `json:"icon,omitempty"`
	AppsPinned   bool              `json:"apps_pinned,omitempty"`
	Services     []v1ServiceMeta   `json:"services,omitempty"`
	Grants       json.RawMessage   `json:"grants,omitempty"`
	Variables    []Variable        `json:"variables,omitempty"`
	AddedFolders *AddedFoldersHint `json:"added_folders,omitempty"`
	Scratch      []v1Scratch       `json:"scratch,omitempty"`
	Backup       *Backup           `json:"backup,omitempty"`
	Health       *Health           `json:"health,omitempty"`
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

// defaultServiceHealthUnits derives health.units when a version 1.x manifest
// omits them: each service's main unit followed by every .service in its Units.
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

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneVariables(in []Variable) []Variable {
	if len(in) == 0 {
		return nil
	}
	out := make([]Variable, len(in))
	for i, vr := range in {
		vr.Default = clonePtr(vr.Default)
		vr.Enum = slices.Clone(vr.Enum)
		out[i] = vr
	}
	return out
}

func cloneBackup(b *Backup) *Backup {
	if b.empty() {
		return nil
	}
	cp := *b
	if len(b.Folders) > 0 {
		cp.Folders = make([]BackupDir, len(b.Folders))
		for i, f := range b.Folders {
			if len(f.Exclude) > 0 {
				f.Exclude = slices.Clone(f.Exclude)
			} else {
				f.Exclude = nil
			}
			cp.Folders[i] = f
		}
	} else {
		cp.Folders = nil
	}
	return &cp
}

func manifestV1Version(ver string) string {
	if maj, _, ok := parseMajorMinor(ver); ok && maj == ManifestMajor {
		return ver
	}
	return "1.0"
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

	var unknown []string
	var walk func(prefix string, val any, s map[string]any)
	walk = func(prefix string, val any, s map[string]any) {
		if s == nil {
			return
		}
		s = resolveSchemaDef(s, defs)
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
		if b.empty() {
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
		httpProbe = clonePtr(v.Health.HTTP)
	}
	if len(healthUnits) == 0 {
		healthUnits = defaultServiceHealthUnits(services)
	}

	m := Manifest{
		Version:      v.Version,
		Name:         v.Name,
		Description:  v.Description,
		Nixpkgs:      v.Nixpkgs,
		Health:       Health{Units: healthUnits, HTTP: httpProbe},
		Variables:    cloneVariables(v.Variables),
		Backup:       cloneBackup(v.Backup),
		Icon:         icon,
		Services:     services,
		AppsPinned:   v.AppsPinned,
		AddedFolders: clonePtr(v.AddedFolders),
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
	v, err := v1FromManifest(m)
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
// minimal and round-trips identically through decodeV1Manifest.
func v1FromManifest(m Manifest) (v1Manifest, error) {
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

	var scratch []v1Scratch
	for _, d := range m.Scratch {
		scratch = append(scratch, v1Scratch(d))
	}

	var health *Health
	var healthUnits []string
	if !slices.Equal(m.Health.Units, defaultServiceHealthUnits(m.Services)) {
		healthUnits = slices.Clone(m.Health.Units)
	}
	httpProbe := clonePtr(m.Health.HTTP)
	if len(healthUnits) > 0 || httpProbe != nil {
		health = &Health{Units: healthUnits, HTTP: httpProbe}
	}

	return v1Manifest{
		Version:      manifestV1Version(m.Version),
		Name:         m.Name,
		Description:  m.Description,
		Nixpkgs:      m.Nixpkgs,
		Icon:         icon,
		AppsPinned:   m.AppsPinned,
		Services:     services,
		Grants:       grants,
		Variables:    cloneVariables(m.Variables),
		AddedFolders: clonePtr(m.AddedFolders),
		Scratch:      scratch,
		Backup:       cloneBackup(m.Backup),
		Health:       health,
	}, nil
}

func validPlainText(field, noun, val string, maxBytes int) error {
	if val == "" {
		return nil
	}
	if strings.TrimSpace(val) == "" {
		return fmt.Errorf("%s: %s cannot be blank", field, noun)
	}
	if len(val) > maxBytes || !plainText(val) {
		return fmt.Errorf("%s: must be one line of at most %d bytes without control characters", field, maxBytes)
	}
	return nil
}

func validGrantReason(field, reason string) error {
	return validPlainText(field+".reason", "reason", reason, maxGrantReason)
}

func validDescription(field, desc string) error {
	return validPlainText(field, "description", desc, maxManifestDescription)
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
		if slices.ContainsFunc(v.Variables[:i], func(o Variable) bool { return o.Name == vr.Name }) {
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
	for _, u := range []struct{ field, name string }{
		{"backup.prepare", b.Prepare},
		{"backup.after", b.After},
		{"backup.restored", b.Restored},
	} {
		if u.name != "" && !unitRE.MatchString(u.name) {
			return fmt.Errorf("%s: %q is not a .service unit name", u.field, u.name)
		}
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
		if slices.ContainsFunc(b.Folders[:i], func(o BackupDir) bool { return o.Key() == d.Key() }) {
			return fmt.Errorf("%s: %q is listed twice", f, d.Key())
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
		if err := validPlainText(f+".label", "label", s.Label, maxServiceLabel); err != nil {
			return err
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

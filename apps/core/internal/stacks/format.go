package stacks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// formatMaxWidth is the line length budget in characters for keeping a nested
// JSON object or array on a single line.
const formatMaxWidth = 140

// FormatManifest rewrites a stack manifest into one standard layout:
//
//   - keys in a fixed order (identity, services, grants, variables,
//     added_folders, backup, health);
//   - nested objects and arrays kept on one line while they fit within 140
//     columns;
//   - values equal to their defaults dropped (false booleans, empty lists,
//     proto "tcp", a port's stack_port/to when equal to port, guessed icons,
//     and default health.units in version 1.x);
//   - for version 1.x manifests, version set to the lowest minor that defines
//     every field the manifest uses.
//
// Invalid manifests are refused. Formatting does not depend on the host's
// private domain, so route labels stay labels.
func FormatManifest(data []byte) ([]byte, error) {
	if _, err := ParseManifest(data); err != nil {
		return nil, err
	}
	ver, err := peekManifestVersion(data)
	if err != nil {
		return nil, err
	}
	var root jsonNode
	if ver.isStr {
		var v v1Manifest
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("decode: %w", err)
		}
		root = v1ManifestNode(v)
		minor := minManifestMinor(root, embeddedManifestSchema())
		setVersionField(&root, fmt.Sprintf("%d.%d", ManifestMajor, minor))
	} else {
		var l legacyManifest
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&l); err != nil {
			return nil, fmt.Errorf("decode: %w", err)
		}
		root = manifestNode(l.toManifest())
	}
	var buf bytes.Buffer
	writeNode(&buf, root, 0, 0, false, true)
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

var (
	manifestSchemaOnce sync.Once
	manifestSchemaRoot map[string]any
)

func embeddedManifestSchema() map[string]any {
	manifestSchemaOnce.Do(func() {
		_ = json.Unmarshal(ManifestSchema, &manifestSchemaRoot)
	})
	return manifestSchemaRoot
}

func setVersionField(root *jsonNode, ver string) {
	for i := range root.obj {
		if root.obj[i].key == "version" {
			root.obj[i].val = strNode(ver)
			return
		}
	}
}

// minManifestMinor returns the lowest 1.x minor that defines every field
// present in node, reading each property's x-since from schema.
func minManifestMinor(node jsonNode, schema map[string]any) int {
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
	maxMinor := 0
	var walk func(n jsonNode, s map[string]any)
	walk = func(n jsonNode, s map[string]any) {
		if s == nil {
			return
		}
		s = resolve(s)
		if n.obj != nil {
			props, _ := s["properties"].(map[string]any)
			for _, f := range n.obj {
				prop, _ := props[f.key].(map[string]any)
				if prop == nil {
					continue
				}
				if since, _ := prop["x-since"].(string); since != "" {
					if maj, min, ok := parseMajorMinor(since); ok && maj == ManifestMajor && min > maxMinor {
						maxMinor = min
					}
				}
				walk(f.val, prop)
			}
			return
		}
		if n.array != nil {
			items, _ := s["items"].(map[string]any)
			for _, el := range n.array {
				walk(el, items)
			}
		}
	}
	walk(node, schema)
	return maxMinor
}

// jsonNode is one ordered JSON value for deterministic formatting.
type jsonNode struct {
	raw   string      // pre-encoded primitive (string, int, bool)
	array []jsonNode  // non-nil when array
	obj   []jsonField // non-nil when object
}

type jsonField struct {
	key string
	val jsonNode
}

func strNode(s string) jsonNode {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return jsonNode{raw: strings.TrimSuffix(buf.String(), "\n")}
}

func intNode(n int) jsonNode   { return jsonNode{raw: strconv.Itoa(n)} }
func boolNode(b bool) jsonNode { return jsonNode{raw: strconv.FormatBool(b)} }

func strArrayNode(xs []string) jsonNode {
	items := make([]jsonNode, len(xs))
	for i, x := range xs {
		items[i] = strNode(x)
	}
	return jsonNode{array: items}
}

func objNode(fields ...jsonField) jsonNode {
	if fields == nil {
		fields = []jsonField{}
	}
	return jsonNode{obj: fields}
}

func arrayNode(items []jsonNode) jsonNode {
	if items == nil {
		items = []jsonNode{}
	}
	return jsonNode{array: items}
}

// manifestNode builds the ordered JSON tree for m, dropping fields equal to
// their default values.
func manifestNode(m Manifest) jsonNode {
	var fields []jsonField
	add := func(k string, v jsonNode) { fields = append(fields, jsonField{key: k, val: v}) }

	// Identity.
	add("version", intNode(m.legacyVersion))
	add("name", strNode(m.Name))
	if m.Nixpkgs != "" {
		add("nixpkgs", strNode(m.Nixpkgs))
	}
	if m.Icon != "" {
		add("icon", strNode(m.Icon))
	}
	if m.AppsPinned {
		add("apps_pinned", boolNode(true))
	}

	// Services.
	if len(m.Services) > 0 {
		items := make([]jsonNode, len(m.Services))
		for i, s := range m.Services {
			items[i] = serviceMetaNode(s)
		}
		add("services", arrayNode(items))
	}

	// Grants: routes, ports, egress, discovery, announce, legacy storage, gpu, containers, api.
	if len(m.Routes) > 0 {
		items := make([]jsonNode, len(m.Routes))
		for i, r := range m.Routes {
			items[i] = routeNode(r)
		}
		add("routes", arrayNode(items))
	}
	if len(m.Ports) > 0 {
		items := make([]jsonNode, len(m.Ports))
		for i, p := range m.Ports {
			items[i] = portNode(p)
		}
		add("ports", arrayNode(items))
	}
	if len(m.Egress) > 0 {
		items := make([]jsonNode, len(m.Egress))
		for i, e := range m.Egress {
			items[i] = egressNode(e)
		}
		add("egress", arrayNode(items))
	}
	if len(m.Discovery) > 0 {
		items := make([]jsonNode, len(m.Discovery))
		for i, d := range m.Discovery {
			items[i] = discoveryNode(d)
		}
		add("discovery", arrayNode(items))
	}
	if len(m.Announce) > 0 {
		items := make([]jsonNode, len(m.Announce))
		for i, a := range m.Announce {
			items[i] = announceNode(a)
		}
		add("announce", arrayNode(items))
	}
	if len(m.Storage) > 0 {
		items := make([]jsonNode, len(m.Storage))
		for i, s := range m.Storage {
			items[i] = storageNode(s)
		}
		add("storage", arrayNode(items))
	}
	if m.GPU {
		add("gpu", boolNode(true))
	}
	if m.Containers {
		add("containers", boolNode(true))
	}
	if len(m.API) > 0 {
		add("api", strArrayNode(m.API))
	}

	// Variables (and legacy v4 secrets).
	if len(m.Variables) > 0 {
		items := make([]jsonNode, len(m.Variables))
		for i, v := range m.Variables {
			items[i] = variableNode(v)
		}
		add("variables", arrayNode(items))
	}
	if len(m.Secrets) > 0 {
		items := make([]jsonNode, len(m.Secrets))
		for i, sec := range m.Secrets {
			items[i] = secretNode(sec)
		}
		add("secrets", arrayNode(items))
	}

	// Added folders.
	if m.AddedFolders != nil {
		add("added_folders", addedFoldersNode(*m.AddedFolders))
	}

	// Backup.
	if b := m.Backup; b != nil && (b.Prepare != "" || len(b.Folders) > 0) {
		add("backup", backupNode(*b))
	}

	// Health.
	if len(m.Health.Units) > 0 || m.Health.HTTP != nil {
		add("health", healthNode(m.Health))
	}

	return objNode(fields...)
}

// v1ManifestNode builds the ordered JSON tree for a version 1.x manifest,
// dropping values equal to their defaults (including guessed icons and
// default health.units).
func v1ManifestNode(v v1Manifest) jsonNode {
	var fields []jsonField
	add := func(k string, val jsonNode) { fields = append(fields, jsonField{key: k, val: val}) }

	// Schema & identity.
	if v.Schema != "" {
		add("$schema", strNode(v.Schema))
	}
	add("version", strNode(v.Version))
	add("name", strNode(v.Name))
	if v.Nixpkgs != "" {
		add("nixpkgs", strNode(v.Nixpkgs))
	}
	if v.Icon != "" && v.Icon != v.Name {
		add("icon", strNode(v.Icon))
	}
	if v.AppsPinned {
		add("apps_pinned", boolNode(true))
	}

	// Services.
	if len(v.Services) > 0 {
		items := make([]jsonNode, len(v.Services))
		for i, s := range v.Services {
			items[i] = v1ServiceMetaNode(s)
		}
		add("services", arrayNode(items))
	}

	// Grants block.
	if g := v.Grants; g != nil {
		var gFields []jsonField
		addG := func(k string, val jsonNode) { gFields = append(gFields, jsonField{key: k, val: val}) }
		if len(g.Routes) > 0 {
			items := make([]jsonNode, len(g.Routes))
			for i, r := range g.Routes {
				items[i] = v1RouteNode(r)
			}
			addG("routes", arrayNode(items))
		}
		if len(g.Ports) > 0 {
			items := make([]jsonNode, len(g.Ports))
			for i, p := range g.Ports {
				items[i] = v1PortNode(p)
			}
			addG("ports", arrayNode(items))
		}
		if len(g.Egress) > 0 {
			items := make([]jsonNode, len(g.Egress))
			for i, e := range g.Egress {
				items[i] = v1EgressNode(e)
			}
			addG("egress", arrayNode(items))
		}
		if len(g.Discovery) > 0 {
			items := make([]jsonNode, len(g.Discovery))
			for i, d := range g.Discovery {
				items[i] = v1DiscoveryNode(d)
			}
			addG("discovery", arrayNode(items))
		}
		if len(g.Announce) > 0 {
			items := make([]jsonNode, len(g.Announce))
			for i, a := range g.Announce {
				items[i] = v1AnnounceNode(a)
			}
			addG("announce", arrayNode(items))
		}
		if g.GPU {
			addG("gpu", boolNode(true))
		}
		if g.Containers {
			addG("containers", boolNode(true))
		}
		if len(g.API) > 0 {
			addG("api", strArrayNode(g.API))
		}
		if len(gFields) > 0 {
			add("grants", objNode(gFields...))
		}
	}

	// Variables.
	if len(v.Variables) > 0 {
		items := make([]jsonNode, len(v.Variables))
		for i, vr := range v.Variables {
			items[i] = variableNode(Variable{
				Name:        vr.Name,
				Kind:        vr.Kind,
				Description: vr.Description,
				Required:    vr.Required,
				Default:     vr.Default,
				Mount:       vr.Mount,
				ReadOnly:    vr.ReadOnly,
				Type:        vr.Type,
				Enum:        vr.Enum,
				Owner:       vr.Owner,
				Group:       vr.Group,
				Single:      vr.Single,
			})
		}
		add("variables", arrayNode(items))
	}

	// Added folders.
	if v.AddedFolders != nil {
		add("added_folders", addedFoldersNode(AddedFoldersHint{
			Under:       v.AddedFolders.Under,
			Label:       v.AddedFolders.Label,
			Description: v.AddedFolders.Description,
			ReadOnly:    v.AddedFolders.ReadOnly,
		}))
	}

	// Backup.
	if b := v.Backup; b != nil && (b.Prepare != "" || len(b.Folders) > 0) {
		folders := make([]BackupDir, len(b.Folders))
		for i, f := range b.Folders {
			ex := make([]BackupIgnore, len(f.Exclude))
			for j, x := range f.Exclude {
				ex[j] = BackupIgnore{Pattern: x.Pattern, Reason: x.Reason}
			}
			folders[i] = BackupDir{Label: f.Label, Path: f.Path, Variable: f.Variable, Exclude: ex}
		}
		add("backup", backupNode(Backup{Prepare: b.Prepare, Folders: folders}))
	}

	// Health (units omitted when equal to the services default).
	if h := v.Health; h != nil {
		units := h.Units
		if len(units) > 0 && equalStringSlices(units, defaultV1HealthUnits(v.Services)) {
			units = nil
		}
		var hp *HTTPProbe
		if h.HTTP != nil {
			hp = &HTTPProbe{Port: h.HTTP.Port, Path: h.HTTP.Path}
		}
		if len(units) > 0 || hp != nil {
			add("health", healthNode(Health{Units: units, HTTP: hp}))
		}
	}

	return objNode(fields...)
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func v1ServiceMetaNode(s v1ServiceMeta) jsonNode {
	fields := []jsonField{{key: "unit", val: strNode(s.Unit)}}
	if s.Label != "" {
		fields = append(fields, jsonField{key: "label", val: strNode(s.Label)})
	}
	if s.Icon != "" && s.Icon != guessedUnitIcon(s.Unit) {
		fields = append(fields, jsonField{key: "icon", val: strNode(s.Icon)})
	}
	if s.Package != "" {
		fields = append(fields, jsonField{key: "package", val: strNode(s.Package)})
	}
	if len(s.With) > 0 {
		fields = append(fields, jsonField{key: "with", val: strArrayNode(s.With)})
	}
	if len(s.Needs) > 0 {
		fields = append(fields, jsonField{key: "needs", val: strArrayNode(s.Needs)})
	}
	if s.Required {
		fields = append(fields, jsonField{key: "required", val: boolNode(true)})
	}
	return objNode(fields...)
}

func v1RouteNode(r v1Route) jsonNode {
	fields := []jsonField{
		{key: "host", val: strNode(r.Host)},
		{key: "port", val: intNode(r.Port)},
	}
	if r.MaxBody != "" {
		fields = append(fields, jsonField{key: "max_body", val: strNode(r.MaxBody)})
	}
	if r.Reason != "" {
		fields = append(fields, jsonField{key: "reason", val: strNode(r.Reason)})
	}
	return objNode(fields...)
}

func v1PortNode(p v1Port) jsonNode {
	fields := []jsonField{{key: "port", val: intNode(p.Port)}}
	if p.StackPort != 0 && p.StackPort != p.Port {
		fields = append(fields, jsonField{key: "stack_port", val: intNode(p.StackPort)})
	}
	if p.Proto != "" && p.Proto != "tcp" {
		fields = append(fields, jsonField{key: "proto", val: strNode(p.Proto)})
	}
	fields = append(fields, jsonField{key: "from", val: strArrayNode(p.From)})
	if p.Reason != "" {
		fields = append(fields, jsonField{key: "reason", val: strNode(p.Reason)})
	}
	return objNode(fields...)
}

func v1EgressNode(e v1Egress) jsonNode {
	fields := []jsonField{
		{key: "to", val: strNode(e.To)},
		{key: "port", val: intNode(e.Port)},
	}
	if e.Proto != "" && e.Proto != "tcp" {
		fields = append(fields, jsonField{key: "proto", val: strNode(e.Proto)})
	}
	if e.Reason != "" {
		fields = append(fields, jsonField{key: "reason", val: strNode(e.Reason)})
	}
	return objNode(fields...)
}

func v1DiscoveryNode(d v1Discovery) jsonNode {
	var fields []jsonField
	if d.Port != 0 {
		fields = append(fields, jsonField{key: "port", val: intNode(d.Port)})
	}
	if d.Protocol != "" {
		fields = append(fields, jsonField{key: "protocol", val: strNode(d.Protocol)})
	}
	if d.Reason != "" {
		fields = append(fields, jsonField{key: "reason", val: strNode(d.Reason)})
	}
	return objNode(fields...)
}

func v1AnnounceNode(a v1Announce) jsonNode {
	var fields []jsonField
	if a.Name != "" {
		fields = append(fields, jsonField{key: "name", val: strNode(a.Name)})
	}
	fields = append(fields, jsonField{key: "type", val: strNode(a.Type)})
	if a.Port != 0 {
		fields = append(fields, jsonField{key: "port", val: intNode(a.Port)})
	}
	if len(a.TXT) > 0 {
		fields = append(fields, jsonField{key: "txt", val: strArrayNode(a.TXT)})
	}
	if a.Reason != "" {
		fields = append(fields, jsonField{key: "reason", val: strNode(a.Reason)})
	}
	return objNode(fields...)
}

func serviceMetaNode(s ServiceMeta) jsonNode {
	fields := []jsonField{{key: "unit", val: strNode(s.Unit)}}
	if s.Label != "" {
		fields = append(fields, jsonField{key: "label", val: strNode(s.Label)})
	}
	if s.Icon != "" {
		fields = append(fields, jsonField{key: "icon", val: strNode(s.Icon)})
	}
	if s.Package != "" {
		fields = append(fields, jsonField{key: "package", val: strNode(s.Package)})
	}
	if len(s.Units) > 0 {
		fields = append(fields, jsonField{key: "units", val: strArrayNode(s.Units)})
	}
	if len(s.Needs) > 0 {
		fields = append(fields, jsonField{key: "needs", val: strArrayNode(s.Needs)})
	}
	if s.Required {
		fields = append(fields, jsonField{key: "required", val: boolNode(true)})
	}
	return objNode(fields...)
}

func routeNode(r Route) jsonNode {
	fields := []jsonField{
		{key: "host", val: strNode(r.Host)},
		{key: "port", val: intNode(r.Port)},
	}
	if r.MaxBody != "" {
		fields = append(fields, jsonField{key: "max_body", val: strNode(r.MaxBody)})
	}
	return objNode(fields...)
}

func portNode(p Port) jsonNode {
	fields := []jsonField{{key: "port", val: intNode(p.Port)}}
	if p.To != 0 && p.To != p.Port {
		fields = append(fields, jsonField{key: "to", val: intNode(p.To)})
	}
	if p.Proto != "" && p.Proto != "tcp" {
		fields = append(fields, jsonField{key: "proto", val: strNode(p.Proto)})
	}
	fields = append(fields, jsonField{key: "from", val: strArrayNode(p.From)})
	return objNode(fields...)
}

func egressNode(e Egress) jsonNode {
	fields := []jsonField{
		{key: "to", val: strNode(e.To)},
		{key: "port", val: intNode(e.Port)},
	}
	if e.Proto != "" && e.Proto != "tcp" {
		fields = append(fields, jsonField{key: "proto", val: strNode(e.Proto)})
	}
	return objNode(fields...)
}

func discoveryNode(d Discovery) jsonNode {
	var fields []jsonField
	if d.Port != 0 {
		fields = append(fields, jsonField{key: "port", val: intNode(d.Port)})
	}
	if d.Protocol != "" {
		fields = append(fields, jsonField{key: "protocol", val: strNode(d.Protocol)})
	}
	return objNode(fields...)
}

func announceNode(a Announce) jsonNode {
	var fields []jsonField
	if a.Name != "" {
		fields = append(fields, jsonField{key: "name", val: strNode(a.Name)})
	}
	fields = append(fields, jsonField{key: "type", val: strNode(a.Type)})
	if a.Port != 0 {
		fields = append(fields, jsonField{key: "port", val: intNode(a.Port)})
	}
	if len(a.TXT) > 0 {
		fields = append(fields, jsonField{key: "txt", val: strArrayNode(a.TXT)})
	}
	return objNode(fields...)
}

func storageNode(s Storage) jsonNode {
	fields := []jsonField{
		{key: "host_path", val: strNode(s.HostPath)},
		{key: "mount", val: strNode(s.Mount)},
	}
	if s.ReadOnly {
		fields = append(fields, jsonField{key: "read_only", val: boolNode(true)})
	}
	return objNode(fields...)
}

func variableNode(v Variable) jsonNode {
	fields := []jsonField{
		{key: "name", val: strNode(v.Name)},
		{key: "kind", val: strNode(v.Kind)},
	}
	if v.Required {
		fields = append(fields, jsonField{key: "required", val: boolNode(true)})
	}
	if v.Type != "" {
		fields = append(fields, jsonField{key: "type", val: strNode(v.Type)})
	}
	if len(v.Enum) > 0 {
		fields = append(fields, jsonField{key: "enum", val: strArrayNode(v.Enum)})
	}
	if v.Single {
		fields = append(fields, jsonField{key: "single", val: boolNode(true)})
	}
	if v.Mount != "" {
		fields = append(fields, jsonField{key: "mount", val: strNode(v.Mount)})
	}
	if v.ReadOnly {
		fields = append(fields, jsonField{key: "read_only", val: boolNode(true)})
	}
	if v.Owner != "" {
		fields = append(fields, jsonField{key: "owner", val: strNode(v.Owner)})
	}
	if v.Group != "" {
		fields = append(fields, jsonField{key: "group", val: strNode(v.Group)})
	}
	if v.Default != nil {
		fields = append(fields, jsonField{key: "default", val: strNode(*v.Default)})
	}
	if v.Description != "" {
		fields = append(fields, jsonField{key: "description", val: strNode(v.Description)})
	}
	return objNode(fields...)
}

func secretNode(s Secret) jsonNode {
	fields := []jsonField{{key: "name", val: strNode(s.Name)}}
	if s.Description != "" {
		fields = append(fields, jsonField{key: "description", val: strNode(s.Description)})
	}
	return objNode(fields...)
}

func addedFoldersNode(h AddedFoldersHint) jsonNode {
	fields := []jsonField{
		{key: "under", val: strNode(h.Under)},
		{key: "label", val: strNode(h.Label)},
	}
	if h.ReadOnly {
		fields = append(fields, jsonField{key: "read_only", val: boolNode(true)})
	}
	if h.Description != "" {
		fields = append(fields, jsonField{key: "description", val: strNode(h.Description)})
	}
	return objNode(fields...)
}

func backupNode(b Backup) jsonNode {
	var fields []jsonField
	if b.Prepare != "" {
		fields = append(fields, jsonField{key: "prepare", val: strNode(b.Prepare)})
	}
	if len(b.Folders) > 0 {
		items := make([]jsonNode, len(b.Folders))
		for i, f := range b.Folders {
			items[i] = backupDirNode(f)
		}
		fields = append(fields, jsonField{key: "folders", val: arrayNode(items)})
	}
	return objNode(fields...)
}

func backupDirNode(d BackupDir) jsonNode {
	fields := []jsonField{{key: "label", val: strNode(d.Label)}}
	if d.Path != "" {
		fields = append(fields, jsonField{key: "path", val: strNode(d.Path)})
	}
	if d.Variable != "" {
		fields = append(fields, jsonField{key: "variable", val: strNode(d.Variable)})
	}
	if len(d.Exclude) > 0 {
		items := make([]jsonNode, len(d.Exclude))
		for i, x := range d.Exclude {
			items[i] = objNode(
				jsonField{key: "pattern", val: strNode(x.Pattern)},
				jsonField{key: "reason", val: strNode(x.Reason)},
			)
		}
		fields = append(fields, jsonField{key: "exclude", val: arrayNode(items)})
	}
	return objNode(fields...)
}

func healthNode(h Health) jsonNode {
	var fields []jsonField
	if len(h.Units) > 0 {
		fields = append(fields, jsonField{key: "units", val: strArrayNode(h.Units)})
	}
	if h.HTTP != nil {
		fields = append(fields, jsonField{
			key: "http",
			val: objNode(
				jsonField{key: "port", val: intNode(h.HTTP.Port)},
				jsonField{key: "path", val: strNode(h.HTTP.Path)},
			),
		})
	}
	return objNode(fields...)
}

// ── printer ─────────────────────────────────────────────────────────────

// inline renders n onto a single line when it is eligible to stay on one line.
// An object holding an array of objects (such as backup or a backup folder with
// excludes) stays multi-line; a multi-item array of objects stays multi-line
// unless every element is a single-key object (such as discovery).
func inline(n jsonNode, root bool) (string, bool) {
	switch {
	case n.obj != nil:
		if len(n.obj) == 0 {
			return "{}", true
		}
		if root {
			return "", false
		}
		var b strings.Builder
		b.WriteString("{ ")
		for i, f := range n.obj {
			if hasObjectArray(f.val) {
				return "", false
			}
			s, ok := inline(f.val, false)
			if !ok {
				return "", false
			}
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(strNode(f.key).raw)
			b.WriteString(": ")
			b.WriteString(s)
		}
		b.WriteString(" }")
		return b.String(), true

	case n.array != nil:
		if len(n.array) == 0 {
			return "[]", true
		}
		if !arrayCanInline(n.array) {
			return "", false
		}
		var b strings.Builder
		b.WriteByte('[')
		for i, item := range n.array {
			s, ok := inline(item, false)
			if !ok {
				return "", false
			}
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(s)
		}
		b.WriteByte(']')
		return b.String(), true

	default:
		return n.raw, true
	}
}

func hasObjectArray(n jsonNode) bool {
	if n.array == nil {
		return false
	}
	for _, item := range n.array {
		if item.obj != nil || item.array != nil {
			return true
		}
	}
	return false
}

func arrayCanInline(items []jsonNode) bool {
	hasComposite := false
	for _, item := range items {
		if item.obj != nil || item.array != nil {
			hasComposite = true
			break
		}
	}
	if !hasComposite || len(items) == 1 {
		return true
	}
	// Multiple single-key objects (e.g. discovery protocols) stay compact.
	for _, item := range items {
		if item.obj == nil || len(item.obj) > 1 {
			return false
		}
	}
	return true
}

// writeNode writes n to buf at indent level (2 spaces per level). prefixWidth
// is the rune width of any `"key": ` prefix already written on the current
// line; hasComma reserves one column for a trailing comma on this line.
func writeNode(buf *bytes.Buffer, n jsonNode, indent, prefixWidth int, hasComma, root bool) {
	commaWidth := 0
	if hasComma {
		commaWidth = 1
	}
	if s, ok := inline(n, root); ok {
		if indent*2+prefixWidth+utf8.RuneCountInString(s)+commaWidth <= formatMaxWidth {
			buf.WriteString(s)
			return
		}
	}
	switch {
	case n.obj != nil:
		buf.WriteString("{\n")
		for i, f := range n.obj {
			writeIndent(buf, indent+1)
			key := strNode(f.key).raw
			buf.WriteString(key)
			buf.WriteString(": ")
			last := i == len(n.obj)-1
			writeNode(buf, f.val, indent+1, utf8.RuneCountInString(key)+2, !last, false)
			if !last {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		writeIndent(buf, indent)
		buf.WriteByte('}')

	case n.array != nil:
		buf.WriteString("[\n")
		for i, item := range n.array {
			writeIndent(buf, indent+1)
			last := i == len(n.array)-1
			writeNode(buf, item, indent+1, 0, !last, false)
			if !last {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		writeIndent(buf, indent)
		buf.WriteByte(']')

	default:
		buf.WriteString(n.raw)
	}
}

func writeIndent(buf *bytes.Buffer, indent int) {
	for range indent {
		buf.WriteString("  ")
	}
}

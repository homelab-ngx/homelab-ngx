package stacks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var minorRE = regexp.MustCompile(`^1\.(0|[1-9][0-9]*)$`)

// The schema names exactly the fields the version 1.x Go types decode, and
// every property carries x-since (1.0, 1.1, …), so a field added to
// v1Manifest or to a grant kind without the schema (or the other way round)
// fails here.
func TestManifestSchemaMatchesTheTypes(t *testing.T) {
	t.Parallel()
	var root map[string]any
	if err := json.Unmarshal(ManifestSchema, &root); err != nil {
		t.Fatal(err)
	}
	if minor, _ := root["x-minor"].(string); !minorRE.MatchString(minor) {
		t.Errorf("root x-minor = %q, want 1.N", minor)
	}
	defs := root["definitions"].(map[string]any)
	props := func(node any) map[string]any { return node.(map[string]any)["properties"].(map[string]any) }
	health := props(root)["health"]
	backupFolder := defs["backupFolder"]

	checkStruct := func(rt reflect.Type, node map[string]any) {
		var fields []string
		for i := range rt.NumField() {
			name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
			if name != "" && name != "-" {
				fields = append(fields, name)
			}
		}
		p := props(node)
		var schema []string
		for k, raw := range p {
			schema = append(schema, k)
			prop, _ := raw.(map[string]any)
			if since, _ := prop["x-since"].(string); !minorRE.MatchString(since) {
				t.Errorf("%s.%s: x-since = %q, want 1.N", rt.Name(), k, since)
			}
		}
		slices.Sort(fields)
		slices.Sort(schema)
		if !slices.Equal(fields, schema) {
			t.Errorf("%s: the type decodes %v, the schema names %v", rt.Name(), fields, schema)
		}
		if node["additionalProperties"] != false {
			t.Errorf("%s: the schema allows unknown fields; keep it strict for editors", rt.Name())
		}
	}

	nonGrantCases := []struct {
		typ  any
		node any
	}{
		{v1Manifest{}, root},
		{v1Variable{}, defs["variable"]},
		{v1Health{}, health},
		{v1HTTPProbe{}, props(health)["http"]},
		{v1Backup{}, props(root)["backup"]},
		{v1BackupDir{}, backupFolder},
		{v1BackupIgnore{}, props(backupFolder)["exclude"].(map[string]any)["items"]},
		{v1AddedFoldersHint{}, props(root)["added_folders"]},
		{v1ServiceMeta{}, defs["service"]},
	}
	for _, c := range nonGrantCases {
		checkStruct(reflect.TypeOf(c.typ), c.node.(map[string]any))
	}

	// Walk every declared grant kind against definitions.grants and its item definition.
	grantsDef := defs["grants"].(map[string]any)
	if grantsDef["additionalProperties"] != false {
		t.Errorf("grants: the schema allows unknown fields; keep it strict for editors")
	}
	grantsProps := props(grantsDef)
	var declaredKeys, schemaKeys []string
	for k, raw := range grantsProps {
		schemaKeys = append(schemaKeys, k)
		prop, _ := raw.(map[string]any)
		if since, _ := prop["x-since"].(string); !minorRE.MatchString(since) {
			t.Errorf("grants.%s: x-since = %q, want 1.N", k, since)
		}
	}
	for _, spec := range grantKindsInOrder() {
		if spec.SchemaCustom != nil {
			for _, msg := range spec.SchemaCustom(root, defs) {
				t.Error(msg)
			}
		}
		if spec.JSONKey == "" {
			continue
		}
		declaredKeys = append(declaredKeys, spec.JSONKey)
		prop, ok := grantsProps[spec.JSONKey].(map[string]any)
		if !ok {
			t.Errorf("grant kind %q: grants.%s missing from schema", spec.Kind, spec.JSONKey)
			continue
		}
		if spec.SchemaType != "" {
			if got, _ := prop["type"].(string); got != spec.SchemaType {
				t.Errorf("grants.%s: schema type = %q, want %q", spec.JSONKey, got, spec.SchemaType)
			}
		}
		target := prop
		if spec.WireType != nil {
			items, _ := prop["items"].(map[string]any)
			ref, _ := items["$ref"].(string)
			defName, ok := strings.CutPrefix(ref, "#/definitions/")
			if !ok {
				t.Errorf("grants.%s: items.$ref = %q, want #/definitions/...", spec.JSONKey, ref)
				continue
			}
			itemDef, ok := defs[defName].(map[string]any)
			if !ok {
				t.Errorf("grants.%s: definition %q missing from schema", spec.JSONKey, defName)
				continue
			}
			checkStruct(spec.WireType, itemDef)
			target = itemDef
		}
		for _, chk := range spec.SchemaChecks {
			node := target
			label := "grants." + spec.JSONKey
			if chk.Property != "" {
				label += "." + chk.Property
				tp, _ := target["properties"].(map[string]any)
				sub, ok := tp[chk.Property].(map[string]any)
				if !ok {
					t.Errorf("%s: property missing from schema", label)
					continue
				}
				node = sub
			}
			checkSchemaProp(t, label, node, defs, chk)
		}
	}
	slices.Sort(declaredKeys)
	slices.Sort(schemaKeys)
	if !slices.Equal(declaredKeys, schemaKeys) {
		t.Errorf("grants: declared kinds decode %v, the schema names %v", declaredKeys, schemaKeys)
	}
}

func resolveSchemaRef(node, defs map[string]any) map[string]any {
	if ref, ok := node["$ref"].(string); ok {
		if defName, ok := strings.CutPrefix(ref, "#/definitions/"); ok {
			if target, ok := defs[defName].(map[string]any); ok {
				return target
			}
		}
	}
	return node
}

func checkSchemaProp(t *testing.T, label string, node, defs map[string]any, chk schemaPropCheck) {
	t.Helper()
	node = resolveSchemaRef(node, defs)
	if chk.Pattern != "" {
		if got, _ := node["pattern"].(string); got != chk.Pattern {
			t.Errorf("%s: schema pattern = %q, want %q", label, got, chk.Pattern)
		}
	}
	if len(chk.Enum) > 0 {
		got := schemaStringSlice(node["enum"])
		want := slices.Clone(chk.Enum)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: schema enum = %v, want %v", label, got, want)
		}
	}
	if len(chk.ItemEnum) > 0 {
		items, _ := node["items"].(map[string]any)
		items = resolveSchemaRef(items, defs)
		got := schemaStringSlice(items["enum"])
		want := slices.Clone(chk.ItemEnum)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s.items: schema enum = %v, want %v", label, got, want)
		}
	}
	if len(chk.NotIntEnum) > 0 {
		notNode, _ := node["not"].(map[string]any)
		if notNode == nil {
			if allOf, ok := node["allOf"].([]any); ok {
				for _, elem := range allOf {
					if em, ok := elem.(map[string]any); ok {
						if n, ok := em["not"].(map[string]any); ok {
							notNode = n
							break
						}
					}
				}
			}
		}
		got := schemaIntSlice(notNode["enum"])
		want := slices.Clone(chk.NotIntEnum)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s.not.enum: schema = %v, want %v", label, got, want)
		}
	}
	if chk.MaxLength > 0 {
		if got, _ := node["maxLength"].(float64); int(got) != chk.MaxLength {
			t.Errorf("%s: schema maxLength = %v, want %d", label, node["maxLength"], chk.MaxLength)
		}
	}
	if chk.ItemMaxLength > 0 {
		items, _ := node["items"].(map[string]any)
		items = resolveSchemaRef(items, defs)
		if got, _ := items["maxLength"].(float64); int(got) != chk.ItemMaxLength {
			t.Errorf("%s.items: schema maxLength = %v, want %d", label, items["maxLength"], chk.ItemMaxLength)
		}
	}
}

func schemaStringSlice(raw any) []string {
	arr, _ := raw.([]any)
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func schemaIntSlice(raw any) []int {
	arr, _ := raw.([]any)
	out := make([]int, 0, len(arr))
	for _, v := range arr {
		if f, ok := v.(float64); ok {
			out = append(out, int(f))
		}
	}
	return out
}

func parseMinor(s string) (int, bool) {
	m := minorRE.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// checkSchemaCompat compares a current version 1.x schema against a previously
// released copy. Within version 1.x, no property may disappear, no existing
// object may newly require a field, no enum or numeric/length bound may be
// narrowed, no pattern or const may tighten, and every property must carry
// x-since (preserved for existing properties, strictly newer for added ones).
func checkSchemaCompat(prev, curr map[string]any) []string {
	var errs []string
	add := func(path, msg string, args ...any) {
		errs = append(errs, fmt.Sprintf("%s: "+msg, append([]any{path}, args...)...))
	}

	prevMinorStr, _ := prev["x-minor"].(string)
	currMinorStr, _ := curr["x-minor"].(string)
	prevMinor, okPrev := parseMinor(prevMinorStr)
	currMinor, okCurr := parseMinor(currMinorStr)
	if !okPrev || !okCurr {
		add("$", "x-minor must match 1.N (prev=%q curr=%q)", prevMinorStr, currMinorStr)
	} else if currMinor < prevMinor {
		add("$", "x-minor moved backwards from %s to %s", prevMinorStr, currMinorStr)
	}

	var walk func(path string, p, c map[string]any)
	walk = func(path string, p, c map[string]any) {
		if pv, has := p["const"]; has {
			if cv, ok := c["const"]; !ok || !reflect.DeepEqual(pv, cv) {
				add(path, "const changed from %v to %v", pv, cv)
			}
		}
		if pt, has := p["type"]; has {
			if ct, ok := c["type"]; !ok || !reflect.DeepEqual(pt, ct) {
				add(path, "type changed from %v to %v", pt, ct)
			}
		}
		if pe, ok := p["enum"].([]any); ok {
			ce, ok := c["enum"].([]any)
			if !ok {
				add(path, "enum removed")
			} else {
				for _, v := range pe {
					if !slices.ContainsFunc(ce, func(x any) bool { return reflect.DeepEqual(x, v) }) {
						add(path, "enum value %v was removed", v)
					}
				}
			}
		}
		if pp, ok := p["pattern"].(string); ok && pp != "" {
			cp, _ := c["pattern"].(string)
			// Removing a pattern loosens validation; replacing it requires
			// proving subset semantics, so refuse a changed pattern.
			if cp != "" && cp != pp {
				add(path, "pattern changed from %q to %q", pp, cp)
			}
		}
		// Lower bounds may only decrease (or be removed); upper bounds may only increase (or be removed).
		for _, k := range []string{"minLength", "minimum", "minItems"} {
			if pv, ok := p[k].(float64); ok {
				if cv, ok := c[k].(float64); ok && cv > pv {
					add(path, "%s tightened from %v to %v", k, pv, cv)
				}
			} else if _, ok := c[k]; ok {
				add(path, "%s newly added (%v)", k, c[k])
			}
		}
		for _, k := range []string{"maxLength", "maximum", "maxItems"} {
			if pv, ok := p[k].(float64); ok {
				if cv, ok := c[k].(float64); ok && cv < pv {
					add(path, "%s tightened from %v to %v", k, pv, cv)
				}
			} else if _, ok := c[k]; ok {
				add(path, "%s newly added (%v)", k, c[k])
			}
		}

		// Required fields: nothing newly required on an existing object.
		prevReq := map[string]bool{}
		if pr, ok := p["required"].([]any); ok {
			for _, r := range pr {
				if s, ok := r.(string); ok {
					prevReq[s] = true
				}
			}
		}
		if cr, ok := c["required"].([]any); ok {
			for _, r := range cr {
				if s, ok := r.(string); ok && !prevReq[s] {
					add(path, "field %q became newly required", s)
				}
			}
		}

		// Properties: no property removed, x-since preserved on existing and > prevMinor on new.
		if pProps, ok := p["properties"].(map[string]any); ok {
			cProps, ok := c["properties"].(map[string]any)
			if !ok {
				add(path, "properties removed")
			} else {
				for name, pRaw := range pProps {
					cRaw, exists := cProps[name]
					if !exists {
						add(path, "property %q was removed", name)
						continue
					}
					pm, _ := pRaw.(map[string]any)
					cm, _ := cRaw.(map[string]any)
					ps, _ := pm["x-since"].(string)
					cs, _ := cm["x-since"].(string)
					if ps != cs {
						add(path+"."+name, "x-since changed from %q to %q", ps, cs)
					}
					walk(path+"."+name, pm, cm)
				}
				for name, cRaw := range cProps {
					if _, existed := pProps[name]; existed {
						continue
					}
					cm, _ := cRaw.(map[string]any)
					cs, _ := cm["x-since"].(string)
					n, ok := parseMinor(cs)
					if !ok {
						add(path+"."+name, "new property lacks valid x-since (got %q)", cs)
					} else if okPrev && n <= prevMinor {
						add(path+"."+name, "new property has x-since %s, must be newer than %s", cs, prevMinorStr)
					}
				}
			}
		}

		if pItems, ok := p["items"].(map[string]any); ok {
			if cItems, ok := c["items"].(map[string]any); ok {
				walk(path+"[]", pItems, cItems)
			}
		}
	}

	walk("$", prev, curr)

	if pDefs, ok := prev["definitions"].(map[string]any); ok {
		cDefs, ok := curr["definitions"].(map[string]any)
		if !ok {
			add("$.definitions", "definitions removed")
		} else {
			for name, pRaw := range pDefs {
				cRaw, exists := cDefs[name]
				if !exists {
					add("$.definitions", "definition %q was removed", name)
					continue
				}
				pm, _ := pRaw.(map[string]any)
				cm, _ := cRaw.(map[string]any)
				walk("$.definitions."+name, pm, cm)
			}
		}
	}

	return errs
}

func TestManifestSchemaCompatibility(t *testing.T) {
	t.Parallel()
	var curr map[string]any
	if err := json.Unmarshal(ManifestSchema, &curr); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join("testdata", "schemas")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var latestPath string
	latestMinor := -1
	type snapshot struct {
		path  string
		minor int
	}
	var snaps []snapshot
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		minor, ok := parseMinor(strings.TrimSuffix(name, ".json"))
		if !ok {
			continue
		}
		p := filepath.Join(dir, name)
		snaps = append(snaps, snapshot{path: p, minor: minor})
		if minor > latestMinor {
			latestMinor = minor
			latestPath = p
		}
	}
	if latestPath == "" {
		t.Fatalf("no released schema copies in %s", dir)
	}

	var prev map[string]any
	for _, s := range snaps {
		raw, err := os.ReadFile(s.path)
		if err != nil {
			t.Fatal(err)
		}
		var snap map[string]any
		if err := json.Unmarshal(raw, &snap); err != nil {
			t.Fatal(err)
		}
		if errs := checkSchemaCompat(snap, curr); len(errs) > 0 {
			t.Fatalf("schema is incompatible with %s:\n%s", s.path, strings.Join(errs, "\n"))
		}
		if s.path == latestPath {
			prev = snap
		}
	}

	// Verify the compatibility checker catches every forbidden change and
	// accepts an additive minor field.
	clone := func(src map[string]any) map[string]any {
		b, _ := json.Marshal(src)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out
	}
	latestMinorStr := fmt.Sprintf("1.%d", latestMinor)
	nextMinorStr := fmt.Sprintf("1.%d", latestMinor+1)

	t.Run("additive optional field in next minor passes", func(t *testing.T) {
		next := clone(prev)
		next["x-minor"] = nextMinorStr
		props := next["properties"].(map[string]any)
		props["homepage"] = map[string]any{"type": "string", "x-since": nextMinorStr}
		if errs := checkSchemaCompat(prev, next); len(errs) > 0 {
			t.Errorf("additive change failed: %v", errs)
		}
	})

	t.Run("removed property fails", func(t *testing.T) {
		next := clone(prev)
		delete(next["properties"].(map[string]any), "icon")
		if errs := checkSchemaCompat(prev, next); len(errs) == 0 {
			t.Error("expected error for removed property")
		}
	})

	t.Run("newly required field fails", func(t *testing.T) {
		next := clone(prev)
		next["required"] = append(next["required"].([]any), "icon")
		if errs := checkSchemaCompat(prev, next); len(errs) == 0 {
			t.Error("expected error for newly required field")
		}
	})

	t.Run("narrowed enum fails", func(t *testing.T) {
		next := clone(prev)
		disc := next["definitions"].(map[string]any)["discovery"].(map[string]any)
		disc["properties"].(map[string]any)["protocol"].(map[string]any)["enum"] = []any{"ssdp", "wsd"}
		if errs := checkSchemaCompat(prev, next); len(errs) == 0 {
			t.Error("expected error for narrowed enum")
		}
	})

	t.Run("tightened maxLength fails", func(t *testing.T) {
		next := clone(prev)
		svc := next["definitions"].(map[string]any)["service"].(map[string]any)
		svc["properties"].(map[string]any)["label"].(map[string]any)["maxLength"] = float64(20)
		if errs := checkSchemaCompat(prev, next); len(errs) == 0 {
			t.Error("expected error for tightened maxLength")
		}
	})

	t.Run("changed pattern fails", func(t *testing.T) {
		next := clone(prev)
		next["properties"].(map[string]any)["name"].(map[string]any)["pattern"] = "^[a-z]{1,10}$"
		if errs := checkSchemaCompat(prev, next); len(errs) == 0 {
			t.Error("expected error for changed pattern")
		}
	})

	t.Run("new field with stale x-since fails", func(t *testing.T) {
		next := clone(prev)
		next["x-minor"] = nextMinorStr
		next["properties"].(map[string]any)["homepage"] = map[string]any{"type": "string", "x-since": latestMinorStr}
		if errs := checkSchemaCompat(prev, next); len(errs) == 0 {
			t.Error("expected error for stale x-since")
		}
	})
}

package marketplace

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestParseIndexValid(t *testing.T) {
	t.Parallel()
	raw := `{
		"$schema": "https://homelab-ngx.com/schema/marketplace-1.json",
		"version": "1.0",
		"stacks": [
			{
				"source": "github:homelab-ngx/stack-arr",
				"name": "arr",
				"version": "1.1",
				"description": "The arr apps for TV, films and music, with Usenet and indexers.",
				"icon": "sonarr",
				"services": [
					{
						"unit": "sonarr.service",
						"label": "Sonarr",
						"description": "Smart PVR for newsgroup and bittorrent users.",
						"upstream": "https://sonarr.tv",
						"icon": "sonarr"
					},
					{
						"unit": "postgresql.service",
						"label": "PostgreSQL",
						"upstream": "https://www.postgresql.org",
						"icon": "postgresql"
					}
				]
			},
			{
				"source": "github:example/stack-branch/release/v1",
				"name": "branch-stack",
				"version": "1.0"
			},
			{
				"source": "git+https://codeberg.org/example/stack-foo.git?ref=main",
				"name": "foo",
				"version": "1.2",
				"services": [
					{
						"unit": "foo.service",
						"upstream": "https://example.org:8443/docs/@team?tab=1#top"
					}
				]
			},
			{
				"source": "git+ssh://git@example.org/org/private-stack.git",
				"name": "private-stack",
				"version": "2.0",
				"services": []
			}
		]
	}`

	idx, skipped, err := ParseIndex([]byte(raw))
	if err != nil {
		t.Fatalf("ParseIndex returned unexpected error: %v", err)
	}
	if skipped != 0 {
		t.Fatalf("skipped = %d, want 0", skipped)
	}
	if idx.Version != "1.0" {
		t.Errorf("Version = %q, want %q", idx.Version, "1.0")
	}
	if len(idx.Stacks) != 4 {
		t.Fatalf("len(Stacks) = %d, want 4", len(idx.Stacks))
	}
	arr := idx.Stacks[0]
	if arr.Source != "github:homelab-ngx/stack-arr" || arr.Name != "arr" || arr.Version != "1.1" {
		t.Errorf("stack[0] = %+v", arr)
	}
	if arr.Description != "The arr apps for TV, films and music, with Usenet and indexers." || arr.Icon != "sonarr" {
		t.Errorf("stack[0] metadata = %+v", arr)
	}
	if len(arr.Services) != 2 {
		t.Fatalf("len(stack[0].Services) = %d, want 2", len(arr.Services))
	}
	if arr.Services[0] != (IndexService{
		Unit:        "sonarr.service",
		Label:       "Sonarr",
		Description: "Smart PVR for newsgroup and bittorrent users.",
		Upstream:    "https://sonarr.tv",
		Icon:        "sonarr",
	}) {
		t.Errorf("stack[0].Services[0] = %+v", arr.Services[0])
	}
	if arr.Services[1].Description != "" {
		t.Errorf("support service description = %q, want empty", arr.Services[1].Description)
	}
	if idx.Stacks[3].Services != nil {
		t.Errorf("empty services should normalize to nil, got %+v", idx.Stacks[3].Services)
	}
}

func TestParseIndexUnknownFieldsAndNewerMinor(t *testing.T) {
	t.Parallel()
	raw := `{
		"$schema": "https://homelab-ngx.com/schema/marketplace-1.json",
		"version": "1.4",
		"name": "ignored-top-level-name",
		"label": "ignored-top-level-label",
		"future_top": {"nested": [1, 2, 3]},
		"stacks": [
			{
				"source": "github:example/stack-one",
				"name": "one",
				"version": "1.1",
				"tags": ["media", "video"],
				"services": [
					{
						"unit": "one.service",
						"label": "One",
						"package": "one",
						"future_service_field": true
					}
				]
			}
		]
	}`

	idx, skipped, err := ParseIndex([]byte(raw))
	if err != nil {
		t.Fatalf("ParseIndex returned unexpected error: %v", err)
	}
	if skipped != 0 {
		t.Fatalf("skipped = %d, want 0", skipped)
	}
	if idx.Version != "1.4" {
		t.Errorf("Version = %q, want %q", idx.Version, "1.4")
	}
	if len(idx.Stacks) != 1 || idx.Stacks[0].Name != "one" || len(idx.Stacks[0].Services) != 1 {
		t.Fatalf("unexpected parsed index: %+v", idx)
	}
}

func TestParseIndexEmptyStacks(t *testing.T) {
	t.Parallel()
	idx, skipped, err := ParseIndex([]byte(`{"version":"1.0","stacks":[]}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if skipped != 0 {
		t.Errorf("skipped = %d, want 0", skipped)
	}
	if idx.Stacks == nil || len(idx.Stacks) != 0 {
		t.Errorf("Stacks = %#v, want empty non-nil slice", idx.Stacks)
	}
}

func TestParseIndexExactLimits(t *testing.T) {
	t.Parallel()

	// Exact MaxIndexSize (2 MiB) passes.
	prefix := []byte(`{"version":"1.0","stacks":[]}`)
	padded := append(prefix, bytes.Repeat([]byte(" "), MaxIndexSize-len(prefix))...)
	if _, _, err := ParseIndex(padded); err != nil {
		t.Fatalf("exact MaxIndexSize refused: %v", err)
	}

	// Exact MaxStacks (1000) passes.
	var sb strings.Builder
	sb.WriteString(`{"version":"1.0","stacks":[`)
	for i := range MaxStacks {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"source":"github:example/s-%d","name":"s-%d","version":"1.0"}`, i, i)
	}
	sb.WriteString(`]}`)
	idx, skipped, err := ParseIndex([]byte(sb.String()))
	if err != nil {
		t.Fatalf("exact MaxStacks refused: %v", err)
	}
	if skipped != 0 || len(idx.Stacks) != MaxStacks {
		t.Fatalf("got %d stacks (skipped %d), want %d (skipped 0)", len(idx.Stacks), skipped, MaxStacks)
	}

	// Exact MaxServices (64) and exact string byte limits pass.
	services := make([]IndexService, MaxServices)
	for i := range MaxServices {
		services[i] = IndexService{
			Unit:        fmt.Sprintf("svc-%02d.service", i),
			Label:       strings.Repeat("a", MaxServiceLabel),
			Description: strings.Repeat("b", MaxDescription),
			Upstream:    "https://example.org/" + strings.Repeat("c", MaxUpstream-len("https://example.org/")),
			Icon:        strings.Repeat("d", 64),
		}
	}
	entry := Index{
		Version: "1.0",
		Stacks: []IndexStack{{
			Source:      "github:example/full",
			Name:        strings.Repeat("a", 32),
			Version:     "1.1",
			Description: strings.Repeat("e", MaxDescription),
			Icon:        strings.Repeat("f", 64),
			Services:    services,
		}},
	}
	b, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	got, skipped, err := ParseIndex(b)
	if err != nil {
		t.Fatalf("exact entry limits refused: %v", err)
	}
	if skipped != 0 || len(got.Stacks) != 1 || len(got.Stacks[0].Services) != MaxServices {
		t.Fatalf("got %d stacks (skipped %d), want 1 with %d services", len(got.Stacks), skipped, MaxServices)
	}
}

func TestParseIndexStructuralRefusals(t *testing.T) {
	t.Parallel()

	oversize := append([]byte(`{"version":"1.0","stacks":[]}`), bytes.Repeat([]byte(" "), MaxIndexSize)...)

	var tooManyStacks strings.Builder
	tooManyStacks.WriteString(`{"version":"1.0","stacks":[`)
	for i := range MaxStacks + 1 {
		if i > 0 {
			tooManyStacks.WriteByte(',')
		}
		fmt.Fprintf(&tooManyStacks, `{"source":"github:example/s-%d","name":"s-%d","version":"1.0"}`, i, i)
	}
	tooManyStacks.WriteString(`]}`)

	cases := []struct {
		name string
		data []byte
	}{
		{name: "empty", data: []byte("")},
		{name: "whitespace only", data: []byte("   \n\t  ")},
		{name: "not JSON", data: []byte("not json")},
		{name: "truncated JSON", data: []byte(`{"version":"1.0","stacks":[`)},
		{name: "trailing JSON value", data: []byte(`{"version":"1.0","stacks":[]} {}`)},
		{name: "root null", data: []byte(`null`)},
		{name: "root array", data: []byte(`[]`)},
		{name: "root string", data: []byte(`"1.0"`)},
		{name: "root number", data: []byte(`42`)},
		{name: "over 2 MiB", data: oversize},
		{name: "missing version", data: []byte(`{"stacks":[]}`)},
		{name: "null version", data: []byte(`{"version":null,"stacks":[]}`)},
		{name: "numeric version", data: []byte(`{"version":1,"stacks":[]}`)},
		{name: "float version", data: []byte(`{"version":1.0,"stacks":[]}`)},
		{name: "version without minor", data: []byte(`{"version":"1","stacks":[]}`)},
		{name: "version with v prefix", data: []byte(`{"version":"v1.0","stacks":[]}`)},
		{name: "version with patch", data: []byte(`{"version":"1.0.0","stacks":[]}`)},
		{name: "version with leading zero", data: []byte(`{"version":"01.0","stacks":[]}`)},
		{name: "major version 0", data: []byte(`{"version":"0.9","stacks":[]}`)},
		{name: "major version 2", data: []byte(`{"version":"2.0","stacks":[]}`)},
		{name: "missing stacks", data: []byte(`{"version":"1.0"}`)},
		{name: "null stacks", data: []byte(`{"version":"1.0","stacks":null}`)},
		{name: "stacks object", data: []byte(`{"version":"1.0","stacks":{}}`)},
		{name: "stacks string", data: []byte(`{"version":"1.0","stacks":"none"}`)},
		{name: "stacks number", data: []byte(`{"version":"1.0","stacks":1}`)},
		{name: "over 1000 stacks", data: []byte(tooManyStacks.String())},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := ParseIndex(tc.data); err == nil {
				t.Errorf("ParseIndex(%s) succeeded, want structural error", tc.name)
			}
		})
	}
}

func TestParseIndexDroppedEntries(t *testing.T) {
	t.Parallel()

	good := `{"source":"github:example/good","name":"good","version":"1.0"}`

	makeServices := func(n int) string {
		var sb strings.Builder
		sb.WriteByte('[')
		for i := range n {
			if i > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, `{"unit":"svc-%d.service"}`, i)
		}
		sb.WriteByte(']')
		return sb.String()
	}

	// 101 two-byte UTF-8 characters = 202 bytes (> 200 byte limit, <= 200 runes).
	utf8Over200 := strings.Repeat("é", 101)
	utf8Over40 := strings.Repeat("é", 21) // 42 bytes

	cases := []struct {
		name  string
		entry string
	}{
		{name: "null entry", entry: `null`},
		{name: "number entry", entry: `123`},
		{name: "string entry", entry: `"bad"`},
		{name: "array entry", entry: `[]`},
		{name: "wrong field type name", entry: `{"source":"github:example/a","name":123,"version":"1.0"}`},
		{name: "wrong field type services", entry: `{"source":"github:example/a","name":"a","version":"1.0","services":"nope"}`},
		{name: "missing source", entry: `{"name":"a","version":"1.0"}`},
		{name: "plain https source", entry: `{"source":"https://github.com/example/a","name":"a","version":"1.0"}`},
		{name: "invalid source chars", entry: `{"source":"github:example/a b","name":"a","version":"1.0"}`},
		{name: "git+file source refused", entry: `{"source":"git+file:///tmp/repo","name":"a","version":"1.0"}`},
		{name: "missing name", entry: `{"source":"github:example/a","version":"1.0"}`},
		{name: "uppercase name", entry: `{"source":"github:example/a","name":"App","version":"1.0"}`},
		{name: "name over 32 bytes", entry: fmt.Sprintf(`{"source":"github:example/a","name":%q,"version":"1.0"}`, strings.Repeat("a", 33))},
		{name: "missing manifest version", entry: `{"source":"github:example/a","name":"a"}`},
		{name: "invalid manifest version", entry: `{"source":"github:example/a","name":"a","version":"v1.0"}`},
		{name: "zero major manifest version", entry: `{"source":"github:example/a","name":"a","version":"0.1"}`},
		{name: "stack description over 200 bytes ASCII", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.1","description":%q}`, strings.Repeat("x", 201))},
		{name: "stack description over 200 bytes UTF-8", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.1","description":%q}`, utf8Over200)},
		{name: "stack description blank", entry: `{"source":"github:example/a","name":"a","version":"1.1","description":"   "}`},
		{name: "stack description newline", entry: `{"source":"github:example/a","name":"a","version":"1.1","description":"line 1\nline 2"}`},
		{name: "stack description tab", entry: `{"source":"github:example/a","name":"a","version":"1.1","description":"a\tb"}`},
		{name: "stack description NUL", entry: `{"source":"github:example/a","name":"a","version":"1.1","description":"a\u0000b"}`},
		{name: "stack description DEL", entry: `{"source":"github:example/a","name":"a","version":"1.1","description":"a\u007fb"}`},
		{name: "stack description C1 control", entry: `{"source":"github:example/a","name":"a","version":"1.1","description":"a\u0085b"}`},
		{name: "stack description line separator", entry: `{"source":"github:example/a","name":"a","version":"1.1","description":"a\u2028b"}`},
		{name: "stack icon https URL", entry: `{"source":"github:example/a","name":"a","version":"1.0","icon":"https://example.org/a.svg"}`},
		{name: "stack icon repo file", entry: `{"source":"github:example/a","name":"a","version":"1.0","icon":"icons/a.svg"}`},
		{name: "stack icon uppercase", entry: `{"source":"github:example/a","name":"a","version":"1.0","icon":"Sonarr"}`},
		{name: "stack icon underscore", entry: `{"source":"github:example/a","name":"a","version":"1.0","icon":"my_icon"}`},
		{name: "stack icon over 64 bytes", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.0","icon":%q}`, strings.Repeat("a", 65))},
		{name: "over 64 services", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.0","services":%s}`, makeServices(MaxServices+1))},
		{name: "service missing unit", entry: `{"source":"github:example/a","name":"a","version":"1.0","services":[{"label":"A"}]}`},
		{name: "service unit without .service", entry: `{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"app.timer"}]}`},
		{name: "service unit over 255 bytes", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":%q}]}`, strings.Repeat("a", 250)+".service")},
		{name: "duplicate service unit", entry: `{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"a.service"},{"unit":"a.service"}]}`},
		{name: "service label over 40 bytes ASCII", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"a.service","label":%q}]}`, strings.Repeat("a", 41))},
		{name: "service label over 40 bytes UTF-8", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"a.service","label":%q}]}`, utf8Over40)},
		{name: "service label control char", entry: `{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"a.service","label":"App\nName"}]}`},
		{name: "service label blank", entry: `{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"a.service","label":"  "}]}`},
		{name: "service description over 200 bytes", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","description":%q}]}`, strings.Repeat("x", 201))},
		{name: "service description control char", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","description":"hi\u001b[31m"}]}`},
		{name: "service description blank", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","description":" "}]}`},
		{name: "service upstream http", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","upstream":"http://example.org"}]}`},
		{name: "service upstream javascript", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","upstream":"javascript:alert(1)"}]}`},
		{name: "service upstream user info", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","upstream":"https://user@example.org"}]}`},
		{name: "service upstream user and pass", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","upstream":"https://user:pass@example.org"}]}`},
		{name: "service upstream empty user info", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","upstream":"https://@example.org"}]}`},
		{name: "service upstream missing host", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","upstream":"https://"}]}`},
		{name: "service upstream spaces", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","upstream":"https://example.org/a b"}]}`},
		{name: "service upstream control char", entry: `{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","upstream":"https://example.org/\n"}]}`},
		{name: "service upstream over 200 bytes", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.1","services":[{"unit":"a.service","upstream":%q}]}`, "https://example.org/"+strings.Repeat("a", 200))},
		{name: "service icon https URL", entry: `{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"a.service","icon":"https://example.org/a.svg"}]}`},
		{name: "service icon repo file", entry: `{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"a.service","icon":"icons/a.svg"}]}`},
		{name: "service icon uppercase", entry: `{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"a.service","icon":"BadSlug"}]}`},
		{name: "service icon over 64 bytes", entry: fmt.Sprintf(`{"source":"github:example/a","name":"a","version":"1.0","services":[{"unit":"a.service","icon":%q}]}`, strings.Repeat("a", 65))},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := fmt.Sprintf(`{"version":"1.0","stacks":[%s,%s]}`, good, tc.entry)
			idx, skipped, err := ParseIndex([]byte(payload))
			if err != nil {
				t.Fatalf("ParseIndex(%s) returned structural error %v, want entry dropped", tc.name, err)
			}
			if skipped != 1 {
				t.Errorf("ParseIndex(%s) skipped = %d, want 1", tc.name, skipped)
			}
			if len(idx.Stacks) != 1 || idx.Stacks[0].Name != "good" {
				t.Errorf("ParseIndex(%s) stacks = %+v, want only good", tc.name, idx.Stacks)
			}
		})
	}
}

func TestIndexSchemaMatchesTheTypes(t *testing.T) {
	t.Parallel()
	minorRE := regexp.MustCompile(`^1\.(0|[1-9][0-9]*)$`)

	var root map[string]any
	if err := json.Unmarshal(IndexSchema, &root); err != nil {
		t.Fatal(err)
	}
	if minor, _ := root["x-minor"].(string); !minorRE.MatchString(minor) {
		t.Errorf("root x-minor = %q, want 1.N", minor)
	}
	if id, _ := root["$id"].(string); id != IndexSchemaURL {
		t.Errorf("root $id = %q, want %q", id, IndexSchemaURL)
	}

	defs := root["definitions"].(map[string]any)
	props := func(node map[string]any) map[string]any { return node["properties"].(map[string]any) }

	// Top level has $schema in addition to Index's fields, and must not have name or label.
	rootProps := props(root)
	if _, ok := rootProps["name"]; ok {
		t.Error("root schema must not define name")
	}
	if _, ok := rootProps["label"]; ok {
		t.Error("root schema must not define label")
	}

	checkStruct := func(rt reflect.Type, node map[string]any, extraAllowed ...string) {
		var fields []string
		for i := range rt.NumField() {
			name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
			if name != "" && name != "-" {
				fields = append(fields, name)
			}
		}
		fields = append(fields, extraAllowed...)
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
			t.Errorf("%s: Go type has %v, schema has %v", rt.Name(), fields, schema)
		}
		if node["additionalProperties"] != false {
			t.Errorf("%s: schema should set additionalProperties: false", rt.Name())
		}
	}

	checkStruct(reflect.TypeOf(Index{}), root, "$schema")
	checkStruct(reflect.TypeOf(IndexStack{}), defs["stack"].(map[string]any))
	checkStruct(reflect.TypeOf(IndexService{}), defs["service"].(map[string]any))

	// Service schema must not define package.
	svcProps := props(defs["service"].(map[string]any))
	if _, ok := svcProps["package"]; ok {
		t.Error("service schema must not define package")
	}
}

func TestFixtureIndexParses(t *testing.T) {
	t.Parallel()
	fixture := filepath.Join("..", "..", "..", "..", "scripts", "testdata", "marketplace-index", "homelab-marketplace.json")
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("read fixture index: %v", err)
	}
	// Fixture sources use git+file://__REPOS__/ for offline testing; rewrite to
	// github: and git+https:// references to verify ParseIndex accepts every
	// stack the generator writes.
	rewritten := bytes.ReplaceAll(data, []byte("git+file://__REPOS__/stack-branch?ref=release/v1"), []byte("git+https://example.org/example/stack-branch.git?ref=release/v1"))
	rewritten = bytes.ReplaceAll(rewritten, []byte("git+file://__REPOS__/"), []byte("github:example/"))

	idx, skipped, err := ParseIndex(rewritten)
	if err != nil {
		t.Fatalf("ParseIndex(fixture) failed: %v", err)
	}
	if skipped != 0 {
		t.Fatalf("ParseIndex(fixture) skipped = %d, want 0", skipped)
	}
	if len(idx.Stacks) != 4 {
		t.Fatalf("len(Stacks) = %d, want 4", len(idx.Stacks))
	}
}

package marketplace

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/source"
)

// testMarket is the marketplace the index tests read an index of.
var testMarket = func() source.Source {
	src, err := source.ParseStored("github:kim/market")
	if err != nil {
		panic(err)
	}
	return src
}()

// indexOf is a version 2.0 index listing the raw JSON entries.
func indexOf(entries ...string) string {
	return `{"version":"2.0","stacks":[` + strings.Join(entries, ",") + `]}`
}

// manyStacks is an index of n distinct stacks.
func manyStacks(n int) string {
	entries := make([]string, n)
	for i := range entries {
		entries[i] = fmt.Sprintf(`{"source":"github:example/s-%d"}`, i)
	}
	return indexOf(entries...)
}

func TestParseIndex(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		in      string
		want    []IndexEntry
		skipped int
		version string // "" is "2.0"
	}{
		{
			name: "valid index",
			in: `{
				"$schema": "https://homelab-ngx.com/schema/marketplace-2.json",
				"version": "2.0",
				"stacks": [
					{"source": "github:homelab-ngx/stack-arr"},
					{"source": "github:example/stack-branch/release/v1"},
					{"source": "git+https://codeberg.org/example/stack-foo.git?ref=main"}
				]
			}`,
			want: []IndexEntry{
				{Source: "github:homelab-ngx/stack-arr"},
				{Source: "github:example/stack-branch/release/v1"},
				{Source: "git+https://codeberg.org/example/stack-foo?ref=main"},
			},
		},
		{
			name: "featured",
			in:   indexOf(`{"source":"github:example/a","featured":true}`, `{"source":"github:example/b","featured":false}`),
			want: []IndexEntry{{Source: "github:example/a", Featured: true}, {Source: "github:example/b"}},
		},
		{
			name:    "a newer minor version",
			in:      `{"version":"2.7","stacks":[{"source":"github:example/a"}]}`,
			want:    []IndexEntry{{Source: "github:example/a"}},
			version: "2.7",
		},
		{
			name: "unknown fields ignored",
			in: `{"version":"2.0","generated":"2026-01-01","owner":{"name":"x"},"stacks":[
				{"source":"github:example/a","name":"a","services":[{"unit":"a.service"}],"tags":["x"],"featured":true}
			]}`,
			want: []IndexEntry{{Source: "github:example/a", Featured: true}},
		},
		{
			name: "path entries are folders of the marketplace's repo",
			in: indexOf(
				`{"path":"stacks/a","featured":true}`,
				`{"path":"stacks/b/"}`,
				`{"source":"github:kim/market?dir=stacks/c"}`,
				`{"source":"github:kim/market"}`,
			),
			want: []IndexEntry{
				{Source: "github:kim/market?dir=stacks/a", Featured: true},
				{Source: "github:kim/market?dir=stacks/b"},
				{Source: "github:kim/market?dir=stacks/c"},
				{Source: "github:kim/market"},
			},
		},
		{
			name: "sources with a folder",
			in: indexOf(
				`{"source":"github:example/a?dir=stacks/x"}`,
				`{"source":"github:example/a?dir=stacks/y"}`,
				`{"source":"github:example/a/dev?dir=stacks/z"}`,
				`{"source":"git+https://codeberg.org/x/y.git?ref=main&dir=one"}`,
				`{"source":"git+https://codeberg.org/x/y?dir=two&ref=main"}`,
				`{"source":"git+https://codeberg.org/x/y?dir=three"}`,
			),
			want: []IndexEntry{
				{Source: "github:example/a?dir=stacks/x"},
				{Source: "github:example/a?dir=stacks/y"},
				{Source: "github:example/a/dev?dir=stacks/z"},
				{Source: "git+https://codeberg.org/x/y?ref=main&dir=one"},
				{Source: "git+https://codeberg.org/x/y?ref=main&dir=two"},
				{Source: "git+https://codeberg.org/x/y?dir=three"},
			},
		},
		{
			name: "faulty path entries dropped",
			in: indexOf(
				`{"path":"stacks/a","source":"github:example/a"}`,
				`{"path":""}`,
				`{"path":"/stacks/a"}`,
				`{"path":"../a"}`,
				`{"path":"stacks/../a"}`,
				`{"path":"./a"}`,
				`{"path":"stacks//a"}`,
				`{"path":"a?b"}`,
				`{"path":42}`,
				`{"path":["a"]}`,
				`{"path":"stacks/ok"}`,
			),
			want:    []IndexEntry{{Source: "github:kim/market?dir=stacks/ok"}},
			skipped: 10,
		},
		{
			name: "a folder listed twice dropped",
			in: indexOf(
				`{"path":"stacks/a"}`,
				`{"source":"github:Kim/Market?dir=stacks/a"}`,
				`{"source":"github:kim/market/dev?dir=stacks/a"}`,
				`{"source":"git+https://codeberg.org/x/y?dir=a"}`,
				`{"source":"git+https://codeberg.org/x/y.git?dir=a/"}`,
			),
			want:    []IndexEntry{{Source: "github:kim/market?dir=stacks/a"}, {Source: "git+https://codeberg.org/x/y?dir=a"}},
			skipped: 3,
		},
		{
			name: "faulty folders in a source dropped",
			in: indexOf(
				`{"source":"github:example/a?dir=../b"}`,
				`{"source":"github:example/a?dir=/b"}`,
				`{"source":"github:example/a?dir="}`,
				`{"source":"github:example/a?ref=main"}`,
				`{"source":"git+https://codeberg.org/x/y?dir=a&dir=b"}`,
				`{"source":"git+ssh://git@codeberg.org/x/y?dir=a"}`,
			),
			want:    []IndexEntry{},
			skipped: 6,
		},
		{
			name: "non-public sources dropped",
			in: indexOf(
				`{"source":"git+ssh://git@example.org/org/private.git"}`,
				`{"source":"git+file:///srv/stacks/a"}`,
				`{"source":"git+https://example.org/org/public.git"}`,
			),
			want:    []IndexEntry{{Source: "git+https://example.org/org/public"}},
			skipped: 2,
		},
		{
			name: "duplicate repo dropped",
			in: indexOf(
				`{"source":"github:example/a"}`,
				`{"source":"github:Example/A","featured":true}`,
				`{"source":"github:example/a/dev"}`,
				`{"source":"git+https://codeberg.org/x/y"}`,
				`{"source":"git+https://CODEBERG.org/x/y.git?ref=main"}`,
			),
			want:    []IndexEntry{{Source: "github:example/a"}, {Source: "git+https://codeberg.org/x/y"}},
			skipped: 3,
		},
		{
			name: "faulty entries dropped",
			in: indexOf(
				`{}`,
				`{"source":null}`,
				`{"source":42}`,
				`{"source":""}`,
				`{"source":"https://github.com/example/a"}`,
				`{"source":"/srv/stacks/a"}`,
				`{"source":"github:example/a","featured":"yes"}`,
				`{"source":"github:example/b"}`,
			),
			want:    []IndexEntry{{Source: "github:example/b"}},
			skipped: 7,
		},
		{
			name:    "not-an-object entries skipped",
			in:      indexOf(`"github:example/a"`, `42`, `null`, `true`, `[]`, `["github:example/a"]`, `{"source":"github:example/a"}`),
			want:    []IndexEntry{{Source: "github:example/a"}},
			skipped: 6,
		},
		{
			name: "no stacks",
			in:   indexOf(),
			want: []IndexEntry{},
		},
		{
			name: "exactly MaxStacks",
			in:   manyStacks(MaxStacks),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idx, skipped, err := ParseIndex([]byte(tt.in), testMarket)
			if err != nil {
				t.Fatalf("ParseIndex: %v", err)
			}
			version := cmp.Or(tt.version, IndexVersion)
			if idx.Version != version {
				t.Errorf("version = %q, want %q", idx.Version, version)
			}
			if skipped != tt.skipped {
				t.Errorf("skipped = %d, want %d", skipped, tt.skipped)
			}
			if tt.want == nil {
				if len(idx.Stacks) != MaxStacks {
					t.Errorf("len(stacks) = %d, want %d", len(idx.Stacks), MaxStacks)
				}
				return
			}
			if idx.Stacks == nil || !reflect.DeepEqual(idx.Stacks, tt.want) {
				t.Errorf("stacks =\n%#v\nwant\n%#v", idx.Stacks, tt.want)
			}
		})
	}
}

func TestParseIndexPathOnABranch(t *testing.T) {
	t.Parallel()
	in := []byte(indexOf(`{"path":"stacks/a"}`, `{"source":"github:example/b"}`))
	for _, tt := range []struct {
		market string
		want   []IndexEntry
	}{
		{"github:kim/market/release", []IndexEntry{{Source: "github:kim/market/release?dir=stacks/a"}, {Source: "github:example/b"}}},
		{"git+https://codeberg.org/kim/market.git?ref=dev", []IndexEntry{{Source: "git+https://codeberg.org/kim/market?ref=dev&dir=stacks/a"}, {Source: "github:example/b"}}},
		// A marketplace in a folder, or none, has no folder to list.
		{"github:kim/market?dir=x", []IndexEntry{{Source: "github:example/b"}}},
		{"", []IndexEntry{{Source: "github:example/b"}}},
	} {
		var market source.Source
		if tt.market != "" {
			var err error
			if market, err = source.ParseStored(tt.market); err != nil {
				t.Fatal(err)
			}
		}
		idx, skipped, err := ParseIndex(in, market)
		if err != nil {
			t.Fatalf("%s: %v", tt.market, err)
		}
		if !reflect.DeepEqual(idx.Stacks, tt.want) || skipped != 2-len(tt.want) {
			t.Errorf("%s: stacks %+v (skipped %d), want %+v", tt.market, idx.Stacks, skipped, tt.want)
		}
	}
}

func TestParseIndexRefused(t *testing.T) {
	t.Parallel()
	exact := []byte(indexOf())
	exact = append(exact, bytes.Repeat([]byte(" "), MaxIndexSize-len(exact))...)
	if _, _, err := ParseIndex(exact, testMarket); err != nil {
		t.Fatalf("an index of exactly MaxIndexSize bytes: %v", err)
	}

	tests := []struct {
		name string
		in   string
		want string // in the error
	}{
		{"empty", "", "JSON object"},
		{"whitespace", " \n\t ", "JSON object"},
		{"not JSON", "not json", "JSON object"},
		{"truncated", `{"version":"2.0","stacks":[`, "decode"},
		{"trailing value", indexOf() + ` {}`, "trailing"},
		{"root array", `[]`, "JSON object"},
		{"root null", `null`, "JSON object"},
		{"over MaxIndexSize", string(exact) + " ", "larger than"},
		{"no version", `{"stacks":[]}`, "version"},
		{"null version", `{"version":null,"stacks":[]}`, "version"},
		{"numeric version", `{"version":2.0,"stacks":[]}`, "version"},
		{"version without minor", `{"version":"2","stacks":[]}`, "major.minor"},
		{"version with patch", `{"version":"2.0.0","stacks":[]}`, "major.minor"},
		{"version with leading zero", `{"version":"02.0","stacks":[]}`, "major.minor"},
		{"version 1.0 (the generated index)", `{"version":"1.0","stacks":[]}`, "not supported"},
		{"version 3.0", `{"version":"3.0","stacks":[]}`, "not supported"},
		{"no stacks", `{"version":"2.0"}`, "array"},
		{"null stacks", `{"version":"2.0","stacks":null}`, "array"},
		{"stacks object", `{"version":"2.0","stacks":{}}`, "array"},
		{"over MaxStacks", manyStacks(MaxStacks + 1), "more than"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := ParseIndex([]byte(tt.in), testMarket)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want one with %q", err, tt.want)
			}
		})
	}
}

func TestIndexSchema(t *testing.T) {
	t.Parallel()
	var root struct {
		ID         string `json:"$id"`
		Minor      string `json:"x-minor"`
		Required   []string
		Properties struct {
			Version struct {
				Pattern string `json:"pattern"`
			} `json:"version"`
			Stacks struct {
				MaxItems int `json:"maxItems"`
			} `json:"stacks"`
		} `json:"properties"`
		Definitions struct {
			Stack struct {
				Properties map[string]struct {
					Pattern string `json:"pattern"`
				} `json:"properties"`
			} `json:"stack"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(IndexSchema, &root); err != nil {
		t.Fatalf("IndexSchema is not JSON: %v", err)
	}
	if root.ID != IndexSchemaURL {
		t.Errorf("$id = %q, want %q", root.ID, IndexSchemaURL)
	}
	if root.Minor != IndexVersion {
		t.Errorf("x-minor = %q, want %q", root.Minor, IndexVersion)
	}
	version := regexp.MustCompile(root.Properties.Version.Pattern)
	for v, want := range map[string]bool{IndexVersion: true, "2.7": true, "1.0": false, "3.0": false, "2": false} {
		if version.MatchString(v) != want {
			t.Errorf("version pattern %q on %q = %v, want %v", version, v, !want, want)
		}
	}
	if root.Properties.Stacks.MaxItems != MaxStacks {
		t.Errorf("stacks maxItems = %d, want %d", root.Properties.Stacks.MaxItems, MaxStacks)
	}

	// An entry's properties are IndexEntry's fields and path, which the
	// host turns into a source.
	fields := []string{"path"}
	var props []string
	rt := reflect.TypeFor[IndexEntry]()
	for i := range rt.NumField() {
		name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
		fields = append(fields, name)
	}
	for k := range root.Definitions.Stack.Properties {
		props = append(props, k)
	}
	slices.Sort(fields)
	slices.Sort(props)
	if !slices.Equal(fields, props) {
		t.Errorf("IndexEntry has %v and path, the schema's stack has %v", fields, props)
	}

	// The source pattern accepts what ParseIndex keeps, and refuses what
	// it drops as not public.
	src := regexp.MustCompile(root.Definitions.Stack.Properties["source"].Pattern)
	for s, want := range map[string]bool{
		"github:homelab-ngx/stack-arr":                       true,
		"github:example/stack-branch/release/v1":             true,
		"github:example/stacks?dir=immich":                   true,
		"github:example/stacks/dev?dir=apps/immich":          true,
		"git+https://codeberg.org/example/stack-foo":         true,
		"git+https://codeberg.org/x/stack.git?ref=v1":        true,
		"git+https://codeberg.org/x/stacks?dir=a/b":          true,
		"git+https://codeberg.org/x/stacks?ref=v1&dir=a":     true,
		"git+https://codeberg.org/x/stacks?dir=a&ref=v1":     true,
		"git+ssh://git@example.org/org/private.git":          false,
		"git+file:///srv/stacks/a":                           false,
		"github:example/stacks?dir=../a":                     false,
		"github:example/stacks?dir=/a":                       false,
		"github:example/stacks?ref=main":                     false,
		"git+https://codeberg.org/x/stacks?dir=a&ref=v1&x=1": false,
	} {
		if src.MatchString(s) != want {
			t.Errorf("source pattern on %q = %v, want %v", s, !want, want)
		}
		idx, _, err := ParseIndex([]byte(indexOf(`{"source":"`+s+`"}`)), testMarket)
		if err != nil || (len(idx.Stacks) == 1) != want {
			t.Errorf("ParseIndex keeps %q = %v (%v), want %v", s, len(idx.Stacks) == 1, err, want)
		}
	}

	// The path pattern accepts what ParseIndex keeps.
	pathRE := regexp.MustCompile(root.Definitions.Stack.Properties["path"].Pattern)
	for p, want := range map[string]bool{
		"immich":         true,
		"stacks/immich":  true,
		"stacks/immich/": true,
		"a.b/c_d-e":      true,
		"":               false,
		"/stacks":        false,
		"..":             false,
		"stacks/../a":    false,
		"./a":            false,
		"a/.":            false,
		"a//b":           false,
		"a b":            false,
	} {
		if pathRE.MatchString(p) != want {
			t.Errorf("path pattern on %q = %v, want %v", p, !want, want)
		}
		idx, _, err := ParseIndex([]byte(indexOf(`{"path":"`+p+`"}`)), testMarket)
		if err != nil || (len(idx.Stacks) == 1) != want {
			t.Errorf("ParseIndex keeps path %q = %v (%v), want %v", p, len(idx.Stacks) == 1, err, want)
		}
	}

	// An entry has a source or a path, not both.
	var stack struct {
		OneOf []struct {
			Required []string `json:"required"`
		} `json:"oneOf"`
	}
	var defs struct {
		Definitions struct {
			Stack json.RawMessage `json:"stack"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(IndexSchema, &defs); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(defs.Definitions.Stack, &stack); err != nil {
		t.Fatal(err)
	}
	var oneOf []string
	for _, o := range stack.OneOf {
		oneOf = append(oneOf, strings.Join(o.Required, ","))
	}
	if !slices.Equal(oneOf, []string{"source", "path"}) {
		t.Errorf("stack oneOf requires %v, want source or path", oneOf)
	}
}

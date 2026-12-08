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
)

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
			name:    "a path entry dropped",
			in:      indexOf(`{"path":"stacks/a"}`, `{"path":"stacks/b","source":"github:example/b"}`, `{"source":"github:example/c"}`),
			want:    []IndexEntry{{Source: "github:example/c"}},
			skipped: 2,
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
			idx, skipped, err := ParseIndex([]byte(tt.in))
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

func TestParseIndexRefused(t *testing.T) {
	t.Parallel()
	exact := []byte(indexOf())
	exact = append(exact, bytes.Repeat([]byte(" "), MaxIndexSize-len(exact))...)
	if _, _, err := ParseIndex(exact); err != nil {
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
			_, _, err := ParseIndex([]byte(tt.in))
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

	// An entry's properties are IndexEntry's fields.
	var fields, props []string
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
		t.Errorf("IndexEntry has %v, the schema's stack has %v", fields, props)
	}

	// The source pattern accepts what ParseIndex keeps, and refuses what
	// it drops as not public.
	src := regexp.MustCompile(root.Definitions.Stack.Properties["source"].Pattern)
	for s, want := range map[string]bool{
		"github:homelab-ngx/stack-arr":                true,
		"github:example/stack-branch/release/v1":      true,
		"git+https://codeberg.org/example/stack-foo":  true,
		"git+https://codeberg.org/x/stack.git?ref=v1": true,
		"git+ssh://git@example.org/org/private.git":   false,
		"git+file:///srv/stacks/a":                    false,
	} {
		if src.MatchString(s) != want {
			t.Errorf("source pattern on %q = %v, want %v", s, !want, want)
		}
		idx, _, err := ParseIndex([]byte(indexOf(`{"source":"` + s + `"}`)))
		if err != nil || (len(idx.Stacks) == 1) != want {
			t.Errorf("ParseIndex keeps %q = %v (%v), want %v", s, len(idx.Stacks) == 1, err, want)
		}
	}
}

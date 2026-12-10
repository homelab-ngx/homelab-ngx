package stacks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// topLevelKeys returns the top-level object keys of a JSON document in file order.
func topLevelKeys(t *testing.T, data []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		t.Fatalf("expected object start, got %v (%v)", tok, err)
	}
	var keys []string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestFormatManifestRealManifests(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("testdata", "manifests", "1"))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && !strings.HasSuffix(e.Name(), ".expected.json") {
			files = append(files, filepath.Join("testdata", "manifests", "1", e.Name()))
		}
	}
	if len(files) < 24 {
		t.Fatalf("expected real manifest fixtures, found %d", len(files))
	}

	canonicalOrder := []string{
		"$schema", "version", "name", "description", "nixpkgs", "icon", "apps_pinned",
		"services",
		"grants",
		"variables",
		"added_folders",
		"scratch",
		"backup",
		"health",
	}

	t.Parallel()
	for _, path := range files {
		name := filepath.Base(path)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			// FormatManifest does not take a domain: route labels stay labels.
			formatted, err := FormatManifest(raw)
			if err != nil {
				t.Fatalf("FormatManifest: %v", err)
			}

			// Parsed manifests must be equal before and after, both with and without a domain.
			for _, domain := range []string{"", "private.example.test"} {
				before, err := ParseManifest(raw, domain)
				if err != nil {
					t.Fatalf("ParseManifest(raw, domain=%q): %v", domain, err)
				}
				after, err := ParseManifest(formatted, domain)
				if err != nil {
					t.Fatalf("ParseManifest(formatted, domain=%q): %v", domain, err)
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatalf("parsed manifest changed (domain=%q)\nbefore: %+v\nafter:  %+v", domain, before, after)
				}
			}

			// Idempotent.
			again, err := FormatManifest(formatted)
			if err != nil {
				t.Fatalf("second FormatManifest: %v", err)
			}
			if !bytes.Equal(formatted, again) {
				t.Fatalf("not idempotent:\nfirst:\n%s\nsecond:\n%s", formatted, again)
			}

			// Ends with a single newline.
			if !bytes.HasSuffix(formatted, []byte("\n")) || bytes.HasSuffix(formatted, []byte("\n\n")) {
				t.Fatalf("expected single trailing newline")
			}

			// Top-level keys appear in canonical order.
			keys := topLevelKeys(t, formatted)
			lastIdx := -1
			for _, k := range keys {
				idx := slices.Index(canonicalOrder, k)
				if idx < 0 {
					t.Fatalf("unexpected top-level key %q", k)
				}
				if idx <= lastIdx {
					t.Fatalf("top-level keys out of order: %v", keys)
				}
				lastIdx = idx
			}

			// Written defaults are dropped.
			text := string(formatted)
			for _, forbidden := range []string{
				`"required": false`,
				`"read_only": false`,
				`"proto": "tcp"`,
				`"gpu": false`,
				`"containers": false`,
				`"apps_pinned": false`,
			} {
				if strings.Contains(text, forbidden) {
					t.Errorf("default value %s was not dropped:\n%s", forbidden, text)
				}
			}

			if name == "arr.json" {
				lines := strings.Count(text, "\n")
				if lines > 160 {
					t.Errorf("arr.json has %d lines after formatting, expected <= 160", lines)
				}
			}
		})
	}
}

func TestFormatManifestLayoutAndDefaults(t *testing.T) {
	in := `{
  "health": {
    "http": {
      "path": "/ping",
      "port": 8080
    },
    "units": [
      "app.service"
    ]
  },
  "backup": {
    "folders": [
      {
        "path": "/var/lib/app",
        "label": "App data",
        "exclude": []
      }
    ]
  },
  "added_folders": {
    "read_only": false,
    "description": "Shared folders & files <public>.",
    "label": "Shares",
    "under": "/shares"
  },
  "variables": [
    {
      "required": false,
      "description": "Optional value.",
      "kind": "env",
      "name": "OPT_VAR"
    },
    {
      "group": "app",
      "owner": "app",
      "read_only": false,
      "mount": "/data",
      "required": true,
      "description": "Data directory.",
      "kind": "path",
      "name": "DATA_DIR"
    }
  ],
  "grants": {
    "gpu": false,
    "containers": false,
    "api": [],
    "discovery": [
      { "protocol": "gdm" },
      { "protocol": "ssdp" }
    ],
    "egress": [
      { "proto": "tcp", "port": 25, "to": "host" },
      { "proto": "udp", "port": 53, "to": "host" }
    ],
    "ports": [
      { "from": ["lan"], "proto": "tcp", "stack_port": 445, "port": 445 },
      { "from": ["lan"], "proto": "tcp", "stack_port": 1514, "port": 514 },
      { "from": ["lan"], "proto": "udp", "stack_port": 1514, "port": 514 }
    ],
    "routes": [
      { "port": 8080, "host": "app" }
    ]
  },
  "apps_pinned": false,
  "services": [
    { "required": false, "package": "app", "icon": "app", "unit": "app.service" }
  ],
  "nixpkgs": "nixos-unstable",
  "name": "demo",
  "version": "1.0"
}`

	want := `{
  "version": "1.0",
  "name": "demo",
  "nixpkgs": "nixos-unstable",
  "services": [{ "unit": "app.service", "package": "app" }],
  "grants": {
    "routes": [{ "host": "app", "port": 8080 }],
    "ports": [
      { "port": 445, "from": ["lan"] },
      { "port": 514, "stack_port": 1514, "from": ["lan"] },
      { "port": 514, "stack_port": 1514, "proto": "udp", "from": ["lan"] }
    ],
    "egress": [
      { "to": "host", "port": 25 },
      { "to": "host", "port": 53, "proto": "udp" }
    ],
    "discovery": [{ "protocol": "gdm" }, { "protocol": "ssdp" }]
  },
  "variables": [
    { "name": "OPT_VAR", "kind": "env", "description": "Optional value." },
    {
      "name": "DATA_DIR",
      "kind": "path",
      "required": true,
      "mount": "/data",
      "owner": "app",
      "group": "app",
      "description": "Data directory."
    }
  ],
  "added_folders": { "under": "/shares", "label": "Shares", "description": "Shared folders & files <public>." },
  "backup": {
    "folders": [{ "label": "App data", "path": "/var/lib/app" }]
  },
  "health": { "http": { "port": 8080, "path": "/ping" } }
}
`

	got, err := FormatManifest([]byte(in))
	if err != nil {
		t.Fatalf("FormatManifest: %v", err)
	}
	if string(got) != want {
		t.Fatalf("unexpected output:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestFormatManifestDropsEmptySections(t *testing.T) {
	in := `{
  "version": "1.0",
  "name": "bare",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "routes": [],
    "ports": [],
    "egress": [],
    "discovery": [],
    "announce": [],
    "api": []
  },
  "services": [],
  "variables": [],
  "backup": { "folders": [] },
  "health": { "units": [] }
}`
	want := `{
  "version": "1.0",
  "name": "bare",
  "nixpkgs": "nixos-unstable"
}
`
	got, err := FormatManifest([]byte(in))
	if err != nil {
		t.Fatalf("FormatManifest: %v", err)
	}
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	before, err := ParseManifest([]byte(in), "")
	if err != nil {
		t.Fatal(err)
	}
	after, err := ParseManifest(got, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("parsed mismatch:\nbefore: %+v\nafter:  %+v", before, after)
	}
}

// TestFormatManifestCoversAllFields verifies that every non-default JSON field
// on v1Manifest and its nested structs survives FormatManifest unchanged. If a
// new field is added to v1Manifest without updating FormatManifest, the
// reflection check or round-trip fails.
func TestFormatManifestCoversAllFields(t *testing.T) {
	t.Parallel()

	full := `{
  "$schema": "https://homelab-ngx.com/schema/stack-1.json",
  "version": "1.4",
  "name": "full",
  "description": "An example stack exercising every manifest field.",
  "nixpkgs": "nixos-unstable",
  "icon": "full-icon",
  "services": [
    {
      "unit": "core.service",
      "label": "Core",
      "description": "Background worker for the example stack.",
      "upstream": "https://example.org/core",
      "icon": "core-icon",
      "required": true
    },
    { "unit": "web.service", "label": "Web", "upstream": "https://example.org/web", "icon": "web-icon", "package": "nginx", "with": ["web-helper.timer"], "needs": ["core.service"] }
  ],
  "grants": {
    "routes": [{ "host": "full", "port": 8080, "max_body": "50GB", "reason": "Web UI." }],
    "ports": [
      { "port": 445, "from": ["lan", "$CLIENTS"], "reason": "SMB." },
      { "port": 514, "stack_port": 1514, "proto": "udp", "from": ["$CLIENTS"], "reason": "Syslog." }
    ],
    "egress": [{ "to": "$PEER", "port": 9000, "proto": "udp", "reason": "Peer sync." }],
    "discovery": [
      { "port": 21027, "reason": "Broadcast." },
      { "protocol": "wsd", "reason": "Windows network." }
    ],
    "announce": [
      { "name": "$SERVER_NAME", "type": "_smb._tcp", "port": 445, "txt": ["key=val"], "reason": "Finder." }
    ],
    "gpu": true,
    "containers": true,
    "api": ["read", "control"]
  },
  "variables": [
    { "name": "SERVER_NAME", "kind": "env", "required": true, "type": "string", "enum": ["alpha", "beta"], "description": "Server name." },
    { "name": "TOKEN", "kind": "secret", "required": true, "description": "API token." },
    { "name": "DATA", "kind": "path", "required": true, "mount": "/data", "read_only": true, "owner": "app", "group": "app", "default": "/srv/full", "description": "Data." },
    { "name": "CLIENTS", "kind": "address", "description": "Allowed clients." },
    { "name": "PEER", "kind": "address", "single": true, "description": "Single peer." }
  ],
  "added_folders": { "under": "/shares", "label": "Shares", "read_only": true, "description": "Extra shares." },
  "scratch": [{ "path": "/var/cache/full", "min_mb": 64, "max_mb": 512 }],
  "backup": {
    "prepare": "dump.service",
    "after": "after-backup.service",
    "restored": "post-restore.service",
    "folders": [
      { "label": "State", "path": "/var/lib/full", "exclude": [{ "pattern": "/cache/**", "reason": "Cache." }] },
      { "label": "Data", "variable": "DATA" }
    ]
  },
  "health": { "units": ["core.service", "web.service", "extra.service"], "http": { "port": 8080, "path": "/health" } }
}`

	// AppsPinned is mutually exclusive with services[].package, so test it separately.
	pinned := `{
  "version": "1.0",
  "name": "pinned",
  "nixpkgs": "nixos-unstable",
  "apps_pinned": true,
  "health": { "units": ["app.service"] }
}`

	var decoded []v1Manifest
	for _, raw := range []string{full, pinned} {
		before, err := ParseManifest([]byte(raw), "")
		if err != nil {
			t.Fatalf("ParseManifest(before): %v", err)
		}
		formatted, err := FormatManifest([]byte(raw))
		if err != nil {
			t.Fatalf("FormatManifest: %v", err)
		}
		after, err := ParseManifest(formatted, "")
		if err != nil {
			t.Fatalf("ParseManifest(after): %v\n%s", err, formatted)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("round-trip mismatch\nbefore: %+v\nafter:  %+v\nformatted:\n%s", before, after, formatted)
		}
		var v v1Manifest
		if err := json.Unmarshal(formatted, &v); err != nil {
			t.Fatalf("unmarshal formatted: %v", err)
		}
		decoded = append(decoded, v)
	}

	// Verify every JSON-tagged field of v1Manifest and its nested structs was
	// non-zero in at least one of the formatted manifests above.
	seen := map[string]bool{}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		for v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return
			}
			v = v.Elem()
		}
		switch v.Kind() {
		case reflect.Struct:
			rt := v.Type()
			for i := range rt.NumField() {
				f := rt.Field(i)
				tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if tag == "" || tag == "-" {
					continue
				}
				fv := v.Field(i)
				if !fv.IsZero() {
					seen[rt.Name()+"."+tag] = true
				}
				walk(fv)
			}
		case reflect.Slice:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		}
	}
	seenGrantKeys := map[string]bool{}
	for _, v := range decoded {
		walk(reflect.ValueOf(v))
		if len(v.Grants) == 0 {
			continue
		}
		var gmap map[string]json.RawMessage
		if err := json.Unmarshal(v.Grants, &gmap); err != nil {
			t.Fatalf("unmarshal grants: %v", err)
		}
		for k, raw := range gmap {
			seenGrantKeys[k] = true
			spec, ok := grantKindByJSONKey(k)
			if !ok || spec.WireType == nil {
				continue
			}
			slicePtr := reflect.New(reflect.SliceOf(spec.WireType))
			if err := json.Unmarshal(raw, slicePtr.Interface()); err != nil {
				t.Fatalf("unmarshal grants.%s: %v", k, err)
			}
			walk(slicePtr.Elem())
		}
	}

	structs := []reflect.Type{
		reflect.TypeOf(v1Manifest{}), reflect.TypeOf(v1ServiceMeta{}),
		reflect.TypeOf(v1Variable{}), reflect.TypeOf(v1AddedFoldersHint{}), reflect.TypeOf(v1Backup{}),
		reflect.TypeOf(v1BackupDir{}), reflect.TypeOf(v1BackupIgnore{}), reflect.TypeOf(v1Health{}), reflect.TypeOf(v1HTTPProbe{}),
	}
	for _, spec := range grantKindsInOrder() {
		if spec.JSONKey != "" && !seenGrantKeys[spec.JSONKey] {
			t.Errorf("grants.%s was not exercised in TestFormatManifestCoversAllFields; update FormatManifest and this test", spec.JSONKey)
		}
		if spec.WireType != nil {
			structs = append(structs, spec.WireType)
		}
	}
	for _, rt := range structs {
		for i := range rt.NumField() {
			f := rt.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if tag == "" || tag == "-" {
				continue
			}
			key := rt.Name() + "." + tag
			if !seen[key] {
				t.Errorf("field %s was not exercised in TestFormatManifestCoversAllFields; update FormatManifest and this test", key)
			}
		}
	}
}

func TestFormatManifestRefusesInvalid(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"bad json", `{not json`},
		{"trailing data", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable"} {}`},
		{"unknown field", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","bogus":1}`},
		{"legacy integer version", `{"version":15,"name":"a","nixpkgs":"nixos-unstable"}`},
		{"invalid version", `{"version":"2.0","name":"a","nixpkgs":"nixos-unstable"}`},
		{"invalid name", `{"version":"1.0","name":"BAD","nixpkgs":"nixos-unstable"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := FormatManifest([]byte(tc.in)); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

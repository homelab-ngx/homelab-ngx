package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/httpx"
)

const v1SambaManifest = `{
  "$schema": "https://homelab-ngx.com/schema/stack-1.json",
  "version": "1.0",
  "name": "samba",
  "nixpkgs": "nixos-unstable",
  "icon": "samba-server",
  "services": [
    { "unit": "samba-smbd.service", "icon": "samba-server", "package": "config.services.samba.package" }
  ],
  "grants": {
    "ports": [
      { "port": 445, "from": ["lan", "$SMB_CLIENTS"], "reason": "File sharing (SMB)." },
      { "port": 5357, "from": ["lan"], "reason": "Windows asks here for the server's name." }
    ],
    "discovery": [{ "protocol": "wsd", "reason": "Windows Network discovery." }],
    "announce": [
      { "name": "$SMB_NAME", "type": "_smb._tcp", "port": 445, "reason": "Shows the server in Finder." },
      { "name": "$SMB_NAME", "type": "_device-info._tcp", "txt": ["model=MacSamba"] }
    ]
  },
  "variables": [
    { "name": "SMB_PASSWORD", "kind": "secret", "required": true, "description": "Password of the share user, smb." },
    { "name": "SMB_NAME", "kind": "env", "description": "Name shown in Finder." },
    { "name": "SMB_CLIENTS", "kind": "address", "description": "Other clients allowed on port 445." }
  ],
  "added_folders": { "under": "/shares", "label": "Shares", "description": "Each folder is one share." }
}`

func TestV1ParseAndRoundTrip(t *testing.T) {
	t.Parallel()
	m := mustParse(t, v1SambaManifest)
	if m.Version != "1.0" || m.Name != "samba" || !m.Present {
		t.Fatalf("unexpected v1 manifest: %+v", m)
	}
	if !slices.Equal(m.Health.Units, []string{"samba-smbd.service"}) {
		t.Errorf("derived health.units = %v", m.Health.Units)
	}
	grants := m.Grants()
	if len(grants) != 5 {
		t.Fatalf("grants len = %d, want 5: %+v", len(grants), grants)
	}
	if grants[0].Key != "port:445/tcp" || grants[0].Reason != "File sharing (SMB)." {
		t.Errorf("grants[0] = %+v", grants[0])
	}
	if grants[2].Key != "discovery:wsd" || grants[2].Reason != "Windows Network discovery." {
		t.Errorf("grants[2] = %+v", grants[2])
	}
	if grants[3].Key != "announce:_smb._tcp:$SMB_NAME" || grants[3].Reason != "Shows the server in Finder." {
		t.Errorf("grants[3] = %+v", grants[3])
	}

	// Encoded storage form keeps version 1.0 shape (grants block, no top-level ports).
	enc := encode(m)
	var wire map[string]any
	if err := json.Unmarshal([]byte(enc), &wire); err != nil {
		t.Fatalf("encoded JSON invalid: %v", err)
	}
	if wire["version"] != "1.0" {
		t.Errorf("encoded version = %v", wire["version"])
	}
	if _, hasGrants := wire["grants"]; !hasGrants {
		t.Errorf("encoded v1 lacks grants block: %s", enc)
	}
	if _, hasTopPorts := wire["ports"]; hasTopPorts {
		t.Errorf("encoded v1 leaked top-level ports: %s", enc)
	}
	again, err := ParseManifest([]byte(enc), "example.com")
	if err != nil {
		t.Fatalf("decode(encode): %v", err)
	}
	if !reflect.DeepEqual(again, m) {
		t.Errorf("decode(encode) differed:\ngot:  %+v\nwant: %+v", again, m)
	}
}

func TestV1HealthUnitsDefaultAndOverride(t *testing.T) {
	t.Parallel()
	// Without health.units, main unit and every .service in with are checked;
	// timers/paths/sockets in with are not added to health.units.
	m := mustParse(t, `{
	  "version": "1.0",
	  "name": "torrent",
	  "nixpkgs": "nixos-unstable",
	  "services": [
	    { "unit": "vpn.service", "label": "VPN", "required": true },
	    { "unit": "deluged.service", "label": "Deluge", "with": ["delugeweb.service", "deluge-cleanup.timer"], "needs": ["vpn.service"] }
	  ]
	}`)
	wantUnits := []string{"vpn.service", "deluged.service", "delugeweb.service"}
	if !slices.Equal(m.Health.Units, wantUnits) {
		t.Errorf("derived health.units = %v, want %v", m.Health.Units, wantUnits)
	}
	svcs := m.ResolvedServices()
	if len(svcs) != 2 || svcs[1].Unit != "deluged.service" || !slices.Equal(svcs[1].Units, []string{"delugeweb.service", "deluge-cleanup.timer"}) {
		t.Errorf("ResolvedServices = %+v", svcs)
	}

	// Explicit health.units wins (e.g. a oneshot helper in with is omitted from health.units).
	explicit := mustParse(t, `{
	  "version": "1.0",
	  "name": "helper",
	  "nixpkgs": "nixos-unstable",
	  "services": [
	    { "unit": "app.service", "with": ["app-init.service"] }
	  ],
	  "health": { "units": ["app.service"] }
	}`)
	if !slices.Equal(explicit.Health.Units, []string{"app.service"}) {
		t.Errorf("explicit health.units = %v, want [app.service]", explicit.Health.Units)
	}
	// Round-trip keeps explicit health.units when it differs from the default.
	if again, err := ParseManifest([]byte(encode(explicit)), "example.com"); err != nil || !slices.Equal(again.Health.Units, []string{"app.service"}) {
		t.Errorf("round-trip explicit health.units = %v, %v", again.Health.Units, err)
	}
}

func TestV1StackPortAndReasonChangesAskNothing(t *testing.T) {
	t.Parallel()
	base := mustParse(t, `{
	  "version": "1.0",
	  "name": "syslog",
	  "nixpkgs": "nixos-unstable",
	  "services": [{ "unit": "syslog.service" }],
	  "grants": {
	    "routes": [{ "host": "logs", "port": 8080 }],
	    "ports": [{ "port": 514, "stack_port": 1514, "proto": "udp", "from": ["lan"] }],
	    "egress": [{ "to": "host", "port": 25 }],
	    "discovery": [{ "port": 21027 }],
	    "announce": [{ "type": "_syslog._udp", "port": 514 }]
	  }
	}`)
	if ports := grantsOf[Port](base.GrantEntries()); ports[0].To != 1514 {
		t.Fatalf("stack_port -> To = %d, want 1514", ports[0].To)
	}
	withReasons := mustParse(t, `{
	  "version": "1.0",
	  "name": "syslog",
	  "nixpkgs": "nixos-unstable",
	  "services": [{ "unit": "syslog.service" }],
	  "grants": {
	    "routes": [{ "host": "logs", "port": 8080, "reason": "Web log viewer." }],
	    "ports": [{ "port": 514, "stack_port": 1514, "proto": "udp", "from": ["lan"], "reason": "Syslog ingest." }],
	    "egress": [{ "to": "host", "port": 25, "reason": "Alert mail." }],
	    "discovery": [{ "port": 21027, "reason": "Local discovery." }],
	    "announce": [{ "type": "_syslog._udp", "port": 514, "reason": "Advertise syslog." }]
	  }
	}`)
	if ng := NewGrants(base, withReasons); len(ng) != 0 {
		t.Errorf("adding grant reasons asked for new grants: %+v", ng)
	}
	if !equalGrantEntries(base.GrantEntries(), withReasons.GrantEntries()) {
		t.Error("equalGrantEntries returned false when only grant reasons changed")
	}
}

func TestV1GuessedIcons(t *testing.T) {
	t.Parallel()
	m := mustParse(t, `{
	  "version": "1.0",
	  "name": "sonarr",
	  "nixpkgs": "nixos-unstable",
	  "services": [
	    { "unit": "sonarr.service" },
	    { "unit": "postgresql.service" },
	    { "unit": "custom_worker.service" }
	  ]
	}`)
	if m.Icon != "sonarr" {
		t.Errorf("guessed stack icon = %q, want sonarr", m.Icon)
	}
	svcs := m.ResolvedServices()
	if svcs[0].Icon != "sonarr" || svcs[1].Icon != "postgresql" || svcs[2].Icon != "" {
		t.Errorf("guessed service icons = %+v", svcs)
	}

	// Icon cache serves guessed slug and returns no_icon when missing from set.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/svg/sonarr.svg" {
			_, _ = w.Write([]byte(testSVG))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	ic := newIconCache("", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ic.base, ic.client = srv.URL, srv.Client()

	got, err := ic.icon(context.Background(), m, "", "")
	if err != nil || string(got.Data) != testSVG {
		t.Errorf("guessed stack icon serve = %+v, %v", got, err)
	}
	gotSvc, err := ic.icon(context.Background(), m, "", "sonarr.service")
	if err != nil || string(gotSvc.Data) != testSVG {
		t.Errorf("guessed service icon serve = %+v, %v", gotSvc, err)
	}
	if _, err := ic.icon(context.Background(), m, "", "postgresql.service"); err == nil {
		t.Error("missing slug in set should return no_icon")
	}
}

func TestV1Rejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in, want string
	}{
		{"env default refused", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","variables":[{"name":"X","kind":"env","default":"1"}]}`, "variables[0].default"},
		{"blank grant reason", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"a","port":80,"reason":"   "}]}}`, "grants.routes[0].reason"},
		{"multiline grant reason", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":8080,"from":["lan"],"reason":"line1\nline2"}]}}`, "grants.ports[0].reason"},
		{"service unit not in explicit health.units", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service"}],"health":{"units":["b.service"]}}`, "not in health.units"},
		{"duplicate with unit", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","with":["b.service"]},{"unit":"b.service"}]}`, "services[0].with[0]"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tc.in), "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestFormatV1(t *testing.T) {
	t.Parallel()
	// Format drops guessed icons, default health.units, proto tcp, stack_port == port.
	raw := `{
	  "health": { "units": ["sonarr.service"] },
	  "grants": {
	    "ports": [{ "port": 8989, "stack_port": 8989, "proto": "tcp", "from": ["lan"] }],
	    "routes": [{ "host": "sonarr", "port": 8989, "reason": "Web UI." }]
	  },
	  "services": [{ "unit": "sonarr.service", "icon": "sonarr" }],
	  "icon": "sonarr",
	  "nixpkgs": "nixos-unstable",
	  "name": "sonarr",
	  "version": "1.0",
	  "$schema": "https://homelab-ngx.com/schema/stack-1.json"
	}`
	out, err := FormatManifest([]byte(raw))
	if err != nil {
		t.Fatalf("FormatManifest: %v", err)
	}
	s := string(out)
	if !strings.HasPrefix(s, "{\n  \"$schema\": \"https://homelab-ngx.com/schema/stack-1.json\",\n  \"version\": \"1.0\",") {
		t.Errorf("unexpected header order:\n%s", s)
	}
	for _, unwanted := range []string{`"icon"`, `"health"`, `"stack_port"`, `"proto"`} {
		if strings.Contains(s, unwanted) {
			t.Errorf("formatted v1 should drop %s:\n%s", unwanted, s)
		}
	}
	if !strings.Contains(s, `"reason": "Web UI."`) {
		t.Errorf("formatted v1 lost grant reason:\n%s", s)
	}
	// Idempotent.
	again, err := FormatManifest(out)
	if err != nil || string(again) != s {
		t.Errorf("FormatManifest not idempotent: %v\n%s", err, again)
	}
}

func TestV1VersionParsingAndMinorSelection(t *testing.T) {
	t.Parallel()
	// Daemon checks the major (1) and takes fields as it finds them, so "1.1"
	// with 1.0 fields parses and preserves its version string until formatted.
	m := mustParse(t, `{"version":"1.1","name":"app","nixpkgs":"nixos-unstable"}`)
	if m.Version != "1.1" {
		t.Fatalf("Version = %q, want 1.1", m.Version)
	}
	// FormatManifest lowers an inflated minor to the lowest minor that has
	// every field used by the manifest.
	formatted, err := FormatManifest([]byte(`{"version":"1.5","name":"app","nixpkgs":"nixos-unstable"}`))
	if err != nil {
		t.Fatalf("FormatManifest: %v", err)
	}
	if !strings.Contains(string(formatted), `"version": "1.0"`) {
		t.Errorf("FormatManifest did not normalize minor to 1.0:\n%s", formatted)
	}

	// Synthetic schema with a 1.1 property proves minManifestMinor picks 1.1
	// only when that property is used.
	syntheticSchema := map[string]any{
		"properties": map[string]any{
			"version": map[string]any{"x-since": "1.0"},
			"name":    map[string]any{"x-since": "1.0"},
			"grants": map[string]any{
				"x-since": "1.0",
				"properties": map[string]any{
					"routes": map[string]any{
						"x-since": "1.0",
						"items": map[string]any{
							"properties": map[string]any{
								"host":   map[string]any{"x-since": "1.0"},
								"reason": map[string]any{"x-since": "1.1"},
							},
						},
					},
				},
			},
		},
	}
	withoutReason := manifestNode(Manifest{Version: "1.0", Name: "app", grants: []GrantEntry{Route{Host: "app", Port: 8080}}}, "")
	if got := minManifestMinor(withoutReason, syntheticSchema); got != 0 {
		t.Errorf("minManifestMinor without 1.1 field = %d, want 0", got)
	}
	withReason := manifestNode(Manifest{Version: "1.0", Name: "app", grants: []GrantEntry{Route{Host: "app", Port: 8080, Reason: "Web UI."}}}, "")
	if got := minManifestMinor(withReason, syntheticSchema); got != 1 {
		t.Errorf("minManifestMinor with 1.1 field = %d, want 1", got)
	}

	// Rejected version forms: unsupported major, legacy integer versions,
	// decimal number, malformed strings, missing version.
	bad := []struct {
		raw  string
		want string
	}{
		{`{"version":"2.0","name":"app","nixpkgs":"nixos-unstable"}`, "reads version 1.x"},
		{`{"version":"0.1","name":"app","nixpkgs":"nixos-unstable"}`, "homelab stacks migrate"},
		{`{"version":"1","name":"app","nixpkgs":"nixos-unstable"}`, `must be "major.minor"`},
		{`{"version":"1.0.0","name":"app","nixpkgs":"nixos-unstable"}`, `must be "major.minor"`},
		{`{"version":"1.01","name":"app","nixpkgs":"nixos-unstable"}`, `must be "major.minor"`},
		{`{"version":1.0,"name":"app","nixpkgs":"nixos-unstable"}`, "not a decimal number"},
		{`{"version":1,"name":"app","nixpkgs":"nixos-unstable"}`, "homelab stacks migrate"},
		{`{"version":7,"name":"app","nixpkgs":"nixos-unstable"}`, "homelab stacks migrate"},
		{`{"version":15,"name":"app","nixpkgs":"nixos-unstable"}`, "homelab stacks migrate"},
		{`{"version":16,"name":"app","nixpkgs":"nixos-unstable"}`, "homelab stacks migrate"},
		{`{"name":"app","nixpkgs":"nixos-unstable"}`, "is required"},
	}
	for _, tc := range bad {
		_, err := ParseManifest([]byte(tc.raw), "")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ParseManifest(%s) err = %v, want %q", tc.raw, err, tc.want)
		}
	}
}

func TestV1_1DescriptionsAndUpstream(t *testing.T) {
	t.Parallel()
	if HostManifestVersion() != "1.4" {
		t.Fatalf("HostManifestVersion() = %q, want 1.4", HostManifestVersion())
	}

	raw := `{
	  "$schema": "https://homelab-ngx.com/schema/stack-1.json",
	  "version": "1.1",
	  "name": "media",
	  "description": "Smart PVR stack for TV shows.",
	  "nixpkgs": "nixos-unstable",
	  "services": [
	    {
	      "unit": "sonarr.service",
	      "label": "Sonarr",
	      "description": "Smart PVR for newsgroup and bittorrent users.",
	      "upstream": "https://sonarr.tv",
	      "package": "sonarr"
	    },
	    {
	      "unit": "postgresql.service",
	      "label": "PostgreSQL",
	      "upstream": "https://www.postgresql.org",
	      "required": true
	    }
	  ],
	  "grants": {
	    "routes": [{ "host": "sonarr", "port": 8989 }]
	  }
	}`

	m := mustParse(t, raw)
	if m.Version != "1.1" || m.Description != "Smart PVR stack for TV shows." {
		t.Fatalf("manifest version/description = %q / %q", m.Version, m.Description)
	}
	svcs := m.ResolvedServices()
	if len(svcs) != 2 {
		t.Fatalf("ResolvedServices len = %d, want 2", len(svcs))
	}
	if svcs[0].Description != "Smart PVR for newsgroup and bittorrent users." || svcs[0].Upstream != "https://sonarr.tv" {
		t.Errorf("svcs[0] = %+v", svcs[0])
	}
	if svcs[1].Description != "" || svcs[1].Upstream != "https://www.postgresql.org" {
		t.Errorf("svcs[1] = %+v", svcs[1])
	}

	// Storage round-trip preserves 1.1 version and all three fields.
	enc := encode(m)
	again, err := ParseManifest([]byte(enc), "example.com")
	if err != nil {
		t.Fatalf("decode(encode): %v", err)
	}
	if !reflect.DeepEqual(again, m) {
		t.Fatalf("round-trip differed:\ngot:  %+v\nwant: %+v", again, m)
	}

	// Stack read returns all three fields on Manifest and resolved Services.
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("1111111a", raw)
	st, err := svc.Add(ctx, "github:example/stack-media", "")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	got, err := svc.Get(ctx, st.Name)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Fetched.Manifest.Description != m.Description {
		t.Errorf("Fetched.Manifest.Description = %q, want %q", got.Fetched.Manifest.Description, m.Description)
	}
	if len(got.Fetched.Manifest.Services) != 2 ||
		got.Fetched.Manifest.Services[0].Description != svcs[0].Description ||
		got.Fetched.Manifest.Services[0].Upstream != svcs[0].Upstream ||
		got.Fetched.Manifest.Services[1].Description != "" ||
		got.Fetched.Manifest.Services[1].Upstream != svcs[1].Upstream {
		t.Errorf("Fetched.Manifest.Services = %+v", got.Fetched.Manifest.Services)
	}
	if len(got.Fetched.Services) != 2 ||
		got.Fetched.Services[0].Description != svcs[0].Description ||
		got.Fetched.Services[0].Upstream != svcs[0].Upstream ||
		got.Fetched.Services[1].Upstream != svcs[1].Upstream {
		t.Errorf("Fetched.Services = %+v", got.Fetched.Services)
	}

	// Adding descriptions and upstream asks for no new grants compared to 1.0.
	v10 := mustParse(t, `{
	  "version": "1.0",
	  "name": "media",
	  "nixpkgs": "nixos-unstable",
	  "services": [
	    { "unit": "sonarr.service", "label": "Sonarr", "package": "sonarr" },
	    { "unit": "postgresql.service", "label": "PostgreSQL", "required": true }
	  ],
	  "grants": {
	    "routes": [{ "host": "sonarr", "port": 8989 }]
	  }
	}`)
	if v10.Version != "1.0" || v10.Description != "" || v10.Services[0].Description != "" || v10.Services[0].Upstream != "" {
		t.Fatalf("1.0 manifest changed: %+v", v10)
	}
	if ng := NewGrants(v10, m); len(ng) != 0 {
		t.Errorf("1.0 -> 1.1 metadata change asked for new grants: %+v", ng)
	}
}

func TestV1_1Validation(t *testing.T) {
	t.Parallel()
	exact200 := strings.Repeat("a", 200)
	over200 := strings.Repeat("a", 201)
	// Multi-byte UTF-8: 100 two-byte runes = 200 bytes (ok), 101 = 202 bytes (refused).
	utf8OK := strings.Repeat("é", 100)
	utf8Over := strings.Repeat("é", 101)
	exactURL := "https://example.org/" + strings.Repeat("a", 200-len("https://example.org/"))
	overURL := "https://example.org/" + strings.Repeat("a", 201-len("https://example.org/"))

	okCases := []struct {
		name, in string
	}{
		{"200-byte stack description", `{"version":"1.1","name":"a","description":"` + exact200 + `","nixpkgs":"nixos-unstable"}`},
		{"200-byte UTF-8 stack description", `{"version":"1.1","name":"a","description":"` + utf8OK + `","nixpkgs":"nixos-unstable"}`},
		{"200-byte service description", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","description":"` + exact200 + `"}]}`},
		{"200-byte upstream URL", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"` + exactURL + `"}]}`},
		{"upstream URL with @ in path", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"https://example.org/@project"}]}`},
	}
	for _, tc := range okCases {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			if _, err := ParseManifest([]byte(tc.in), ""); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}

	badCases := []struct {
		name, in, want string
	}{
		{"blank stack description", `{"version":"1.1","name":"a","description":"   ","nixpkgs":"nixos-unstable"}`, "description: description cannot be blank"},
		{"stack description over 200 bytes", `{"version":"1.1","name":"a","description":"` + over200 + `","nixpkgs":"nixos-unstable"}`, "description: must be one line of at most 200 bytes"},
		{"stack description UTF-8 over 200 bytes", `{"version":"1.1","name":"a","description":"` + utf8Over + `","nixpkgs":"nixos-unstable"}`, "description: must be one line of at most 200 bytes"},
		{"stack description newline", `{"version":"1.1","name":"a","description":"line1\nline2","nixpkgs":"nixos-unstable"}`, "description: must be one line of at most 200 bytes"},
		{"stack description cr", `{"version":"1.1","name":"a","description":"line1\rline2","nixpkgs":"nixos-unstable"}`, "description: must be one line of at most 200 bytes"},
		{"stack description tab", `{"version":"1.1","name":"a","description":"a\tb","nixpkgs":"nixos-unstable"}`, "description: must be one line of at most 200 bytes"},
		{"blank service description", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","description":"  "}]}`, "services[0].description: description cannot be blank"},
		{"service description over 200 bytes", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","description":"` + over200 + `"}]}`, "services[0].description: must be one line of at most 200 bytes"},
		{"service description newline", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","description":"a\nb"}]}`, "services[0].description: must be one line of at most 200 bytes"},
		{"upstream http scheme", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"http://example.org"}]}`, "services[0].upstream:"},
		{"upstream uppercase scheme", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"HTTPS://example.org"}]}`, "services[0].upstream:"},
		{"upstream missing scheme", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"example.org"}]}`, "services[0].upstream:"},
		{"upstream missing host", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"https://"}]}`, "services[0].upstream:"},
		{"upstream port only host", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"https://:443/app"}]}`, "services[0].upstream:"},
		{"upstream with user", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"https://user@example.org"}]}`, "services[0].upstream:"},
		{"upstream with user and pass", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"https://user:pass@example.org/path"}]}`, "services[0].upstream:"},
		{"upstream with empty userinfo", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"https://@example.org"}]}`, "services[0].upstream:"},
		{"upstream with space", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"https://example.org/a b"}]}`, "services[0].upstream:"},
		{"upstream with newline", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"https://example.org\n"}]}`, "services[0].upstream:"},
		{"upstream over 200 bytes", `{"version":"1.1","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","upstream":"` + overURL + `"}]}`, "services[0].upstream:"},
	}
	for _, tc := range badCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tc.in), "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestFormatPicksMinor1_1(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		in      string
		wantVer string
	}{
		{
			name:    "1.0 fields only stays 1.0",
			in:      `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","services":[{"unit":"app.service","label":"App"}]}`,
			wantVer: `"version": "1.0"`,
		},
		{
			name:    "stack description picks 1.1",
			in:      `{"version":"1.0","name":"app","description":"One sentence.","nixpkgs":"nixos-unstable"}`,
			wantVer: `"version": "1.1"`,
		},
		{
			name:    "service description picks 1.1",
			in:      `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","services":[{"unit":"app.service","description":"What the app does."}]}`,
			wantVer: `"version": "1.1"`,
		},
		{
			name:    "service upstream picks 1.1",
			in:      `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","services":[{"unit":"app.service","upstream":"https://example.org"}]}`,
			wantVer: `"version": "1.1"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := FormatManifest([]byte(tc.in))
			if err != nil {
				t.Fatalf("FormatManifest: %v", err)
			}
			if !strings.Contains(string(out), tc.wantVer) {
				t.Fatalf("got:\n%s\nwant %s", out, tc.wantVer)
			}
		})
	}
}

func TestV1UnknownFieldsIgnoredAndLogged(t *testing.T) {
	t.Parallel()

	// Within major 1, unknown fields at any depth (including a newer minor)
	// parse cleanly and have no effect on the model, while unknownManifestFields
	// reports every one of them and FormatManifest refuses to drop them.
	clean := `{
	  "version": "1.9",
	  "name": "future",
	  "nixpkgs": "nixos-unstable",
	  "services": [{ "unit": "app.service", "label": "App" }],
	  "grants": {
	    "routes": [{ "host": "app", "port": 8080 }],
	    "ports": [{ "port": 514, "stack_port": 1514, "from": ["lan"] }],
	    "egress": [{ "to": "host", "port": 25 }],
	    "discovery": [{ "port": 21027 }],
	    "announce": [{ "type": "_http._tcp", "port": 514 }]
	  },
	  "variables": [{ "name": "MODE", "kind": "env" }],
	  "added_folders": { "under": "/shares", "label": "Shares" },
	  "backup": {
	    "folders": [{ "label": "Data", "path": "/var/lib/app", "exclude": [{ "pattern": "/cache/**", "reason": "Cache." }] }]
	  },
	  "health": { "http": { "port": 8080, "path": "/ping" } }
	}`
	withUnknown := `{
	  "version": "1.9",
	  "name": "future",
	  "future_top": { "nested": true },
	  "routes": [{ "host": "ignored", "port": 9999 }],
	  "nixpkgs": "nixos-unstable",
	  "services": [{ "unit": "app.service", "label": "App", "future_svc": "x" }],
	  "grants": {
	    "future_grant": [{ "foo": "bar" }],
	    "routes": [{ "host": "app", "port": 8080, "future_route": 1 }],
	    "ports": [{ "port": 514, "stack_port": 1514, "from": ["lan"], "future_port": true }],
	    "egress": [{ "to": "host", "port": 25, "future_egress": "x" }],
	    "discovery": [{ "port": 21027, "proto": "udp" }],
	    "announce": [{ "type": "_http._tcp", "port": 514, "future_announce": 2 }]
	  },
	  "variables": [{ "name": "MODE", "kind": "env", "value": "ignored" }],
	  "added_folders": { "under": "/shares", "label": "Shares", "future_af": 1 },
	  "backup": {
	    "restore": true,
	    "folders": [{ "label": "Data", "path": "/var/lib/app", "future_dir": 1, "exclude": [{ "pattern": "/cache/**", "reason": "Cache.", "future_ex": 1 }] }]
	  },
	  "health": { "future_health": 1, "http": { "port": 8080, "path": "/ping", "timeout": 5 } }
	}`

	want := mustParse(t, clean)
	got := mustParse(t, withUnknown)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unknown fields changed parsed model:\ngot:  %+v\nwant: %+v", got, want)
	}
	if got.Version != "1.9" {
		t.Errorf("Version = %q, want 1.9", got.Version)
	}

	gotUnknown := unknownManifestFields([]byte(withUnknown))
	wantUnknown := []string{
		"added_folders.future_af",
		"backup.folders[0].exclude[0].future_ex",
		"backup.folders[0].future_dir",
		"backup.restore",
		"future_top",
		"grants.announce[0].future_announce",
		"grants.discovery[0].proto",
		"grants.egress[0].future_egress",
		"grants.future_grant",
		"grants.ports[0].future_port",
		"grants.routes[0].future_route",
		"health.future_health",
		"health.http.timeout",
		"routes",
		"services[0].future_svc",
		"variables[0].value",
	}
	if !slices.Equal(gotUnknown, wantUnknown) {
		t.Fatalf("unknownManifestFields =\n%v\nwant:\n%v", gotUnknown, wantUnknown)
	}
	if cleanUnknown := unknownManifestFields([]byte(clean)); len(cleanUnknown) != 0 {
		t.Errorf("clean manifest reported unknown fields: %v", cleanUnknown)
	}

	// FormatManifest returns *UnknownFieldsError so callers warn without dropping fields.
	_, err := FormatManifest([]byte(withUnknown))
	var uf *UnknownFieldsError
	if !errors.As(err, &uf) || !slices.Equal(uf.Fields, wantUnknown) {
		t.Fatalf("FormatManifest err = %v, want *UnknownFieldsError(%v)", err, wantUnknown)
	}

	// A different major is still refused even with only known fields.
	for _, badVer := range []string{`{"version":"2.0","name":"a","nixpkgs":"nixos-unstable"}`, `{"version":"0.1","name":"a","nixpkgs":"nixos-unstable"}`} {
		if _, err := ParseManifest([]byte(badVer), ""); err == nil {
			t.Errorf("ParseManifest(%s) succeeded, want error", badVer)
		}
	}

	// The daemon logs ignored unknown fields once per stack on Add and once per
	// check on CheckUpdates, and does not spam logs on Get.
	svc, fs := newService(t)
	var logBuf bytes.Buffer
	svc.log = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	ctx := context.Background()
	fs.set("2222222a", withUnknown)

	st, err := svc.Add(ctx, "github:example/stack-future", "")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	countWarns := func() int { return strings.Count(logBuf.String(), "manifest has unknown fields") }
	if n := countWarns(); n != 1 {
		t.Fatalf("after Add: warn count = %d, want 1\nlogs:\n%s", n, logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "future_top") || !strings.Contains(logBuf.String(), "services[0].future_svc") {
		t.Errorf("warn log did not name unknown fields:\n%s", logBuf.String())
	}
	if _, err := svc.Get(ctx, st.Name); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if n := countWarns(); n != 1 {
		t.Errorf("Get logged extra unknown-field warnings: count = %d, want 1", n)
	}
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}
	if n := countWarns(); n != 2 {
		t.Errorf("after CheckUpdates: warn count = %d, want 2\nlogs:\n%s", n, logBuf.String())
	}
}

func TestV12Port53GrantAndLoopbackGuard(t *testing.T) {
	t.Parallel()
	raw := `{
		"version": "1.0",
		"name": "dns",
		"nixpkgs": "nixos-unstable",
		"services": [{ "unit": "adguardhome.service" }],
		"grants": {
			"ports": [
				{ "port": 53, "proto": "udp", "from": ["lan"], "reason": "LAN DNS queries." },
				{ "port": 53, "proto": "tcp", "from": ["lan"], "reason": "Large DNS responses." }
			]
		}
	}`
	m, err := ParseManifest([]byte(raw), "")
	if err != nil {
		t.Fatalf("ParseManifest port 53: %v", err)
	}
	wantGrants := []Grant{
		{
			Key: "port:53/udp", Kind: GrantPort, Subject: "53/udp",
			Fields: []GrantField{{Name: GrantFieldFrom, Value: "lan"}, {Name: GrantFieldStackPort, Value: "53"}},
			Reason: "LAN DNS queries.",
		},
		{
			Key: "port:53/tcp", Kind: GrantPort, Subject: "53/tcp",
			Fields: []GrantField{{Name: GrantFieldFrom, Value: "lan"}, {Name: GrantFieldStackPort, Value: "53"}},
			Reason: "Large DNS responses.",
		},
	}
	if got := m.Grants(); !reflect.DeepEqual(got, wantGrants) {
		t.Fatalf("Grants =\n%+v\nwant:\n%+v", got, wantGrants)
	}

	// FormatManifest raises the minor to 1.2 whenever host port 53 is granted,
	// and keeps 1.0 when only other ports are used.
	formatted, err := FormatManifest([]byte(raw))
	if err != nil {
		t.Fatalf("FormatManifest: %v", err)
	}
	if !strings.Contains(string(formatted), `"version": "1.2"`) {
		t.Errorf("FormatManifest did not set version 1.2 for port 53:\n%s", formatted)
	}
	otherPort := strings.ReplaceAll(raw, `"port": 53`, `"port": 5353`)
	formattedOther, err := FormatManifest([]byte(otherPort))
	if err != nil {
		t.Fatalf("FormatManifest non-53: %v", err)
	}
	if !strings.Contains(string(formattedOther), `"version": "1.0"`) {
		t.Errorf("FormatManifest bumped minor without port 53:\n%s", formattedOther)
	}

	// Host module opens both 53/tcp and 53/udp inside the stack.
	hm, _, err := BuildHostModule(m, nil, nil, GPU{})
	if err != nil {
		t.Fatalf("BuildHostModule: %v", err)
	}
	if !slices.Equal(hm.TCP, []int{53}) || !slices.Equal(hm.UDP, []int{53}) {
		t.Errorf("HostModule ports tcp=%v udp=%v, want [53] / [53]", hm.TCP, hm.UDP)
	}

	// nftRuleset skips loopback (lo and 127.0.0.0/8) so systemd-resolved on
	// 127.0.0.53/54 is never shadowed, while forwarding LAN TCP and UDP 53.
	egress, ports := concreteNet(m, nil, Nets{LAN: []string{"192.168.0.0/24"}})
	rules, err := nftRuleset("dns", "10.99.2.0/24", egress, ports, false, linkRules{}, discoveryRules{})
	if err != nil {
		t.Fatalf("nftRuleset: %v", err)
	}
	for _, want := range []string{
		"\t\toifname \"ve-dns\" ip saddr { 192.168.0.0/24 } ip daddr 10.99.2.2 udp dport 53 ct status dnat accept\n",
		"\t\toifname \"ve-dns\" ip saddr { 192.168.0.0/24 } ip daddr 10.99.2.2 tcp dport 53 ct status dnat accept\n",
		"\tchain prerouting {\n" +
			"\t\ttype nat hook prerouting priority dstnat; policy accept;\n" +
			"\t\tiifname \"lo\" return\n" +
			"\t\tip daddr 127.0.0.0/8 return\n" +
			"\t\tip saddr { 192.168.0.0/24 } fib daddr type local udp dport 53 dnat ip to 10.99.2.2:53\n" +
			"\t\tip saddr { 192.168.0.0/24 } fib daddr type local tcp dport 53 dnat ip to 10.99.2.2:53\n" +
			"\t}\n",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("ruleset lacks:\n%s\ngot:\n%s", want, rules)
		}
	}

	// Two stacks cannot both claim host port 53.
	err = firewallEnforcer.clash("other", m.GrantEntries(), "dns", m.GrantEntries())
	var prob *httpx.Problem
	if !errors.As(err, &prob) || prob.Code != "port_taken" {
		t.Errorf("clash err = %v, want 409 port_taken", err)
	}

	// Discovery still refuses port 53, and ports still refuse 22, 80 and 443.
	for _, denied := range []struct {
		name string
		json string
		want string
	}{
		{"discovery 53", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"port":53}]}}`, "53 belongs to the host"},
		{"port 22", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":22,"from":["lan"]}]}}`, "22 belongs to the host"},
		{"port 80", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":80,"from":["lan"]}]}}`, "80 belongs to the host"},
		{"port 443", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":443,"from":["lan"]}]}}`, "443 belongs to the host"},
		{"loopback from", `{"version":"1.2","name":"a","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":53,"proto":"udp","from":["127.0.0.0/8"]}]}}`, "overlaps loopback"},
	} {
		if _, err := ParseManifest([]byte(denied.json), ""); err == nil || !strings.Contains(err.Error(), denied.want) {
			t.Errorf("%s: err = %v, want %q", denied.name, err, denied.want)
		}
	}
}

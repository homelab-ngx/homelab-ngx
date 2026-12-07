package stacks

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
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
	if m.Version != "1.0" || m.Name != "samba" || !m.Present || !m.HasSecretsBind || m.SecretsInEnv ||
		!m.Buildable || !m.HasNixpkgs || !m.HasHostModule || !m.ResolvesAddresses || !m.HasHostBuiltins || !m.GuessesIcons {
		t.Fatalf("unexpected v1 facts: %+v", m)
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
	again, err := decode(enc)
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
	if again, err := decode(encode(explicit)); err != nil || !slices.Equal(again.Health.Units, []string{"app.service"}) {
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
	if base.Ports[0].To != 1514 {
		t.Fatalf("stack_port -> To = %d, want 1514", base.Ports[0].To)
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
	if !equalNetGrants(base, withReasons) {
		t.Error("equalNetGrants returned false when only grant reasons changed")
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
		{"top-level routes", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","routes":[{"host":"a","port":80}]}`, "unknown field"},
		{"top-level gpu", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","gpu":true}`, "unknown field"},
		{"storage removed", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","storage":[]}`, "unknown field"},
		{"secrets removed", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","secrets":[]}`, "unknown field"},
		{"services.units renamed to with", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","units":["b.service"]}]}`, "unknown field"},
		{"ports.to renamed to stack_port", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":514,"to":1514,"from":["lan"]}]}}`, "unknown field"},
		{"env default refused", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","variables":[{"name":"X","kind":"env","default":"1"}]}`, "variables[0].default"},
		{"blank grant reason", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"a","port":80,"reason":"   "}]}}`, "grants.routes[0].reason"},
		{"multiline grant reason", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":8080,"from":["lan"],"reason":"line1\nline2"}]}}`, "grants.ports[0].reason"},
		{"service unit not in explicit health.units", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service"}],"health":{"units":["b.service"]}}`, "not in health.units"},
		{"duplicate with unit", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","with":["b.service"]},{"unit":"b.service"}]}`, "services[0].with[0]"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tc.in))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestFormatAndMigrateV1(t *testing.T) {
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

	// Migrate refuses v6 and rewrites v14 with no new grants.
	if _, err := MigrateManifest([]byte(`{"version":6,"name":"old"}`)); err == nil {
		t.Error("MigrateManifest accepted v6")
	}
	v14 := `{
	  "version": 14,
	  "name": "torrent",
	  "nixpkgs": "nixos-unstable",
	  "icon": "torrent",
	  "routes": [{ "host": "deluge", "port": 8112 }],
	  "services": [{ "unit": "deluged.service", "icon": "deluged", "label": "Deluge", "units": ["delugeweb.service"] }],
	  "health": { "units": ["deluged.service", "delugeweb.service"] }
	}`
	oldM := mustParse(t, v14)
	migBytes, err := MigrateManifest([]byte(v14))
	if err != nil {
		t.Fatalf("MigrateManifest: %v", err)
	}
	newM := mustParse(t, string(migBytes))
	if newM.Version != "1.0" {
		t.Fatalf("migrated version = %q, want 1.0", newM.Version)
	}
	if ng := NewGrants(oldM, newM); len(ng) != 0 {
		t.Errorf("migration asked for new grants: %+v", ng)
	}
	if ns := NewServices(oldM, newM); len(ns) != 0 {
		t.Errorf("migration asked for new services: %+v", ns)
	}
	if !strings.Contains(string(migBytes), `"with": ["delugeweb.service"]`) || strings.Contains(string(migBytes), `"health"`) {
		t.Errorf("unexpected migrated manifest:\n%s", migBytes)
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
	withoutReason := v1ManifestNode(v1Manifest{
		Version: "1.0", Name: "app",
		Grants: &v1Grants{Routes: []v1Route{{Host: "app", Port: 8080}}},
	})
	if got := minManifestMinor(withoutReason, syntheticSchema); got != 0 {
		t.Errorf("minManifestMinor without 1.1 field = %d, want 0", got)
	}
	withReason := v1ManifestNode(v1Manifest{
		Version: "1.0", Name: "app",
		Grants: &v1Grants{Routes: []v1Route{{Host: "app", Port: 8080, Reason: "Web UI."}}},
	})
	if got := minManifestMinor(withReason, syntheticSchema); got != 1 {
		t.Errorf("minManifestMinor with 1.1 field = %d, want 1", got)
	}

	// Rejected version forms: unsupported major, integer 16, decimal number,
	// malformed strings, missing version.
	bad := []string{
		`{"version":"2.0","name":"app","nixpkgs":"nixos-unstable"}`,
		`{"version":"0.1","name":"app","nixpkgs":"nixos-unstable"}`,
		`{"version":"1","name":"app","nixpkgs":"nixos-unstable"}`,
		`{"version":"1.0.0","name":"app","nixpkgs":"nixos-unstable"}`,
		`{"version":"1.01","name":"app","nixpkgs":"nixos-unstable"}`,
		`{"version":1.0,"name":"app","nixpkgs":"nixos-unstable"}`,
		`{"version":16,"name":"app","nixpkgs":"nixos-unstable"}`,
		`{"name":"app","nixpkgs":"nixos-unstable"}`,
	}
	for _, raw := range bad {
		if _, err := ParseManifest([]byte(raw)); err == nil {
			t.Errorf("ParseManifest accepted %s", raw)
		}
	}
}

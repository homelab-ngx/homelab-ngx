package stacks

import (
	"reflect"
	"strings"
	"testing"
)

const immichManifest = `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "routes": [{"host": "immich.example.com", "port": 2283, "max_body": "50GB"}],
    "gpu": true,
    "egress": [{"to": "host", "port": 25}]
  },
  "variables": [{"name": "PHOTOS", "kind": "path", "description": "Photo library", "required": true, "default": "/pool/immich", "mount": "/pool/immich"}],
  "health": {"units": ["immich-server.service"], "http": {"port": 2283, "path": "/api/server/ping"}}
}`

func mustParse(t *testing.T, s string) Manifest {
	t.Helper()
	m, err := ParseManifest([]byte(s), "example.com")
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	return m
}

func TestParseManifestAcceptsAFullManifestAndFillsDefaults(t *testing.T) {
	t.Parallel()
	m := mustParse(t, immichManifest)
	if eg := grantsOf[Egress](m.GrantEntries()); len(eg) == 0 || eg[0].Proto != "tcp" {
		t.Errorf("proto default = %+v, want tcp", eg)
	}
	min := mustParse(t, `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable"}`)
	if min.Health.Units == nil {
		t.Errorf("absent health.units must decode as empty, got %+v", min)
	}
}

func TestParseManifestNormalizesACIDRToItsNetwork(t *testing.T) {
	t.Parallel()
	m := mustParse(t, `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"egress":[{"to":"192.168.1.7/24","port":80}]}}`)
	if got := grantsOf[Egress](m.GrantEntries())[0].To; got != "192.168.1.0/24" {
		t.Errorf("to = %q, want 192.168.1.0/24", got)
	}
}

func TestParseManifestRejects(t *testing.T) {
	t.Parallel()
	base := func(extra string) string {
		return `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable"` + extra + `}`
	}
	tests := []struct {
		name, in, want string
	}{
		{"unknown field", base(`,"vpn":true`), "unknown field"},
		{"trailing data", base("") + "{}", "trailing data"},
		{"legacy integer version", `{"version":15,"name":"a","nixpkgs":"nixos-unstable"}`, "homelab stacks migrate"},
		{"future major version", `{"version":"2.0","name":"a","nixpkgs":"nixos-unstable"}`, "reads version 1.x"},
		{"without nixpkgs", `{"version":"1.0","name":"a"}`, "nixpkgs"},
		{"nixpkgs a branch name", `{"version":"1.0","name":"a","nixpkgs":"master"}`, "nixpkgs"},
		{"nixpkgs a short commit", `{"version":"1.0","name":"a","nixpkgs":"d4f25a3"}`, "nixpkgs"},
		{"env default refused", base(`,"variables":[{"name":"X","kind":"env","default":"1"}]`), "the value the stack's flake sets"},
		{"env type unknown", base(`,"variables":[{"name":"X","kind":"env","type":"date"}]`), "variables[0].type"},
		{"enum on a secret", base(`,"variables":[{"name":"X","kind":"secret","enum":["a"]}]`), "only for an env variable"},
		{"enum value twice", base(`,"variables":[{"name":"X","kind":"env","enum":["a","a"]}]`), "listed twice"},
		{"api scope unknown", base(`,"grants":{"api":["operator"]}`), "grants.api[0]"},
		{"api scope twice", base(`,"grants":{"api":["read","control","read"]}`), `grants.api[2]: "read" is listed twice`},
		{"name longer than 32 characters", `{"version":"1.0","name":"` + strings.Repeat("a", 33) + `","nixpkgs":"nixos-unstable"}`, "name"},
		{"name with upper case", `{"version":"1.0","name":"Immich","nixpkgs":"nixos-unstable"}`, "name"},
		{"a system field: the output name is fixed", base(`,"system":"a"`), "unknown field"},
		{"route host with a scheme", base(`,"grants":{"routes":[{"host":"https://x.example.com","port":80}]}`), "grants.routes[0].host"},
		{"route host twice", base(`,"grants":{"routes":[{"host":"x.example.com","port":80},{"host":"x.example.com","port":81}]}`), "listed twice"},
		{"route port zero", base(`,"grants":{"routes":[{"host":"x.example.com","port":0}]}`), "grants.routes[0].port"},
		{"route max_body free text", base(`,"grants":{"routes":[{"host":"x.example.com","port":80,"max_body":"50GB\n}"}]}`), "max_body"},
		{"path default relative", base(`,"variables":[{"name":"D","kind":"path","default":"pool/x","mount":"/x"}]`), "must be absolute"},
		{"path default parent step", base(`,"variables":[{"name":"D","kind":"path","default":"/pool/x/../../etc","mount":"/x"}]`), "plain path"},
		{"path default trailing slash", base(`,"variables":[{"name":"D","kind":"path","default":"/pool/x/","mount":"/x"}]`), "plain path"},
		{"path default with a bind option", base(`,"variables":[{"name":"D","kind":"path","default":"/pool/x:noidmap","mount":"/x"}]`), "plain path"},
		{"path default whole pool", base(`,"variables":[{"name":"D","kind":"path","default":"/pool","mount":"/x"}]`), "top-level"},
		{"path default host store", base(`,"variables":[{"name":"D","kind":"path","default":"/nix/store","mount":"/x"}]`), "under /nix"},
		{"path default another stack's state", base(`,"variables":[{"name":"D","kind":"path","default":"` + defaultStateDir + `/email","mount":"/x"}]`), "under " + defaultStateDir},
		{"path mount over the store", base(`,"variables":[{"name":"D","kind":"path","mount":"/nix/store"}]`), "under /nix"},
		{"path mount root", base(`,"variables":[{"name":"D","kind":"path","mount":"/"}]`), "mount point"},
		{"path mount twice", base(`,"variables":[{"name":"A","kind":"path","mount":"/x"},{"name":"B","kind":"path","mount":"/x"}]`), "used twice"},
		{"egress hostname", base(`,"grants":{"egress":[{"to":"router.lan","port":80}]}`), "grants.egress[0].to"},
		{"egress everything", base(`,"grants":{"egress":[{"to":"0.0.0.0/0","port":80}]}`), "every address"},
		{"egress proto", base(`,"grants":{"egress":[{"to":"host","port":80,"proto":"icmp"}]}`), "grants.egress[0].proto"},
		{"port the host owns", base(`,"grants":{"ports":[{"port":443,"from":["192.168.1.0/24"]}]}`), "belongs to the host"},
		{"port without clients", base(`,"grants":{"ports":[{"port":32400}]}`), "grants.ports[0].from"},
		{"port open to everyone", base(`,"grants":{"ports":[{"port":32400,"from":["0.0.0.0/0"]}]}`), "every address"},
		{"port from IPv6", base(`,"grants":{"ports":[{"port":32400,"from":["fd00::/64"]}]}`), "IPv4 CIDR"},
		{"port listed twice", base(`,"grants":{"ports":[{"port":32400,"from":["192.168.1.0/24"]},{"port":32400,"stack_port":1,"from":["192.168.1.0/24"]}]}`), "listed twice"},
		{"port target negative", base(`,"grants":{"ports":[{"port":32400,"stack_port":-1,"from":["192.168.1.0/24"]}]}`), "grants.ports[0].stack_port"},
		{"health unit without suffix", base(`,"health":{"units":["immich-server"]}`), "health.units[0]"},
		{"health units shown under one name", `{"version":"1.0","name":"media","nixpkgs":"nixos-unstable","health":{"units":["media-x.service","x.service"]}}`, "both shown as media-x.service"},
		{"health path relative", base(`,"health":{"http":{"port":80,"path":"ping"}}`), "health.http.path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tt.in), "example.com")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestGrantsListsEveryRequest(t *testing.T) {
	t.Parallel()
	got := mustParse(t, immichManifest).Grants()
	want := []Grant{
		{Key: "route:immich.example.com", Kind: GrantRoute, Subject: "immich.example.com", Fields: []GrantField{{Name: "port", Value: "2283"}, {Name: "max_body", Value: "50GB"}}},
		{Key: "storage:PHOTOS", Kind: GrantStorage, Subject: "PHOTOS", Fields: []GrantField{{Name: "mount", Value: "/pool/immich"}, {Name: "mode", Value: "read-write"}, {Name: "default", Value: "/pool/immich"}}},
		{Key: "gpu", Kind: GrantGPU, Subject: "/dev/dri", Fields: []GrantField{}},
		{Key: "egress:host:25/tcp", Kind: GrantEgress, Subject: "host", Fields: []GrantField{{Name: "port", Value: "25/tcp"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Grants = %v, want %v", got, want)
	}
}

func TestNewGrants(t *testing.T) {
	t.Parallel()
	approved := mustParse(t, immichManifest)

	t.Run("nothing approved yet: everything is new", func(t *testing.T) {
		if got := NewGrants(Manifest{}, approved); len(got) != 4 {
			t.Errorf("got %v, want all four grants", got)
		}
	})
	t.Run("same grants with a new port, body limit and health check need no approval", func(t *testing.T) {
		next := mustParse(t, strings.NewReplacer(`"port": 2283, "max_body": "50GB"`, `"port": 3001`, `"immich-server.service"`, `"other.service"`).Replace(immichManifest))
		if got := NewGrants(approved, next); len(got) != 0 {
			t.Errorf("got %v, want none", got)
		}
	})
	t.Run("dropping grants needs no approval", func(t *testing.T) {
		if got := NewGrants(approved, mustParse(t, `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable"}`)); len(got) != 0 {
			t.Errorf("got %v, want none", got)
		}
	})
	t.Run("read-write to read-only needs no approval, the reverse does", func(t *testing.T) {
		ro := mustParse(t, strings.Replace(immichManifest, `"mount": "/pool/immich"`, `"mount": "/pool/immich", "read_only": true`, 1))
		if got := NewGrants(approved, ro); len(got) != 0 {
			t.Errorf("rw -> ro: got %v, want none", got)
		}
		got := NewGrants(ro, approved)
		if len(got) != 1 || got[0].Kind != GrantStorage {
			t.Errorf("ro -> rw: got %v, want the storage grant", got)
		}
	})
	t.Run("each added request is reported", func(t *testing.T) {
		next := mustParse(t, `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable",
			"grants":{
				"routes":[{"host":"immich.example.com","port":2283},{"host":"photos.example.net","port":2283}],
				"gpu":true,
				"egress":[{"to":"host","port":25},{"to":"192.168.1.102/32","port":1883}]
			},
			"variables":[{"name":"PHOTOS","kind":"path","mount":"/srv/photos"}]}`)
		got := NewGrants(approved, next)
		want := []Grant{
			{Key: "route:photos.example.net", Kind: GrantRoute, Subject: "photos.example.net", Fields: []GrantField{{Name: "port", Value: "2283"}}},
			{Key: "storage:PHOTOS", Kind: GrantStorage, Subject: "PHOTOS", Fields: []GrantField{{Name: "mount", Value: "/srv/photos"}, {Name: "mode", Value: "read-write"}}},
			{Key: "egress:192.168.1.102/32:1883/tcp", Kind: GrantEgress, Subject: "192.168.1.102/32", Fields: []GrantField{{Name: "port", Value: "1883/tcp"}}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})
	t.Run("gpu added", func(t *testing.T) {
		noGPU := mustParse(t, strings.Replace(immichManifest, `"gpu": true`, `"gpu": false`, 1))
		got := NewGrants(noGPU, approved)
		if len(got) != 1 || got[0].Kind != GrantGPU {
			t.Errorf("got %v, want the gpu grant", got)
		}
	})
}

const mediaManifest = `{
  "version": "1.0",
  "name": "media",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "ports": [
      {"port": 32400, "from": ["192.168.1.0/24"]},
      {"port": 8554, "from": ["192.168.1.102/32"]}
    ],
    "containers": true
  }
}`

func TestPortsAndContainers(t *testing.T) {
	t.Parallel()
	m := mustParse(t, mediaManifest)
	if p := grantsOf[Port](m.GrantEntries())[0]; p.To != 32400 || p.Proto != "tcp" {
		t.Errorf("defaults not filled: %+v", p)
	}
	if got := grantsOf[Port](mustParse(t, `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":1,"from":["192.168.1.7/24"]}]}}`).GrantEntries())[0].From[0]; got != "192.168.1.0/24" {
		t.Errorf("from = %q, want 192.168.1.0/24", got)
	}
	want := []Grant{
		{Key: "port:32400/tcp", Kind: GrantPort, Subject: "32400/tcp", Fields: []GrantField{{Name: "from", Value: "192.168.1.0/24"}, {Name: "stack_port", Value: "32400"}}},
		{Key: "port:8554/tcp", Kind: GrantPort, Subject: "8554/tcp", Fields: []GrantField{{Name: "from", Value: "192.168.1.102/32"}, {Name: "stack_port", Value: "8554"}}},
		{Key: "containers", Kind: GrantContainers, Subject: "podman", Fields: []GrantField{{Name: "syscalls", Value: "bpf, add_key, keyctl"}}},
	}
	if got := m.Grants(); !reflect.DeepEqual(got, want) {
		t.Errorf("Grants = %v, want %v", got, want)
	}

	t.Run("narrower clients need no approval, wider ones and a new target do", func(t *testing.T) {
		narrower := mustParse(t, strings.Replace(mediaManifest, "192.168.1.0/24", "192.168.1.0/25", 1))
		if got := NewGrants(m, narrower); len(got) != 0 {
			t.Errorf("narrower: got %v, want none", got)
		}
		if got := NewGrants(narrower, m); len(got) != 1 || got[0].Kind != GrantPort {
			t.Errorf("wider: got %v, want the port grant", got)
		}
		moved := mustParse(t, strings.Replace(mediaManifest, `"port": 8554,`, `"port": 8554, "stack_port": 9554,`, 1))
		if got := NewGrants(m, moved); len(got) != 1 || got[0].Subject != "8554/tcp" || !reflect.DeepEqual(got[0].Fields, []GrantField{{Name: "from", Value: "192.168.1.102/32"}, {Name: "stack_port", Value: "9554"}}) {
			t.Errorf("new target: got %+v", got)
		}
	})
	t.Run("containers added", func(t *testing.T) {
		without := mustParse(t, strings.Replace(mediaManifest, `"containers": true`, `"containers": false`, 1))
		if got := NewGrants(without, m); len(got) != 1 || got[0].Kind != GrantContainers {
			t.Errorf("got %v, want the containers grant", got)
		}
	})
}

func TestAPIGrants(t *testing.T) {
	t.Parallel()
	m := mustParse(t, `{"version":"1.0","name":"ha","nixpkgs":"nixos-unstable","grants":{"api":["read","control"]}}`)
	want := []Grant{
		{Key: "api:read", Kind: GrantAPI, Subject: "read", Fields: []GrantField{}},
		{Key: "api:control", Kind: GrantAPI, Subject: "control", Fields: []GrantField{}},
	}
	if got := m.Grants(); !reflect.DeepEqual(got, want) {
		t.Errorf("Grants = %v, want %v", got, want)
	}
	if !m.HasAPI(APIRead) || !m.HasAPI(APIControl) {
		t.Errorf("scopes not granted: %v", grantsOf[APIGrant](m.GrantEntries()))
	}

	t.Run("an empty list is no api and encodes without api", func(t *testing.T) {
		t.Parallel()
		empty := mustParse(t, `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"api":[]}}`)
		if len(grantsOf[APIGrant](empty.GrantEntries())) != 0 || strings.Contains(encode(empty), "api") {
			t.Errorf("api = %#v, encoded %s", grantsOf[APIGrant](empty.GrantEntries()), encode(empty))
		}
	})
	t.Run("a new scope needs approval, dropping one does not", func(t *testing.T) {
		t.Parallel()
		read := mustParse(t, `{"version":"1.0","name":"ha","nixpkgs":"nixos-unstable","grants":{"api":["read"]}}`)
		got := NewGrants(read, m)
		if want := []Grant{{Key: "api:control", Kind: GrantAPI, Subject: "control", Fields: []GrantField{}}}; !reflect.DeepEqual(got, want) {
			t.Errorf("read -> read+control: got %v, want %v", got, want)
		}
		if got := NewGrants(m, read); len(got) != 0 {
			t.Errorf("read+control -> read: got %v, want none", got)
		}
		if got := NewGrants(Manifest{}, m); !reflect.DeepEqual(got, m.Grants()) {
			t.Errorf("nothing approved: got %v, want every scope", got)
		}
		if got := NewGrants(m, mustParse(t, `{"version":"1.0","name":"ha","nixpkgs":"nixos-unstable","grants":{"api":["control","read"]}}`)); len(got) != 0 {
			t.Errorf("reordered: got %v, want none", got)
		}
	})
}

func TestParseManifestVariablesAndNixpkgs(t *testing.T) {
	t.Parallel()
	m := mustParse(t, `{"version":"1.0","name":"ha","nixpkgs":"nixos-26.11","variables":[
		{"name":"LOG_LEVEL","kind":"env","description":"How much to log","enum":["debug","info"]},
		{"name":"PORT","kind":"env","type":"number"},
		{"name":"PASSWORD","kind":"secret","required":true}]}`)
	if m.Nixpkgs != "nixos-26.11" || m.Variables[0].Enum[1] != "info" || m.Variables[1].Type != TypeNumber {
		t.Errorf("got %+v", m)
	}
	for _, ok := range []string{"nixos-unstable", "nixos-26.05", strings.Repeat("a", 40)} {
		if !ValidNixpkgs(ok) {
			t.Errorf("%s refused", ok)
		}
	}
}

// A pool is under /var, which no stack is otherwise given.
func TestHostPathUnderMountRoot(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"/var/mnt/pool/media", "/var/mnt/tank/a/b", "/srv/media"} {
		if err := validHostPath(p, ""); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	for p, want := range map[string]string{
		"/var/mnt/pool":       "whole pool",
		"/var/mnt":            "under /var",
		"/var/lib/x":          "under /var",
		"/var/mnt/pool/../x":  "plain path",
		"/var/mntx/pool/data": "under /var",
	} {
		if err := validHostPath(p, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", p, err, want)
		}
	}
}

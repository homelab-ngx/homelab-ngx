package stacks

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

func TestGrantKindsTable(t *testing.T) {
	t.Parallel()

	type invalidCase struct {
		name     string
		manifest string
		wantErr  string
	}
	type kindCase struct {
		kind        StackGrantKind
		manifest    string
		wantGrants  []Grant
		wantMayFail bool
		wantRestart bool
		nonKeyEdit  string // manifest whose grant keys must equal manifest's
		added       string // manifest that adds one grant of this kind on top of manifest
		wantAdded   string // expected key of the added grant (or subject if same)
		narrowed    string // optional: manifest covered by manifest (0 NewGrants)
		widened     string // optional: manifest NOT covered by manifest (1 NewGrant with same key)
		emptyJSON   string // optional: manifest with empty/false grant that must normalize away
		invalid     []invalidCase
	}

	cases := []kindCase{
		{
			kind: GrantRoute,
			manifest: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"routes": [{"host": "app.home.example", "port": 8080, "max_body": "50GB", "reason": "Web UI."}]}
			}`,
			wantGrants: []Grant{{
				Key: "route:app.home.example", Kind: GrantRoute, Subject: "app.home.example",
				Fields: []GrantField{{Name: GrantFieldPort, Value: "8080"}, {Name: GrantFieldMaxBody, Value: "50GB"}},
				Reason: "Web UI.",
			}},
			nonKeyEdit: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"routes": [{"host": "app.home.example", "port": 9090, "max_body": "100GB"}]}
			}`,
			added: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"routes": [
					{"host": "app.home.example", "port": 8080, "max_body": "50GB", "reason": "Web UI."},
					{"host": "admin.home.example", "port": 8081}
				]}
			}`,
			wantAdded: "route:admin.home.example",
			narrowed: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"routes": [{"host": "app.home.example", "port": 9090}]}
			}`,
			emptyJSON: `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"routes":[]}}`,
			invalid: []invalidCase{
				{"bad host", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"bad host","port":80}]}}`, "grants.routes[0].host"},
				{"bad port", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"app.home.example","port":70000}]}}`, "grants.routes[0].port"},
				{"bad max_body", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"app.home.example","port":80,"max_body":"huge"}]}}`, "grants.routes[0].max_body"},
				{"duplicate host", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"app.home.example","port":80},{"host":"app.home.example","port":81}]}}`, "grants.routes[1].host"},
			},
		},
		{
			kind: GrantStorage,
			manifest: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"variables": [
					{"name": "DATA", "kind": "path", "description": "App data.", "required": true, "mount": "/data", "default": "/pool/app/data"}
				]
			}`,
			wantGrants: []Grant{{
				Key: "storage:DATA", Kind: GrantStorage, Subject: "DATA",
				Fields: []GrantField{
					{Name: GrantFieldMount, Value: "/data"},
					{Name: GrantFieldMode, Value: "read-write"},
					{Name: GrantFieldDefault, Value: "/pool/app/data"},
				},
			}},
			wantMayFail: true,
			wantRestart: true,
			nonKeyEdit: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"variables": [
					{"name": "DATA", "kind": "path", "description": "Updated description.", "required": true, "mount": "/data", "default": "/pool/app/data"}
				]
			}`,
			added: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"variables": [
					{"name": "DATA", "kind": "path", "description": "App data.", "required": true, "mount": "/data", "default": "/pool/app/data"},
					{"name": "MEDIA", "kind": "path", "description": "Media.", "required": false, "mount": "/media", "read_only": true}
				]
			}`,
			wantAdded: "storage:MEDIA",
			narrowed: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"variables": [
					{"name": "DATA", "kind": "path", "description": "App data.", "required": true, "mount": "/data", "read_only": true, "default": "/pool/app/data"}
				]
			}`,
			widened: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"variables": [
					{"name": "DATA", "kind": "path", "description": "App data.", "required": true, "mount": "/other", "default": "/pool/app/data"}
				]
			}`,
			invalid: []invalidCase{
				{"missing mount", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","variables":[{"name":"DATA","kind":"path","description":"d","required":true}]}`, "variables[0].mount"},
				{"reserved mount", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","variables":[{"name":"DATA","kind":"path","description":"d","required":true,"mount":"/nix/store"}]}`, "variables[0].mount"},
				{"duplicate mount", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","variables":[{"name":"A","kind":"path","description":"d","required":true,"mount":"/data"},{"name":"B","kind":"path","description":"d","required":true,"mount":"/data"}]}`, "variables[1].mount"},
			},
		},
		{
			kind: GrantGPU,
			manifest: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"gpu": true}
			}`,
			wantGrants: []Grant{{
				Key: "gpu", Kind: GrantGPU, Subject: "/dev/dri",
				Fields: []GrantField{},
			}},
			wantMayFail: true,
			wantRestart: true,
			nonKeyEdit: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"gpu": true}
			}`,
			emptyJSON: `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"gpu":false}}`,
		},
		{
			kind: GrantEgress,
			manifest: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"egress": [{"to": "192.168.1.7/24", "port": 5432, "reason": "Database."}]}
			}`,
			wantGrants: []Grant{{
				Key: "egress:192.168.1.0/24:5432/tcp", Kind: GrantEgress, Subject: "192.168.1.0/24",
				Fields: []GrantField{{Name: GrantFieldPort, Value: "5432/tcp"}},
				Reason: "Database.",
			}},
			nonKeyEdit: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"egress": [{"to": "192.168.1.0/24", "port": 5432, "reason": "Changed reason."}]}
			}`,
			added: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"egress": [
					{"to": "192.168.1.0/24", "port": 5432, "reason": "Database."},
					{"to": "host", "port": 25, "proto": "tcp"}
				]}
			}`,
			wantAdded: "egress:host:25/tcp",
			emptyJSON: `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"egress":[]}}`,
			invalid: []invalidCase{
				{"bad to", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"egress":[{"to":"not-a-cidr","port":80}]}}`, "grants.egress[0].to"},
				{"bad proto", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"egress":[{"to":"host","port":80,"proto":"icmp"}]}}`, "grants.egress[0].proto"},
				{"bad port", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"egress":[{"to":"host","port":0}]}}`, "grants.egress[0].port"},
				{"undeclared var", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"egress":[{"to":"$NOPE","port":80}]}}`, "grants.egress[0].to"},
			},
		},
		{
			kind: GrantPort,
			manifest: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"ports": [{"port": 32400, "stack_port": 32400, "from": ["192.168.1.0/24"], "reason": "Plex."}]}
			}`,
			wantGrants: []Grant{{
				Key: "port:32400/tcp", Kind: GrantPort, Subject: "32400/tcp",
				Fields: []GrantField{{Name: GrantFieldFrom, Value: "192.168.1.0/24"}, {Name: GrantFieldStackPort, Value: "32400"}},
				Reason: "Plex.",
			}},
			nonKeyEdit: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"ports": [{"port": 32400, "stack_port": 32401, "from": ["192.168.1.0/24"]}]}
			}`,
			added: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"ports": [
					{"port": 32400, "from": ["192.168.1.0/24"], "reason": "Plex."},
					{"port": 22000, "proto": "udp", "from": ["lan"]}
				]}
			}`,
			wantAdded: "port:22000/udp",
			narrowed: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"ports": [{"port": 32400, "from": ["192.168.1.5/32"]}]}
			}`,
			widened: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"ports": [{"port": 32400, "from": ["192.168.1.0/24", "lan"]}]}
			}`,
			emptyJSON: `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[]}}`,
			invalid: []invalidCase{
				{"denied port 22", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":22,"from":["lan"]}]}}`, "grants.ports[0].port: 22 belongs to the host"},
				{"denied port 80", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":80,"from":["lan"]}]}}`, "grants.ports[0].port: 80 belongs to the host"},
				{"denied port 443", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":443,"from":["lan"]}]}}`, "grants.ports[0].port: 443 belongs to the host"},
				{"loopback host from", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":53,"proto":"udp","from":["127.0.0.1/32"]}]}}`, "overlaps loopback"},
				{"loopback range from", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":53,"proto":"udp","from":["127.0.0.0/8"]}]}}`, "overlaps loopback"},
				{"supernet overlapping loopback", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":53,"proto":"udp","from":["120.0.0.0/5"]}]}}`, "overlaps loopback"},
				{"empty from", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":8080,"from":[]}]}}`, "grants.ports[0].from"},
				{"duplicate port", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":8080,"from":["lan"]},{"port":8080,"from":["lan"]}]}}`, "grants.ports[1]"},
			},
		},
		{
			kind: GrantDiscovery,
			manifest: `{
				"version": "1.0", "name": "media", "nixpkgs": "nixos-unstable",
				"grants": {"discovery": [{"protocol": "ssdp"}, {"port": 21027}]}
			}`,
			wantGrants: []Grant{
				{
					Key: "discovery:ssdp", Kind: GrantDiscovery, Subject: "ssdp",
					Fields: []GrantField{{Name: GrantFieldGroup, Value: "239.255.255.250:1900"}, {Name: GrantFieldMode, Value: "searches, announcements"}},
				},
				{
					Key: "discovery:21027", Kind: GrantDiscovery, Subject: "21027/udp",
					Fields: []GrantField{{Name: GrantFieldMode, Value: "broadcast"}},
				},
			},
			nonKeyEdit: `{
				"version": "1.0", "name": "media", "nixpkgs": "nixos-unstable",
				"grants": {"discovery": [{"protocol": "ssdp", "reason": "DLNA."}, {"port": 21027, "reason": "Sync."}]}
			}`,
			added: `{
				"version": "1.0", "name": "media", "nixpkgs": "nixos-unstable",
				"grants": {"discovery": [{"protocol": "ssdp"}, {"port": 21027}, {"protocol": "gdm"}]}
			}`,
			wantAdded: "discovery:gdm",
			emptyJSON: `{"version":"1.0","name":"media","nixpkgs":"nixos-unstable","grants":{"discovery":[]}}`,
			invalid: []invalidCase{
				{"DHCP", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"port":67}]}}`, "grants.discovery[0].port: 67 belongs to the host"},
				{"DNS", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"port":53}]}}`, "belongs to the host"},
				{"duplicate port", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"port":21027},{"port":21027}]}}`, "grants.discovery[1].port: 21027 is listed twice"},
				{"neither", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{}]}}`, "grants.discovery[0].port"},
				{"unknown protocol", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"protocol":"mdns"}]}}`, `grants.discovery[0].protocol: "mdns" is not one of gdm, ssdp, wsd`},
				{"both port and protocol", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"protocol":"wsd","port":3702}]}}`, "grants.discovery[0]: give a port or a protocol, not both"},
				{"duplicate protocol", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"protocol":"wsd"},{"protocol":"wsd"}]}}`, "grants.discovery[1].protocol: wsd is listed twice"},
			},
		},
		{
			kind: GrantAnnounce,
			manifest: `{
				"version": "1.0", "name": "samba", "nixpkgs": "nixos-unstable",
				"grants": {
					"ports": [{"port": 445, "from": ["lan"]}],
					"announce": [
						{"type": "_smb._tcp", "port": 445},
						{"name": "Samba", "type": "_device-info._tcp", "txt": ["model=RackMac"]}
					]
				}
			}`,
			wantGrants: []Grant{
				{
					Key: "announce:_smb._tcp", Kind: GrantAnnounce, Subject: "_smb._tcp",
					Fields: []GrantField{{Name: GrantFieldName, Value: ""}, {Name: GrantFieldPort, Value: "445"}},
				},
				{
					Key: "announce:_device-info._tcp:Samba", Kind: GrantAnnounce, Subject: "_device-info._tcp",
					Fields: []GrantField{{Name: GrantFieldName, Value: "Samba"}, {Name: GrantFieldTXT, Value: "model=RackMac"}},
				},
			},
			nonKeyEdit: `{
				"version": "1.0", "name": "samba", "nixpkgs": "nixos-unstable",
				"grants": {
					"ports": [{"port": 445, "from": ["lan"]}],
					"announce": [
						{"type": "_smb._tcp", "port": 445, "reason": "Finder."},
						{"name": "Samba", "type": "_device-info._tcp", "txt": ["model=Xserve"]}
					]
				}
			}`,
			added: `{
				"version": "1.0", "name": "samba", "nixpkgs": "nixos-unstable",
				"grants": {
					"ports": [{"port": 445, "from": ["lan"]}],
					"announce": [
						{"type": "_smb._tcp", "port": 445},
						{"name": "Samba", "type": "_device-info._tcp", "txt": ["model=RackMac"]},
						{"name": "Backups", "type": "_adisk._tcp", "txt": ["sys=waMa=0"]}
					]
				}
			}`,
			wantAdded: "announce:_adisk._tcp:Backups",
			widened: `{
				"version": "1.0", "name": "samba", "nixpkgs": "nixos-unstable",
				"grants": {
					"ports": [{"port": 445, "from": ["lan"]}],
					"announce": [
						{"type": "_smb._tcp", "port": 445},
						{"name": "Samba", "type": "_device-info._tcp", "txt": ["model=Xserve"]}
					]
				}
			}`,
			emptyJSON: `{"version":"1.0","name":"samba","nixpkgs":"nixos-unstable","grants":{"announce":[]}}`,
			invalid: func() []invalidCase {
				base := `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":445,"from":["lan"]},{"port":5353,"proto":"udp","from":["192.168.1.0/24"]}],"announce":[%s]}}`
				raw := []struct{ name, entries, want string }{
					{"bad type", `{"type":"smb._tcp","port":445}`, `grants.announce[0].type: "smb._tcp" must be _name._tcp`},
					{"service list", `{"type":"_services._dns-sd._udp","port":445}`, "grants.announce[0].type"},
					{"long type", `{"type":"_abcdefghijklmnop._tcp","port":445}`, "grants.announce[0].type"},
					{"no port grant", `{"type":"_http._tcp","port":8080}`, "grants.announce[0].port: announcing port 8080 needs a ports grant from lan on host port 8080/tcp"},
					{"wrong protocol", `{"type":"_smb._udp","port":445}`, "needs a ports grant from lan on host port 445/udp"},
					{"not from lan", `{"type":"_x._udp","port":5353}`, "needs a ports grant from lan"},
					{"metadata with port", `{"type":"_adisk._tcp","port":445}`, "grants.announce[0].port: _adisk._tcp describes another service and takes no port"},
					{"control in name", `{"name":"a\nb","type":"_smb._tcp","port":445}`, "grants.announce[0].name"},
					{"long name", `{"name":"` + strings.Repeat("a", 64) + `","type":"_smb._tcp","port":445}`, "grants.announce[0].name"},
					{"txt without key", `{"type":"_smb._tcp","port":445,"txt":["=x"]}`, "grants.announce[0].txt[0]"},
					{"txt newline", `{"type":"_smb._tcp","port":445,"txt":["a=b\nc"]}`, "grants.announce[0].txt[0]: no control characters"},
					{"txt non-ascii key", `{"type":"_smb._tcp","port":445,"txt":["é=b"]}`, "must be printable ASCII"},
					{"duplicate txt key", `{"type":"_smb._tcp","port":445,"txt":["a=1","A=2"]}`, `grants.announce[0].txt[1]: the key "A" is given twice`},
					{"txt entry too long", `{"type":"_smb._tcp","port":445,"txt":["a=` + strings.Repeat("x", 254) + `"]}`, "at most 255 bytes"},
					{"txt total too long", `{"type":"_smb._tcp","port":445,"txt":["a=` + strings.Repeat("x", 250) + `","b=` + strings.Repeat("x", 250) + `","c=` + strings.Repeat("x", 250) + `","d=` + strings.Repeat("x", 250) + `","e=` + strings.Repeat("x", 250) + `"]}`, "at most 1024 bytes in all"},
					{"duplicate announce", `{"type":"_smb._tcp","port":445},{"type":"_smb._tcp","port":445}`, "grants.announce[1]: the stack's name as _smb._tcp is listed twice"},
				}
				out := make([]invalidCase, len(raw))
				for i, r := range raw {
					out[i] = invalidCase{name: r.name, manifest: fmt.Sprintf(base, r.entries), wantErr: r.want}
				}
				return out
			}(),
		},
		{
			kind: GrantContainers,
			manifest: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"containers": true}
			}`,
			wantGrants: []Grant{{
				Key: "containers", Kind: GrantContainers, Subject: "podman",
				Fields: []GrantField{{Name: GrantFieldSyscalls, Value: "bpf, add_key, keyctl"}},
			}},
			wantMayFail: true,
			wantRestart: true,
			nonKeyEdit: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"containers": true}
			}`,
			emptyJSON: `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"containers":false}}`,
		},
		{
			kind: GrantAPI,
			manifest: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"api": ["read"]}
			}`,
			wantGrants: []Grant{{
				Key: "api:read", Kind: GrantAPI, Subject: "read",
				Fields: []GrantField{},
			}},
			wantRestart: true,
			nonKeyEdit: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"api": ["read"]}
			}`,
			added: `{
				"version": "1.0", "name": "app", "nixpkgs": "nixos-unstable",
				"grants": {"api": ["read", "control"]}
			}`,
			wantAdded: "api:control",
			emptyJSON: `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"api":[]}}`,
			invalid: []invalidCase{
				{"unknown scope", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"api":["admin"]}}`, "grants.api[0]"},
				{"duplicate scope", `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"api":["read","read"]}}`, "grants.api[1]"},
			},
		},
	}

	// Ensure the table covers every registered grant kind.
	gotKinds := make([]StackGrantKind, len(cases))
	for i, c := range cases {
		gotKinds[i] = c.kind
	}
	wantKinds := allGrantKinds()
	if !slices.Equal(gotKinds, wantKinds) {
		t.Fatalf("table kinds = %v, want registered kinds %v", gotKinds, wantKinds)
	}

	grantsOfKind := func(m Manifest, k StackGrantKind) []Grant {
		var out []Grant
		for _, g := range m.Grants() {
			if StackGrantKind(g.Kind) == k {
				out = append(out, g)
			}
		}
		return out
	}

	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			spec := grantKindByKind[tc.kind]
			m := mustParse(t, tc.manifest)

			// Round-trip through encode -> ParseManifest.
			encoded := encode(m)
			again := mustParse(t, encoded)
			if !reflect.DeepEqual(again, m) {
				t.Errorf("round-trip changed manifest:\ngot  %+v\nwant %+v", again, m)
			}

			// Grants(), MayFail, RequiresRestart, and closed FieldNames.
			got := grantsOfKind(m, tc.kind)
			if !reflect.DeepEqual(got, tc.wantGrants) {
				t.Fatalf("Grants() = %+v, want %+v", got, tc.wantGrants)
			}
			for _, g := range got {
				if g.MayFail() != tc.wantMayFail {
					t.Errorf("MayFail() = %v, want %v", g.MayFail(), tc.wantMayFail)
				}
				if g.RequiresRestart() != tc.wantRestart {
					t.Errorf("RequiresRestart() = %v, want %v", g.RequiresRestart(), tc.wantRestart)
				}
				for _, f := range g.Fields {
					if !slices.Contains(spec.FieldNames, f.Name) {
						t.Errorf("field %q emitted by %s is not declared in spec.FieldNames (%v)", f.Name, tc.kind, spec.FieldNames)
					}
				}
			}

			// Non-key edits keep GrantKey stable.
			edited := mustParse(t, tc.nonKeyEdit)
			var baseKeys, editKeys []string
			for _, g := range got {
				baseKeys = append(baseKeys, g.Key)
			}
			for _, g := range grantsOfKind(edited, tc.kind) {
				editKeys = append(editKeys, g.Key)
			}
			if !slices.Equal(editKeys, baseKeys) {
				t.Errorf("keys changed after non-key edit: %v -> %v", baseKeys, editKeys)
			}

			// Same manifest asks for nothing new; empty approved asks for everything.
			if ng := NewGrants(m, m); len(ng) != 0 {
				t.Errorf("NewGrants(m, m) = %+v", ng)
			}
			if ng := NewGrants(Manifest{}, m); !reflect.DeepEqual(ng, m.Grants()) {
				t.Errorf("NewGrants(empty, m) = %+v, want %+v", ng, m.Grants())
			}

			// Adding and dropping a grant.
			if tc.added != "" {
				more := mustParse(t, tc.added)
				ng := NewGrants(m, more)
				if len(ng) != 1 || ng[0].Key != tc.wantAdded {
					t.Errorf("NewGrants(base, added) = %+v, want key %q", ng, tc.wantAdded)
				}
				if ng := NewGrants(more, m); len(ng) != 0 {
					t.Errorf("NewGrants(added, base) = %+v, want none", ng)
				}
				changes := grantChanges(m, more)
				if !slices.ContainsFunc(changes, func(c StackGrantChange) bool {
					return c.Change == GrantChangeAdded && c.Key == tc.wantAdded && c.NeedsApproval
				}) {
					t.Errorf("grantChanges(base, added) = %+v", changes)
				}
				dropped := grantChanges(more, m)
				if !slices.ContainsFunc(dropped, func(c StackGrantChange) bool {
					return c.Change == GrantChangeRemoved && c.Key == tc.wantAdded && !c.NeedsApproval
				}) {
					t.Errorf("grantChanges(added, base) = %+v", dropped)
				}
			}

			// Narrowing stays covered; widening requires approval.
			if tc.narrowed != "" {
				nar := mustParse(t, tc.narrowed)
				if ng := NewGrants(m, nar); len(ng) != 0 {
					t.Errorf("NewGrants(base, narrowed) = %+v, want none", ng)
				}
				changes := grantChanges(m, nar)
				for _, c := range changes {
					if c.NeedsApproval {
						t.Errorf("narrowed change unexpectedly needs approval: %+v", c)
					}
				}
			}
			if tc.widened != "" {
				wide := mustParse(t, tc.widened)
				ng := NewGrants(m, wide)
				if len(ng) == 0 {
					t.Errorf("NewGrants(base, widened) = empty, want approval")
				}
				changes := grantChanges(m, wide)
				if !slices.ContainsFunc(changes, func(c StackGrantChange) bool { return c.NeedsApproval }) {
					t.Errorf("widened change did not set NeedsApproval: %+v", changes)
				}
			}

			// Decline filter and EqualGrant.
			declinedKey := got[0].Key
			filtered := filterManifest(m, []string{declinedKey})
			if slices.ContainsFunc(filtered.Grants(), func(g Grant) bool { return g.Key == declinedKey }) {
				t.Errorf("filterManifest kept declined key %q", declinedKey)
			}
			if equalGrantEntries(entriesOfKind(m.GrantEntries(), tc.kind), entriesOfKind(filtered.GrantEntries(), tc.kind)) {
				t.Errorf("equalGrantEntries returned true after declining %q", declinedKey)
			}
			if !equalGrantEntries(entriesOfKind(m.GrantEntries(), tc.kind), entriesOfKind(again.GrantEntries(), tc.kind)) {
				t.Errorf("equalGrantEntries returned false for identical round-tripped entries")
			}

			// Empty/false JSON normalizes away.
			if tc.emptyJSON != "" {
				plain := mustParse(t, tc.emptyJSON)
				if len(entriesOfKind(plain.GrantEntries(), tc.kind)) != 0 {
					t.Errorf("empty %s still produced entries", tc.kind)
				}
				if spec.JSONKey != "" && strings.Contains(encode(plain), `"`+spec.JSONKey+`"`) {
					t.Errorf("empty %s was not omitted from encoded JSON: %s", tc.kind, encode(plain))
				}
			}

			// Invalid manifests are rejected with the expected message.
			for _, inv := range tc.invalid {
				t.Run("invalid/"+inv.name, func(t *testing.T) {
					_, err := ParseManifest([]byte(inv.manifest), "")
					if err == nil || !strings.Contains(err.Error(), inv.wantErr) {
						t.Errorf("err = %v, want substring %q", err, inv.wantErr)
					}
				})
			}
		})
	}

	// All 9 kinds in one manifest appear in canonical order with stable keys.
	all := mustParse(t, `{
		"version": "1.0", "name": "all", "nixpkgs": "nixos-unstable",
		"grants": {
			"routes": [{"host": "app.home.example", "port": 8080}],
			"gpu": true,
			"egress": [
				{"to": "host", "port": 25, "proto": "tcp"},
				{"to": "$PEER", "port": 1883, "proto": "tcp"},
				{"to": "10.0.0.5/32", "port": 53, "proto": "udp"}
			],
			"ports": [
				{"port": 445, "stack_port": 445, "proto": "tcp", "from": ["lan"]},
				{"port": 22000, "stack_port": 22000, "proto": "udp", "from": ["lan"]}
			],
			"discovery": [
				{"port": 21027},
				{"protocol": "ssdp"}
			],
			"announce": [
				{"type": "_smb._tcp", "port": 445},
				{"name": "Files", "type": "_device-info._tcp", "txt": ["model=RackMac"]}
			],
			"containers": true,
			"api": ["read", "control"]
		},
		"variables": [
			{"name": "DATA_DIR", "kind": "path", "description": "App data.", "required": true, "mount": "/data"},
			{"name": "PEER", "kind": "address", "description": "Peer host.", "required": false}
		]
	}`)
	var allKeys []string
	for _, g := range all.Grants() {
		allKeys = append(allKeys, g.Key)
	}
	wantAllKeys := []string{
		"route:app.home.example",
		"storage:DATA_DIR",
		"gpu",
		"egress:host:25/tcp",
		"egress:$PEER:1883/tcp",
		"egress:10.0.0.5/32:53/udp",
		"port:445/tcp",
		"port:22000/udp",
		"discovery:21027",
		"discovery:ssdp",
		"announce:_smb._tcp",
		"announce:_device-info._tcp:Files",
		"containers",
		"api:read",
		"api:control",
	}
	if !slices.Equal(allKeys, wantAllKeys) {
		t.Errorf("canonical grant keys =\n%v\nwant\n%v", allKeys, wantAllKeys)
	}
}

func TestEveryGrantKindHasAnEnforcer(t *testing.T) {
	t.Parallel()
	registered := allGrantKinds()
	regSet := make(map[StackGrantKind]bool, len(registered))
	for _, k := range registered {
		regSet[k] = true
	}

	// Every enforcer must name every registered kind explicitly (true or false)
	// and no unknown kind.
	ownerCount := map[StackGrantKind]int{}
	for _, enf := range allEnforcers {
		for _, k := range registered {
			v, ok := enf.owns[k]
			if !ok {
				t.Errorf("enforcer %q omits grant kind %q", enf.name, k)
			}
			if v {
				ownerCount[k]++
			}
		}
		for k := range enf.owns {
			if !regSet[k] {
				t.Errorf("enforcer %q names unknown grant kind %q", enf.name, k)
			}
		}
		for k, canIdle := range enf.canBeIdle {
			if !canIdle {
				continue
			}
			if !enf.owns[k] {
				t.Errorf("enforcer %q marks %q as canBeIdle without owning it", enf.name, k)
			}
			if enf.idle == nil {
				t.Errorf("enforcer %q marks %q as canBeIdle with nil idle function", enf.name, k)
			}
		}
	}

	// hostModuleKinds must also name every registered kind explicitly.
	for _, k := range registered {
		if _, ok := hostModuleKinds[k]; !ok {
			t.Errorf("hostModuleKinds omits grant kind %q", k)
		}
	}
	for k := range hostModuleKinds {
		if !regSet[k] {
			t.Errorf("hostModuleKinds names unknown grant kind %q", k)
		}
	}

	// Every registered kind must have at least one owning enforcer.
	for _, k := range registered {
		if ownerCount[k] == 0 {
			t.Errorf("grant kind %q has no owning enforcer", k)
		}
	}

	// RequiresRestart is derived strictly from enforcers.
	wantRestart := map[StackGrantKind]bool{
		GrantStorage:    true,
		GrantGPU:        true,
		GrantContainers: true,
		GrantAPI:        true,
	}
	for _, k := range registered {
		if got := grantRequiresRestart(k); got != wantRestart[k] {
			t.Errorf("grantRequiresRestart(%q) = %v, want %v", k, got, wantRestart[k])
		}
	}

	// Idle grants come from the enforcers.
	wantIdleKinds := []StackGrantKind{GrantEgress, GrantPort, GrantDiscovery, GrantAnnounce}
	if got := idleGrantKinds(); !slices.Equal(got, wantIdleKinds) {
		t.Errorf("idleGrantKinds() = %v, want %v", got, wantIdleKinds)
	}
	m := mustParse(t, `{
		"version": "1.0", "name": "all", "nixpkgs": "nixos-unstable",
		"grants": {
			"routes": [{"host": "app.home.example", "port": 8080}],
			"gpu": true,
			"egress": [{"to": "$PEER", "port": 1883}],
			"ports": [{"port": 445, "from": ["lan"]}],
			"discovery": [{"port": 21027}],
			"announce": [{"type": "_smb._tcp", "port": 445}],
			"containers": true,
			"api": ["read"]
		},
		"variables": [
			{"name": "DATA", "kind": "path", "description": "d", "required": true, "mount": "/data"},
			{"name": "PEER", "kind": "address", "description": "p", "required": false}
		]
	}`)
	vars := []storedVar{{Name: "PEER", Value: "lan"}}
	idleNoLAN := idleGrants(m, vars, Nets{})
	gotIdleKinds := make([]StackGrantKind, len(idleNoLAN))
	for i, ig := range idleNoLAN {
		gotIdleKinds[i] = StackGrantKind(ig.Kind)
	}
	if !slices.Equal(gotIdleKinds, wantIdleKinds) {
		t.Errorf("idleGrants without LAN kinds = %v, want %v", gotIdleKinds, wantIdleKinds)
	}
	if idleWithLAN := idleGrants(m, vars, Nets{LAN: []string{"192.168.1.0/24"}}); len(idleWithLAN) != 0 {
		t.Errorf("idleGrants with LAN = %+v, want empty", idleWithLAN)
	}

	// OpenAPI schemas for StackGrantKind, StackGrantFieldName, and StackIdleGrant
	// derive their enums from the registry and enforcers.
	kindSchema := (StackGrantKind("")).Schema(nil)
	if len(kindSchema.Enum) != len(registered) {
		t.Errorf("StackGrantKind schema enum len = %d, want %d", len(kindSchema.Enum), len(registered))
	}
	fieldSchema := (StackGrantFieldName("")).Schema(nil)
	if wantFields := allGrantFieldNames(); len(fieldSchema.Enum) != len(wantFields) {
		t.Errorf("StackGrantFieldName schema enum len = %d, want %d", len(fieldSchema.Enum), len(wantFields))
	}
	idleSchema := (StackIdleGrant{}).TransformSchema(nil, &huma.Schema{
		Properties: map[string]*huma.Schema{"kind": {Type: huma.TypeString}},
	})
	wantIdleEnum := append(slices.Clone(wantIdleKinds), StackGrantKindLink)
	if len(idleSchema.Properties["kind"].Enum) != len(wantIdleEnum) {
		t.Errorf("StackIdleGrant.kind enum = %v, want %v", idleSchema.Properties["kind"].Enum, wantIdleEnum)
	}
}

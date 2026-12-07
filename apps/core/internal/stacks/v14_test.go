package stacks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

const v14Manifest = `{
  "version": 14,
  "name": "samba",
  "nixpkgs": "nixos-unstable",
  "ports": [{"port": 445, "from": ["lan"]}],
  "announce": [
    {"type": "_smb._tcp", "port": 445},
    {"name": "Samba", "type": "_device-info._tcp", "txt": ["model=RackMac"]}
  ]
}`

func TestV14Announce(t *testing.T) {
	t.Parallel()
	base := `{"version":14,"name":"a","nixpkgs":"nixos-unstable","ports":[{"port":445,"from":["lan"]},{"port":5353,"proto":"udp","from":["192.168.1.0/24"]}],"announce":[%s]}`
	for _, tc := range []struct{ name, entries, want string }{
		{"before v14", ``, "announce needs version 14"},
		{"bad type", `{"type":"smb._tcp","port":445}`, `announce[0].type: "smb._tcp" must be _name._tcp`},
		{"the service list", `{"type":"_services._dns-sd._udp","port":445}`, "announce[0].type"},
		{"long type", `{"type":"_abcdefghijklmnop._tcp","port":445}`, "announce[0].type"},
		{"no grant", `{"type":"_http._tcp","port":8080}`, "announce[0].port: announcing port 8080 needs a ports grant from lan on host port 8080/tcp"},
		{"wrong protocol", `{"type":"_smb._udp","port":445}`, "needs a ports grant from lan on host port 445/udp"},
		{"not from lan", `{"type":"_x._udp","port":5353}`, "needs a ports grant from lan"},
		{"metadata with a port", `{"type":"_adisk._tcp","port":445}`, "announce[0].port: _adisk._tcp describes another service and takes no port"},
		{"control in name", `{"name":"a\nb","type":"_smb._tcp","port":445}`, "announce[0].name"},
		{"long name", `{"name":"` + strings.Repeat("a", 64) + `","type":"_smb._tcp","port":445}`, "announce[0].name"},
		{"txt without key", `{"type":"_smb._tcp","port":445,"txt":["=x"]}`, "announce[0].txt[0]"},
		{"txt newline", `{"type":"_smb._tcp","port":445,"txt":["a=b\nc"]}`, "announce[0].txt[0]: no control characters"},
		{"txt key not ascii", `{"type":"_smb._tcp","port":445,"txt":["é=b"]}`, "must be printable ASCII"},
		{"txt key twice", `{"type":"_smb._tcp","port":445,"txt":["a=1","A=2"]}`, `announce[0].txt[1]: the key "A" is given twice`},
		{"txt long", `{"type":"_smb._tcp","port":445,"txt":["a=` + strings.Repeat("x", 254) + `"]}`, "at most 255 bytes"},
		{"txt total", `{"type":"_smb._tcp","port":445,"txt":["a=` + strings.Repeat("x", 250) + `","b=` + strings.Repeat("x", 250) + `","c=` + strings.Repeat("x", 250) + `","d=` + strings.Repeat("x", 250) + `","e=` + strings.Repeat("x", 250) + `"]}`, "at most 1024 bytes in all"},
		{"twice", `{"type":"_smb._tcp","port":445},{"type":"_smb._tcp","port":445}`, "announce[1]: the stack's name as _smb._tcp is listed twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fmt.Sprintf(base, tc.entries)
			if tc.name == "before v14" {
				m = `{"version":13,"name":"a","nixpkgs":"nixos-unstable","ports":[{"port":445,"from":["lan"]}],"announce":[{"type":"_smb._tcp","port":445}]}`
			}
			_, err := ParseManifest([]byte(m))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}

	m := mustParse(t, v14Manifest)
	g := m.Grants()
	want := []Grant{
		{
			Key: "announce:_smb._tcp", Kind: GrantAnnounce, Subject: "_smb._tcp",
			Fields: []GrantField{{Name: "name", Value: ""}, {Name: "port", Value: "445"}},
		},
		{
			Key: "announce:_device-info._tcp:Samba", Kind: GrantAnnounce, Subject: "_device-info._tcp",
			Fields: []GrantField{{Name: "name", Value: "Samba"}, {Name: "txt", Value: "model=RackMac"}},
		},
	}
	if !reflect.DeepEqual(g[len(g)-2:], want) {
		t.Errorf("grants = %+v", g)
	}
	if e := encode(m); !strings.Contains(e, `{"type":"_smb._tcp","port":445}`) {
		t.Errorf("encoded: %s", e)
	}
	approved := mustParse(t, strings.Replace(v14Manifest, `"txt": ["model=RackMac"]`, `"txt": ["model=Xserve"]`, 1))
	if g := NewGrants(approved, m); len(g) != 1 || !slices.Contains(g[0].Fields, GrantField{Name: "txt", Value: "model=RackMac"}) {
		t.Errorf("new grants = %+v", g)
	}
	if g := NewGrants(m, m); len(g) != 0 {
		t.Errorf("new grants against itself = %+v", g)
	}
	if p := m.reset6(); !slices.Equal(p, []int{445}) {
		t.Errorf("reset6 = %v", p)
	}
}

func TestAnnounceIdleWithoutALAN(t *testing.T) {
	t.Parallel()
	m := mustParse(t, v14Manifest)
	idle := idleGrants(m, nil, Nets{})
	n := 0
	for _, g := range idle {
		if g.Kind == GrantAnnounce {
			n++
		}
	}
	if n != 2 {
		t.Errorf("idle = %+v", idle)
	}
}

func TestAnnounceServices(t *testing.T) {
	t.Parallel()
	m := mustParse(t, strings.Replace(v14Manifest, `"type": "_smb._tcp", "port": 445`, `"name": "100% files", "type": "_smb._tcp", "port": 445, "txt": ["flag"]`, 1))
	got := announceServices("my-share", m, nil)
	if len(got) != 2 {
		t.Fatalf("services = %+v", got)
	}
	smb, info := got[0], got[1]
	if smb.ID != "homelab_my_share_0" || smb.Name != "100%% files" || smb.Type != "_smb._tcp" || smb.Port != 445 || string(smb.TXT["flag"]) != "" || len(smb.TXT) != 1 {
		t.Errorf("smb = %+v", smb)
	}
	if info.ID != "homelab_my_share_1" || info.Name != "Samba" || info.Port != announceMetaPort || string(info.TXT["model"]) != "RackMac" {
		t.Errorf("device info = %+v", info)
	}
}

func TestNftRulesetResetsIPv6(t *testing.T) {
	t.Parallel()
	disc := discoveryRules{LAN: []string{"192.168.1.0/24"}, Reset6: []int{445}}
	got, err := nftRuleset("samba", "10.99.3.0/24", nil, nil, false, linkRules{}, disc)
	if err != nil {
		t.Fatal(err)
	}
	want := "\tchain announce_v6 {\n\t\ttype filter hook input priority filter - 10; policy accept;\n" +
		"\t\tiifname != \"ve-*\" meta nfproto ipv6 tcp dport 445 reject with tcp reset\n\t}\n"
	if !strings.Contains(got, want) {
		t.Errorf("ruleset lacks\n%s\nin\n%s", want, got)
	}
	if none, _ := nftRuleset("samba", "10.99.3.0/24", nil, nil, false, linkRules{}, discoveryRules{Reset6: []int{445}}); strings.Contains(none, "announce_v6") {
		t.Errorf("the reset without a LAN:\n%s", none)
	}
}

func TestStacksCannotShareAnAnnouncedName(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	one := `{"version":14,"name":"one","nixpkgs":"nixos-unstable","ports":[{"port":%d,"from":["lan"]}],"announce":[{"name":"Files","type":"_smb._tcp","port":%d}]}`
	fs.set("aaaaaaa1", fmt.Sprintf(one, 445, 445))
	if _, err := svc.Add(ctx, "github:example/stack-one", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "one", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	fs.set("bbbbbbb1", strings.Replace(fmt.Sprintf(one, 1445, 1445), `"name":"one"`, `"name":"two"`, 1))
	if _, err := svc.Add(ctx, "github:example/stack-two", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "two", "bbbbbbb1"); err == nil || !strings.Contains(err.Error(), `already announces "Files" as _smb._tcp`) {
		t.Errorf("a second stack announcing Files: %v", err)
	}
}

// fakeDNSSD records what the announcer asks of resolved.
type fakeDNSSD struct {
	name    string
	fail    error
	calls   []string
	next    int
	noMDNSd []int
}

func (f *fakeDNSSD) owner() (string, error) { return f.name, f.fail }
func (f *fakeDNSSD) register(s announceService) (dbus.ObjectPath, error) {
	f.next++
	f.calls = append(f.calls, "register "+s.ID+" "+s.Name)
	return dbus.ObjectPath(fmt.Sprintf("/dnssd/%d", f.next)), nil
}
func (f *fakeDNSSD) unregister(p dbus.ObjectPath) error {
	f.calls = append(f.calls, "unregister "+string(p))
	return nil
}
func (f *fakeDNSSD) noMDNS(i int) error {
	f.noMDNSd = append(f.noMDNSd, i)
	return nil
}

func TestAnnouncer(t *testing.T) {
	t.Parallel()
	bus := &fakeDNSSD{name: ":1.1 :1.2"}
	a := newAnnouncer(slog.New(slog.NewTextHandler(io.Discard, nil)), bus)
	a.started = true // no background sync
	links := map[string]int{"ve-samba": 7}
	a.ifindex = func(n string) (int, error) {
		if i, ok := links[n]; ok {
			return i, nil
		}
		return 0, errors.New("no such link")
	}
	m := mustParse(t, v14Manifest)
	svcs := announceServices("samba", m, nil)

	a.set("samba", "ve-samba", svcs)
	want := []string{"register homelab_samba_0 samba", "register homelab_samba_1 Samba"}
	if !slices.Equal(bus.calls, want) || !slices.Equal(bus.noMDNSd, []int{7}) {
		t.Fatalf("calls = %v, links = %v", bus.calls, bus.noMDNSd)
	}

	// The same services again change nothing; a later sync neither.
	bus.calls = nil
	a.set("samba", "ve-samba", svcs)
	a.syncLocked()
	if len(bus.calls) != 0 || len(bus.noMDNSd) != 1 {
		t.Errorf("a repeat: calls = %v, links = %v", bus.calls, bus.noMDNSd)
	}

	// resolved restarted: everything is registered again, the link set again.
	bus.name = ":1.1 :1.9"
	a.syncLocked()
	if !slices.Equal(bus.calls, want) || !slices.Equal(bus.noMDNSd, []int{7, 7}) {
		t.Errorf("after a restart: calls = %v, links = %v", bus.calls, bus.noMDNSd)
	}

	// Changed services replace the old registrations.
	bus.calls = nil
	a.set("samba", "ve-samba", svcs[:1])
	if !slices.Equal(bus.calls, []string{"unregister /dnssd/3", "unregister /dnssd/4", "register homelab_samba_0 samba"}) {
		t.Errorf("a change: calls = %v", bus.calls)
	}

	// A stack with no services (no LAN) only has its link's mDNS off; one
	// whose link is not up yet gets it on a later sync.
	bus.calls = nil
	a.set("plain", "ve-plain", nil)
	if len(bus.calls) != 0 || len(bus.noMDNSd) != 2 {
		t.Errorf("no services: calls = %v, links = %v", bus.calls, bus.noMDNSd)
	}
	links["ve-plain"] = 9
	a.syncLocked()
	if !slices.Equal(bus.noMDNSd, []int{7, 7, 9}) {
		t.Errorf("a link that came up: %v", bus.noMDNSd)
	}

	// The drop withdraws them.
	bus.calls = nil
	a.drop("samba")
	if !slices.Equal(bus.calls, []string{"unregister /dnssd/5"}) {
		t.Errorf("drop: calls = %v", bus.calls)
	}

	// Without resolved nothing is registered, and it is said once.
	bus.fail = errors.New("no bus")
	bus.calls = nil
	a.set("samba", "ve-samba", svcs)
	if len(bus.calls) != 0 || !a.failing {
		t.Errorf("without resolved: calls = %v", bus.calls)
	}
	bus.fail = nil
	a.syncLocked()
	if !slices.Equal(bus.calls, want) {
		t.Errorf("resolved back: calls = %v", bus.calls)
	}
}

const v14TorrentManifest = `{
  "version": 14,
  "name": "torrent",
  "nixpkgs": "nixos-unstable",
  "routes": [
    {"host": "qui.home.example", "port": 7476},
    {"host": "transmission.home.example", "port": 9091},
    {"host": "deluge.home.example", "port": 8112}
  ],
  "variables": [
    {"name": "MEDIA_DIR", "kind": "path", "description": "Media tree.", "required": true, "mount": "/pool/media"}
  ],
  "health": {
    "units": [
      "vpn.service",
      "qbittorrent.service",
      "qui.service",
      "transmission.service",
      "deluged.service",
      "delugeweb.service"
    ]
  },
  "services": [
    {"unit": "vpn.service", "label": "VPN", "required": true},
    {"unit": "qbittorrent.service", "label": "qBittorrent", "icon": "qbittorrent", "package": "config.services.qbittorrent.package"},
    {"unit": "qui.service", "label": "qui", "icon": "qui", "needs": ["qbittorrent.service"]},
    {"unit": "deluged.service", "label": "Deluge", "icon": "deluge", "units": ["delugeweb.service", "deluge-cleanup.timer"]}
  ]
}`

func TestV14ServicesValidation(t *testing.T) {
	t.Parallel()
	v14 := func(health, svcs string) string {
		return fmt.Sprintf(`{"version":14,"name":"a","nixpkgs":"nixos-unstable","health":{"units":[%s]},"services":[%s]}`, health, svcs)
	}
	for _, tc := range []struct{ name, in, want string }{
		{"label before v14", `{"version":13,"name":"a","nixpkgs":"nixos-unstable","health":{"units":["a.service"]},"services":[{"unit":"a.service","icon":"a","label":"A"}]}`, "label needs version 14"},
		{"units before v14", `{"version":13,"name":"a","nixpkgs":"nixos-unstable","health":{"units":["a.service","b.service"]},"services":[{"unit":"a.service","icon":"a","units":["b.service"]}]}`, "units needs version 14"},
		{"needs before v14", `{"version":13,"name":"a","nixpkgs":"nixos-unstable","health":{"units":["a.service","b.service"]},"services":[{"unit":"a.service","icon":"a","needs":["b.service"]}]}`, "needs needs version 14"},
		{"required before v14", `{"version":13,"name":"a","nixpkgs":"nixos-unstable","health":{"units":["a.service"]},"services":[{"unit":"a.service","icon":"a","required":true}]}`, "required needs version 14"},
		{"missing icon still refused in v13", `{"version":13,"name":"a","nixpkgs":"nixos-unstable","health":{"units":["a.service"]},"services":[{"unit":"a.service"}]}`, "needs an icon"},
		{"blank label", v14(`"a.service"`, `{"unit":"a.service","label":"   "}`), "services[0].label: label cannot be blank"},
		{"control in label", v14(`"a.service"`, `{"unit":"a.service","label":"a\nb"}`), "services[0].label"},
		{"long label", v14(`"a.service"`, `{"unit":"a.service","label":"`+strings.Repeat("a", 41)+`"}`), "services[0].label"},
		{"service unit not in health.units", v14(`"a.service"`, `{"unit":"b.service","label":"B"}`), `services[0].unit: "b.service" is not in health.units`},
		{"bad helper suffix", v14(`"a.service"`, `{"unit":"a.service","units":["a.mount"]}`), "services[0].units[0]"},
		{"path traversal in units", v14(`"a.service"`, `{"unit":"a.service","units":["../a.service"]}`), "services[0].units[0]"},
		{"own unit in units", v14(`"a.service"`, `{"unit":"a.service","units":["a.service"]}`), "is the service's own unit"},
		{"duplicate in units", v14(`"a.service"`, `{"unit":"a.service","units":["h.timer","h.timer"]}`), "listed twice"},
		{"unit owned by another service (later)", v14(`"a.service","b.service"`, `{"unit":"a.service","units":["b.service"]},{"unit":"b.service"}`), `services[0].units[0]: "b.service" already belongs to service "b.service"`},
		{"unit owned by another service (earlier)", v14(`"a.service","b.service"`, `{"unit":"b.service"},{"unit":"a.service","units":["b.service"]}`), `services[1].units[0]: "b.service" already belongs to service "b.service"`},
		{"unit claimed by two services", v14(`"a.service","b.service"`, `{"unit":"a.service","units":["h.timer"]},{"unit":"b.service","units":["h.timer"]}`), `services[1].units[0]: "h.timer" already belongs to service "a.service"`},
		{"bad needs suffix", v14(`"a.service"`, `{"unit":"a.service","needs":["b.timer"]}`), "services[0].needs[0]"},
		{"self need", v14(`"a.service"`, `{"unit":"a.service","needs":["a.service"]}`), "cannot need itself"},
		{"duplicate need", v14(`"a.service","b.service"`, `{"unit":"a.service","needs":["b.service","b.service"]}`), "listed twice"},
		{"unknown need", v14(`"a.service"`, `{"unit":"a.service","needs":["b.service"]}`), `services[0].needs[0]: "b.service" is not a service of this manifest`},
		{"need points at secondary unit", v14(`"a.service","b.service","c.service"`, `{"unit":"a.service","units":["b.service"]},{"unit":"c.service","needs":["b.service"]}`), `services[1].needs[0]: "b.service" belongs to service "a.service"; name "a.service" instead`},
		{"required needs non-required", v14(`"a.service","b.service"`, `{"unit":"a.service","required":true,"needs":["b.service"]}`), `required service "a.service" needs "b.service", which must also be required`},
		{"2-node cycle", v14(`"a.service","b.service"`, `{"unit":"a.service","needs":["b.service"]},{"unit":"b.service","needs":["a.service"]}`), "needs cycle"},
		{"3-node cycle", v14(`"a.service","b.service","c.service"`, `{"unit":"a.service","needs":["b.service"]},{"unit":"b.service","needs":["c.service"]},{"unit":"c.service","needs":["a.service"]}`), "needs cycle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tc.in))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}

	// Valid cases: minimal v14 with no services[], helpers of every allowed
	// suffix, needs pointing at an unnamed health unit, required needing
	// required, and a diamond DAG (not a cycle).
	for _, tc := range []struct{ name, in string }{
		{"minimal v14", `{"version":14,"name":"a","nixpkgs":"nixos-unstable","health":{"units":["a.service"]}}`},
		{"all helper suffixes", v14(`"a.service"`, `{"unit":"a.service","units":["a-init.service","a.timer","a.path","a.socket"]}`)},
		{"needs unnamed health unit", v14(`"a.service","b.service"`, `{"unit":"b.service","needs":["a.service"]}`)},
		{"required needs required", v14(`"a.service","b.service"`, `{"unit":"a.service","required":true},{"unit":"b.service","required":true,"needs":["a.service"]}`)},
		{"diamond DAG", v14(`"a.service","b.service","c.service","d.service"`, `{"unit":"a.service","needs":["b.service","c.service"]},{"unit":"b.service","needs":["d.service"]},{"unit":"c.service","needs":["d.service"]}`)},
		{"empty slices normalize away", v14(`"a.service"`, `{"unit":"a.service","units":[],"needs":[]}`)},
		{"max label length", v14(`"a.service"`, `{"unit":"a.service","label":"`+strings.Repeat("x", 40)+`"}`)},
	} {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			m, err := ParseManifest([]byte(tc.in))
			if err != nil {
				t.Fatalf("ParseManifest: %v", err)
			}
			if tc.name == "empty slices normalize away" && (m.Services[0].Units != nil || m.Services[0].Needs != nil || !strings.Contains(encode(m), `"services":[{"unit":"a.service"}]`)) {
				t.Errorf("empty slices encoded: %s", encode(m))
			}
		})
	}
}

func TestV14ResolvedServicesAndAPI(t *testing.T) {
	t.Parallel()
	m := mustParse(t, v14TorrentManifest)
	// Round-trip preserves v14 fields cleanly.
	if again := mustParse(t, encode(m)); !reflect.DeepEqual(again, m) {
		t.Errorf("round trip changed manifest:\ngot  %+v\nwant %+v", again, m)
	}

	got := m.ResolvedServices()
	want := []ServiceMeta{
		{Unit: "vpn.service", Label: "VPN", Required: true},
		{Unit: "qbittorrent.service", Label: "qBittorrent", Icon: "qbittorrent", Package: "config.services.qbittorrent.package"},
		{Unit: "qui.service", Label: "qui", Icon: "qui", Needs: []string{"qbittorrent.service"}},
		{Unit: "transmission.service"}, // unnamed health unit stands as a service of its own
		{Unit: "deluged.service", Label: "Deluge", Icon: "deluge", Units: []string{"delugeweb.service", "deluge-cleanup.timer"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolvedServices =\n%+v\nwant\n%+v", got, want)
	}

	// AllUnits and ServiceFor cover main, grouped health and helper units.
	for _, u := range []string{"deluged.service", "delugeweb.service", "deluge-cleanup.timer"} {
		svc, ok := m.ServiceFor(u)
		if !ok || svc.Unit != "deluged.service" {
			t.Errorf("ServiceFor(%q) = %+v, %v", u, svc, ok)
		}
	}
	if !slices.Equal(got[4].AllUnits(), []string{"deluged.service", "delugeweb.service", "deluge-cleanup.timer"}) {
		t.Errorf("AllUnits = %v", got[4].AllUnits())
	}
	if svc, ok := m.ServiceFor("transmission.service"); !ok || svc.Unit != "transmission.service" {
		t.Errorf("ServiceFor(transmission) = %+v, %v", svc, ok)
	}
	if _, ok := m.ServiceFor("unknown.service"); ok {
		t.Error("ServiceFor(unknown) returned true")
	}

	// API revision carries both raw Manifest.Services and resolved Services + keyed Grants.
	rev := revision("abc", "github:o/r/abc", m, 0)
	if len(rev.Manifest.Services) != 4 || rev.Manifest.Services[0].Label != "VPN" || !rev.Manifest.Services[0].Required {
		t.Errorf("API manifest.services = %+v", rev.Manifest.Services)
	}
	if len(rev.Services) != 5 || rev.Services[3].Unit != "transmission.service" || !slices.Equal(rev.Services[4].Units, []string{"delugeweb.service", "deluge-cleanup.timer"}) {
		t.Errorf("API resolved services = %+v", rev.Services)
	}
	wantGrantKeys := []string{"route:qui.home.example", "route:transmission.home.example", "route:deluge.home.example", "storage:MEDIA_DIR"}
	gotKeys := make([]string, len(rev.Grants))
	for i, g := range rev.Grants {
		gotKeys[i] = g.Key
	}
	if !slices.Equal(gotKeys, wantGrantKeys) {
		t.Errorf("API revision grant keys = %v, want %v", gotKeys, wantGrantKeys)
	}

	// Grouped unit resolves its service's icon; a service without an icon returns no_icon.
	ic := newIconCache("", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	mURL := mustParse(t, strings.Replace(v14TorrentManifest, `"icon": "deluge"`, `"icon": "https://example.org/deluge.svg"`, 1))
	gotIcon, err := ic.icon(context.Background(), mURL, "", "delugeweb.service")
	if err != nil || gotIcon.URL != "https://example.org/deluge.svg" {
		t.Errorf("icon(delugeweb) = %+v, %v", gotIcon, err)
	}
	if _, err := ic.icon(context.Background(), mURL, "", "vpn.service"); err == nil {
		t.Error("icon(vpn without icon) succeeded")
	}

	// Pre-v14 manifest: every health unit is a service of its own, ungrouped and optional.
	v13 := mustParse(t, `{
	  "version": 13, "name": "torrent", "nixpkgs": "nixos-unstable",
	  "health": {"units": ["vpn.service", "deluged.service", "delugeweb.service"]},
	  "services": [{"unit": "deluged.service", "icon": "deluge", "package": "deluge"}]
	}`)
	wantV13 := []ServiceMeta{
		{Unit: "vpn.service"},
		{Unit: "deluged.service", Icon: "deluge", Package: "deluge"},
		{Unit: "delugeweb.service"},
	}
	if gotV13 := v13.ResolvedServices(); !reflect.DeepEqual(gotV13, wantV13) {
		t.Errorf("v13 ResolvedServices = %+v, want %+v", gotV13, wantV13)
	}
}

func TestGrantKeys(t *testing.T) {
	t.Parallel()
	m := mustParse(t, `{
	  "version": 14,
	  "name": "all",
	  "nixpkgs": "nixos-unstable",
	  "routes": [{"host": "app.home.example", "port": 8080}],
	  "variables": [
	    {"name": "DATA_DIR", "kind": "path", "description": "App data.", "required": true, "mount": "/data"},
	    {"name": "PEER", "kind": "address", "description": "Peer host.", "required": false}
	  ],
	  "gpu": true,
	  "egress": [
	    {"to": "host", "port": 25, "proto": "tcp"},
	    {"to": "$PEER", "port": 1883, "proto": "tcp"},
	    {"to": "10.0.0.5/32", "port": 53, "proto": "udp"}
	  ],
	  "ports": [
	    {"port": 445, "to": 445, "proto": "tcp", "from": ["lan"]},
	    {"port": 22000, "to": 22000, "proto": "udp", "from": ["lan"]}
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
	}`)
	var keys []string
	for _, g := range m.Grants() {
		keys = append(keys, g.Key)
	}
	want := []string{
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
	if !slices.Equal(keys, want) {
		t.Errorf("grant keys =\n%v\nwant\n%v", keys, want)
	}

	// Pre-v5 storage uses the host path as its key.
	v4 := mustParse(t, `{"version":4,"name":"old","storage":[{"host_path":"/pool/photos","mount":"/photos"}]}`)
	if g := v4.Grants(); len(g) != 1 || g[0].Key != "storage:/pool/photos" {
		t.Errorf("v4 storage grant = %+v", g)
	}

	// Changing a description, route port or max_body keeps the grant key stable.
	changed := mustParse(t, strings.NewReplacer(
		`"port": 8080`, `"port": 9090, "max_body": "50GB"`,
		`"App data."`, `"New description."`,
	).Replace(encode(m)))
	var changedKeys []string
	for _, g := range changed.Grants() {
		changedKeys = append(changedKeys, g.Key)
	}
	if !slices.Equal(changedKeys, want) {
		t.Errorf("keys changed after non-key edits: %v", changedKeys)
	}
}

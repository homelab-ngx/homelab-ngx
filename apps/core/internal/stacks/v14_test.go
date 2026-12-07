package stacks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
		{GrantAnnounce, "the stack's name as _smb._tcp on host port 445 on the LAN"},
		{GrantAnnounce, `"Samba" as _device-info._tcp (model=RackMac) on the LAN`},
	}
	if !slices.Equal(g[len(g)-2:], want) {
		t.Errorf("grants = %+v", g)
	}
	if e := encode(m); !strings.Contains(e, `{"type":"_smb._tcp","port":445}`) {
		t.Errorf("encoded: %s", e)
	}
	approved := mustParse(t, strings.Replace(v14Manifest, `"txt": ["model=RackMac"]`, `"txt": ["model=Xserve"]`, 1))
	if g := NewGrants(approved, m); len(g) != 1 || !strings.Contains(g[0].Detail, "RackMac") {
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
	got := announceServices("my-share", m)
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
	svcs := announceServices("samba", m)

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

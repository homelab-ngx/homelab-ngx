package stacks

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/hostcfg"
	"homelab-ngx.com/core/internal/mcast"
)

const v12Manifest = `{
  "version": 12,
  "name": "media",
  "nixpkgs": "nixos-unstable",
  "ports": [{"port": 8200, "from": ["lan"]}],
  "discovery": [{"protocol": "ssdp"}, {"protocol": "gdm"}, {"port": 32414}]
}`

func TestV12DiscoveryProtocols(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, manifest, want string }{
		{"before v12", `{"version":11,"name":"a","nixpkgs":"nixos-unstable","discovery":[{"protocol":"ssdp"}]}`, "discovery[0].protocol needs version 12"},
		{"unknown", `{"version":12,"name":"a","nixpkgs":"nixos-unstable","discovery":[{"protocol":"mdns"}]}`, `discovery[0].protocol: "mdns" is not one of gdm, ssdp, wsd`},
		{"both", `{"version":12,"name":"a","nixpkgs":"nixos-unstable","discovery":[{"protocol":"wsd","port":3702}]}`, "discovery[0]: give a port or a protocol, not both"},
		{"twice", `{"version":12,"name":"a","nixpkgs":"nixos-unstable","discovery":[{"protocol":"wsd"},{"protocol":"wsd"}]}`, "discovery[1].protocol: wsd is listed twice"},
		{"neither", `{"version":12,"name":"a","nixpkgs":"nixos-unstable","discovery":[{}]}`, "discovery[0].port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tc.manifest))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}

	m := mustParse(t, v12Manifest)
	if p := m.discoveryProtocols(); !slices.Equal(p, []string{"ssdp", "gdm"}) {
		t.Errorf("protocols = %v", p)
	}
	if p := m.discoveryPorts(); !slices.Equal(p, []int{32414}) {
		t.Errorf("ports = %v", p)
	}
	g := m.Grants()
	want := []Grant{
		{
			Key: "discovery:ssdp", Kind: GrantDiscovery, Subject: "ssdp",
			Fields: []GrantField{{Name: "group", Value: "239.255.255.250:1900"}, {Name: "mode", Value: "searches, announcements"}},
		},
		{
			Key: "discovery:gdm", Kind: GrantDiscovery, Subject: "gdm",
			Fields: []GrantField{{Name: "group", Value: "239.0.0.250:32414"}, {Name: "mode", Value: "searches"}},
		},
		{
			Key: "discovery:32414", Kind: GrantDiscovery, Subject: "32414/udp",
			Fields: []GrantField{{Name: "mode", Value: "broadcast"}},
		},
	}
	if !reflect.DeepEqual(g[len(g)-3:], want) {
		t.Errorf("grants = %+v", g)
	}
	// A protocol entry encodes without a port, and a port entry as before.
	if e := encode(m); !strings.Contains(e, `{"protocol":"ssdp"}`) || !strings.Contains(e, `{"port":32414}`) {
		t.Errorf("encoded: %s", e)
	}

	approved := mustParse(t, strings.Replace(v12Manifest, `{"protocol": "gdm"}, `, "", 1))
	if g := NewGrants(approved, m); len(g) != 1 || g[0].Subject != "gdm" {
		t.Errorf("new grants = %+v", g)
	}
}

func TestStacksShareADiscoveryProtocol(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", `{"version":12,"name":"one","nixpkgs":"nixos-unstable","discovery":[{"protocol":"ssdp"}]}`)
	if _, err := svc.Add(ctx, "github:example/stack-one", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "one", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	fs.set("bbbbbbb1", `{"version":12,"name":"two","nixpkgs":"nixos-unstable","discovery":[{"protocol":"ssdp"}]}`)
	if _, err := svc.Add(ctx, "github:example/stack-two", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "two", "bbbbbbb1"); err != nil {
		t.Errorf("a second stack with SSDP: %v", err)
	}
}

func TestNftRulesetTunnelsProtocols(t *testing.T) {
	t.Parallel()
	disc := discoveryRules{Protocols: []string{"ssdp", "wsd"}, LAN: []string{"192.168.1.0/24"}}
	got, err := nftRuleset("media", "10.99.4.0/24", nil, nil, false, linkRules{}, disc)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		// The stack's frames reach the tunnel on the host.
		"\t\tip saddr 10.99.4.2 fib daddr type local udp dport 47900 accept\n\t\treject with icmpx admin-prohibited\n",
		// The LAN's multicast to the groups is marked for the host's table.
		"\tchain discovery_in {\n\t\ttype filter hook prerouting priority filter; policy accept;\n" +
			"\t\tiifname != \"ve-*\" ip saddr { 192.168.1.0/24 } ip daddr . udp dport { 239.255.255.250 . 1900, 239.255.255.250 . 3702 } meta mark set 0xd15\n\t}\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("ruleset lacks\n%s\nin\n%s", want, got)
		}
	}
	// Nothing is written into the stack by a raw socket for protocols.
	if strings.Contains(got, "discovery_out") || strings.Contains(got, "notrack") {
		t.Errorf("protocols alone load the broadcast relay's chains:\n%s", got)
	}
	plain, _ := nftRuleset("media", "10.99.4.0/24", nil, nil, false, linkRules{}, discoveryRules{})
	fwd := func(r string) string {
		r = r[strings.Index(r, "chain forward"):]
		return r[:strings.Index(r, "\t}\n")]
	}
	if fwd(got) != fwd(plain) {
		t.Errorf("protocols changed the forward chain:\n%s", got)
	}
	both, _ := nftRuleset("media", "10.99.4.0/24", nil, nil, false, linkRules{}, discoveryRules{Ports: []int{32414}, Protocols: []string{"gdm"}, LAN: []string{"192.168.1.0/24"}})
	if strings.Count(both, "chain discovery_in {") != 1 || !strings.Contains(both, "udp dport 32414 meta mark") || !strings.Contains(both, "{ 239.0.0.250 . 32414 } meta mark") {
		t.Errorf("a port and a protocol:\n%s", both)
	}
	if none, _ := nftRuleset("media", "10.99.4.0/24", nil, nil, false, linkRules{}, discoveryRules{Protocols: []string{"ssdp"}}); strings.Contains(none, "47900") || strings.Contains(none, "0xd15") {
		t.Errorf("rules without a LAN:\n%s", none)
	}
}

func TestHostTableAcceptsIGMP(t *testing.T) {
	t.Parallel()
	if !strings.Contains(hostcfg.Ruleset(hostcfg.Snapshot{}), "\t\tmeta l4proto igmp accept\n") {
		t.Error("the host's table drops IGMP")
	}
}

func TestHostModuleOpensTheRelaysPorts(t *testing.T) {
	t.Parallel()
	h, _, err := BuildHostModule(mustParse(t, v12Manifest), nil, statOwner, GPU{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.UDP, []int{1900, 32414, 47900}) {
		t.Errorf("UDP = %v", h.UDP)
	}
}

func TestStackRelayBind(t *testing.T) {
	t.Parallel()
	a := nspawnArgs("media", "/s", "/p", "/v", "", mustParse(t, v12Manifest), nil)
	b := withStackRelay(a, "/usr/bin/homelab-stack-relay")
	if len(b) != len(a)+1 || b[len(b)-2] != "--bind-ro=/usr/bin/homelab-stack-relay:/run/homelab/stack-relay" || b[len(b)-1] != a[len(a)-1] {
		t.Errorf("args = %v", b)
	}
	if len(a) > 0 && strings.Contains(strings.Join(a, " "), "stack-relay") {
		t.Error("the bare args bind the relay")
	}
	if !strings.Contains(BaseModule, `ConditionPathExists = "/run/homelab/stack-relay"`) || !strings.Contains(BaseModule, "/run/homelab/net/relay.json") {
		t.Error("stack-base.nix does not run the relay from where it is bound")
	}
}

// tunnelFor is a tunnel with two stacks granted SSDP and one WSD, on a LAN
// found at 192.168.1.5 on interface 2, with no sockets.
func tunnelFor(t *testing.T) *mcastTunnel {
	t.Helper()
	tn := newMcastTunnel(slog.New(slog.NewTextHandler(io.Discard, nil)))
	tn.findLAN = func([]netip.Prefix) (mcastLAN, bool) {
		return mcastLAN{Addr: netip.MustParseAddr("192.168.1.5"), Ifindex: 2}, true
	}
	tn.lanNets = []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}
	tn.lan = mcastLAN{Addr: netip.MustParseAddr("192.168.1.5"), Ifindex: 2}
	for _, st := range []mcastStack{
		{Name: "a", Iface: "ve-a", Host: netip.MustParseAddr("10.99.1.1"), Addr: netip.MustParseAddr("10.99.1.2"), Protocols: []string{"ssdp"}},
		{Name: "b", Iface: "ve-b", Host: netip.MustParseAddr("10.99.2.1"), Addr: netip.MustParseAddr("10.99.2.2"), Protocols: []string{"ssdp", "wsd"}},
	} {
		tn.stacks[st.Name] = &st
	}
	return tn
}

func TestTunnelQuery(t *testing.T) {
	t.Parallel()
	ap := netip.MustParseAddrPort
	notLocal := func(a netip.Addr) bool { return a == netip.MustParseAddr("192.168.1.5") }
	now := time.Now()
	for _, tc := range []struct {
		name    string
		src     string
		group   string
		ifindex int
		size    int
		want    []string
	}{
		{"SSDP to both stacks", "192.168.1.20:5000", "239.255.255.250:1900", 2, 100, []string{"10.99.1.2", "10.99.2.2"}},
		{"WSD to the stack granted it", "192.168.1.20:5000", "239.255.255.250:3702", 2, 100, []string{"10.99.2.2"}},
		{"a group no stack has", "192.168.1.20:5000", "239.0.0.250:32414", 2, 100, nil},
		{"another interface", "192.168.1.20:5000", "239.255.255.250:1900", 3, 100, nil},
		{"from outside the LAN", "203.0.113.9:5000", "239.255.255.250:1900", 2, 100, nil},
		{"the host's own", "192.168.1.5:1900", "239.255.255.250:1900", 2, 100, nil},
		{"oversized", "192.168.1.20:5000", "239.255.255.250:1900", 2, mcast.MaxPayload + 1, nil},
	} {
		tn := tunnelFor(t)
		frame, to := tn.query(ap(tc.src), ap(tc.group), tc.ifindex, make([]byte, tc.size), notLocal, now)
		var got []string
		for _, a := range to {
			got = append(got, a.String())
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: to %v, want %v", tc.name, got, tc.want)
			continue
		}
		if tc.want == nil {
			continue
		}
		f, err := mcast.Parse(frame)
		if err != nil || f.Type != mcast.Query || f.Addr != ap(tc.group) || f.Flow == 0 {
			t.Errorf("%s: frame %+v, %v", tc.name, f, err)
		}
	}

	// A LAN flood is cut at the LAN's bucket.
	tn := tunnelFor(t)
	sent := 0
	for range 1000 {
		if _, to := tn.query(ap("192.168.1.20:5000"), ap("239.255.255.250:1900"), 2, []byte("x"), notLocal, now); to != nil {
			sent++
		}
	}
	if sent != int(mcastLANBurst) {
		t.Errorf("%d searches of a flood went through, want %d", sent, int(mcastLANBurst))
	}
}

func TestTunnelAdmit(t *testing.T) {
	t.Parallel()
	ap := netip.MustParseAddrPort
	a, b := netip.MustParseAddr("10.99.1.2"), netip.MustParseAddr("10.99.2.2")
	notLocal := func(netip.Addr) bool { return false }
	now := time.Now()
	tn := tunnelFor(t)
	q, _ := tn.query(ap("192.168.1.20:5000"), ap("239.255.255.250:1900"), 2, []byte("M-SEARCH"), notLocal, now)
	flow, _ := mcast.Parse(q)
	qw, _ := tn.query(ap("192.168.1.21:6000"), ap("239.255.255.250:3702"), 2, []byte("Probe"), notLocal, now)
	wflow, _ := mcast.Parse(qw)
	reply := func(id uint32) []byte {
		return mcast.Frame{Type: mcast.Reply, Flow: id, Payload: []byte("HTTP/1.1 200 OK")}.Marshal()
	}
	announce := func(g string) []byte {
		return mcast.Frame{Type: mcast.Announce, Addr: ap(g), Payload: []byte("NOTIFY *")}.Marshal()
	}

	for _, tc := range []struct {
		name  string
		src   netip.Addr
		iface string
		frame []byte
		dst   string // "" for dropped
	}{
		{"a reply to the client", a, "ve-a", reply(flow.Flow), "192.168.1.20:5000"},
		{"the other stack's reply", b, "ve-b", reply(flow.Flow), "192.168.1.20:5000"},
		{"a reply to a search the stack never got", a, "ve-a", reply(wflow.Flow), ""},
		{"a reply to no search", a, "ve-a", reply(9999), ""},
		{"an announcement on a granted group", a, "ve-a", announce("239.255.255.250:1900"), "239.255.255.250:1900"},
		{"an announcement on another group", a, "ve-a", announce("239.255.255.250:3702"), ""},
		{"an announcement to a unicast address", a, "ve-a", announce("192.168.1.20:1900"), ""},
		{"a stack's address on another link", a, "ve-b", announce("239.255.255.250:1900"), ""},
		{"not a stack", netip.MustParseAddr("10.99.3.2"), "ve-c", announce("239.255.255.250:1900"), ""},
		{"a query from a stack", a, "ve-a", mcast.Frame{Type: mcast.Query, Addr: ap("239.255.255.250:1900")}.Marshal(), ""},
		{"another version", a, "ve-a", append([]byte{mcast.Version + 1}, announce("239.255.255.250:1900")[1:]...), ""},
	} {
		dst, port, _, why := tn.admit(tc.src, tc.iface, tc.frame, now)
		got := ""
		if why == "" {
			got = dst.String()
			if port != 1900 && port != 3702 {
				t.Errorf("%s: sent from port %d", tc.name, port)
			}
		}
		if got != tc.dst {
			t.Errorf("%s: to %q (%s), want %q", tc.name, got, why, tc.dst)
		}
	}

	// A stack's replies to one search stop at the cap, and the search
	// ends with its TTL.
	tn = tunnelFor(t)
	q, _ = tn.query(ap("192.168.1.20:5000"), ap("239.255.255.250:1900"), 2, []byte("M-SEARCH"), notLocal, now)
	flow, _ = mcast.Parse(q)
	n := 0
	for i := range 100 {
		if _, _, _, why := tn.admit(a, "ve-a", reply(flow.Flow), now.Add(time.Duration(i)*time.Second/20)); why == "" {
			n++
		}
	}
	if n != mcastFlowReplies {
		t.Errorf("%d replies went through, want %d", n, mcastFlowReplies)
	}
	if _, _, _, why := tn.admit(b, "ve-b", reply(flow.Flow), now.Add(mcastFlowTTL)); why != "no live search" {
		t.Errorf("a reply after the TTL: %q", why)
	}

	// A stack's frames are rate limited.
	tn = tunnelFor(t)
	n = 0
	for range 1000 {
		if _, _, _, why := tn.admit(a, "ve-a", announce("239.255.255.250:1900"), now); why == "" {
			n++
		}
	}
	if n != int(mcastBurst) {
		t.Errorf("%d announcements of a flood went through, want %d", n, int(mcastBurst))
	}
}

func TestTunnelWritesTheRelaysConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tn := tunnelFor(t)
	clear(tn.stacks)
	tn.lanNets = nil
	// No sockets: the LAN has no address, so nothing opens; the config is
	// written only with one.
	path := filepath.Join(dir, "net", mcast.ConfigFile)
	st := mcastStack{Name: "a", Iface: "ve-a", Host: netip.MustParseAddr("10.99.1.1"), Addr: netip.MustParseAddr("10.99.1.2"), Protocols: []string{"wsd"}, ConfigPath: path}
	nets := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}
	if err := writeRelayConfig(st, netip.MustParseAddr("192.168.1.5"), nets); err != nil {
		t.Fatal(err)
	}
	c, err := mcast.ReadConfig(path)
	if err != nil || c.LAN != netip.MustParseAddr("192.168.1.5") || c.Self != st.Addr || c.Host != st.Host || !slices.Equal(c.Protocols, []string{"wsd"}) || !slices.Equal(c.LANNets, nets) {
		t.Errorf("config %+v, %v", c, err)
	}
	b, _ := os.ReadFile(path)
	var raw map[string]any
	if json.Unmarshal(b, &raw) != nil || raw["lan"] != "192.168.1.5" {
		t.Errorf("config file %s", b)
	}
	tn.stacks["a"] = &st
	tn.drop("a")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the config is left after the drop: %v", err)
	}
}

package stacks

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/hostcfg"
)

const v11Manifest = `{
  "version": "1.0",
  "name": "sync",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "ports": [{"port": 22000, "from": ["lan"]}, {"port": 22000, "proto": "udp", "from": ["lan"]}],
    "discovery": [{"port": 21027}]
  }
}`

func TestV11Discovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, manifest, want string }{
		{"DHCP", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"port":67}]}}`, "grants.discovery[0].port: 67 belongs to the host"},
		{"DNS", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"port":53}]}}`, "belongs to the host"},
		{"twice", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"port":21027},{"port":21027}]}}`, "grants.discovery[1].port: 21027 is listed twice"},
		{"no port", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{}]}}`, "grants.discovery[0].port"},
		{"a protocol", `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[{"port":21027,"proto":"udp"}]}}`, "proto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tc.manifest), "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}

	m, err := ParseManifest([]byte(v11Manifest), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Discovery) != 1 || m.Discovery[0].Port != 21027 {
		t.Errorf("discovery = %+v", m.Discovery)
	}
	want := Grant{
		Key:     "discovery:21027",
		Kind:    GrantDiscovery,
		Subject: "21027/udp",
		Fields:  []GrantField{{Name: "mode", Value: "broadcast"}},
	}
	if g := m.Grants(); !reflect.DeepEqual(g[len(g)-1], want) {
		t.Errorf("grants = %+v", g)
	}

	// Empty discovery list normalizes away when encoded.
	plain, err := ParseManifest([]byte(`{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","grants":{"discovery":[]}}`), "")
	if err != nil || strings.Contains(encode(plain), "discovery") || plain.Discovery != nil {
		t.Errorf("an empty discovery list: %s, %v", encode(plain), err)
	}
}

func TestNewGrantsForDiscovery(t *testing.T) {
	t.Parallel()
	approved := mustParse(t, v11Manifest)
	if g := NewGrants(approved, approved); len(g) != 0 {
		t.Errorf("the same manifest asks for %+v", g)
	}
	more := mustParse(t, strings.Replace(v11Manifest, `[{"port": 21027}]`, `[{"port": 21027}, {"port": 32414}]`, 1))
	g := NewGrants(approved, more)
	if len(g) != 1 || g[0].Kind != GrantDiscovery || g[0].Subject != "32414/udp" {
		t.Errorf("new grants = %+v", g)
	}
	if g := NewGrants(more, approved); len(g) != 0 {
		t.Errorf("dropping a port asks for %+v", g)
	}
}

func TestApproveRefusesADiscoveryPortAnotherStackRelays(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", v11Manifest)
	if _, err := svc.Add(ctx, "github:example/stack-sync", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "sync", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	fs.set("bbbbbbb1", `{"version":"1.0","name":"other","nixpkgs":"nixos-unstable","grants":{"discovery":[{"port":21027}]}}`)
	if _, err := svc.Add(ctx, "github:example/stack-other", ""); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Approve(ctx, "other", "bbbbbbb1")
	wantCode(t, err, 409, "discovery_taken")
}

func TestIdleDiscoveryWithoutALAN(t *testing.T) {
	t.Parallel()
	m := mustParse(t, v11Manifest)
	idle := idleGrants(m, nil, Nets{})
	if len(idle) != 3 || idle[2].Kind != GrantDiscovery || !strings.Contains(idle[2].Reason, "no LAN subnet") {
		t.Errorf("idle = %+v", idle)
	}
	if idle := idleGrants(m, nil, Nets{LAN: []string{"192.168.1.0/24"}}); len(idle) != 0 {
		t.Errorf("idle with a LAN = %+v", idle)
	}
}

func TestNftRulesetRelaysDiscovery(t *testing.T) {
	t.Parallel()
	disc := discoveryRules{Ports: []int{21027}, LAN: []string{"192.168.1.0/24"}}
	got, err := nftRuleset("sync", "10.99.4.0/24", nil, nil, false, linkRules{}, disc)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		// The stack's broadcasts reach the relay on the host.
		"\t\tfib daddr type broadcast udp dport 21027 accept\n\t\treject with icmpx admin-prohibited\n",
		// The LAN's packets to the host on the port are marked for the host's table.
		"\tchain discovery_in {\n\t\ttype filter hook prerouting priority filter; policy accept;\n" +
			"\t\tiifname != \"ve-*\" ip saddr { 192.168.1.0/24 } fib daddr type { local, broadcast } udp dport 21027 meta mark set 0xd15\n\t}\n",
		// What the relay writes to the stack itself is not tracked.
		"\tchain discovery_untracked {\n\t\ttype filter hook output priority raw; policy accept;\n\t\tmeta mark 0xd15 ip daddr 10.99.4.2 notrack\n\t}\n",
		// A relayed LAN broadcast, written to the host's address, goes to the stack.
		"\tchain discovery_out {\n\t\ttype nat hook output priority dstnat; policy accept;\n" +
			"\t\tmeta mark 0xd15 ip daddr != 10.99.4.2 udp dport 21027 dnat ip to 10.99.4.2\n\t}\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("ruleset lacks\n%s\nin\n%s", want, got)
		}
	}
	// The stack's default-deny on the LAN stays: no new forward rule.
	plain, _ := nftRuleset("sync", "10.99.4.0/24", nil, nil, false, linkRules{}, discoveryRules{})
	fwd := func(r string) string {
		r = r[strings.Index(r, "chain forward"):]
		return r[:strings.Index(r, "\t}\n")]
	}
	if fwd(got) != fwd(plain) {
		t.Errorf("discovery changed the forward chain:\n%s", got)
	}

	many, _ := nftRuleset("sync", "10.99.4.0/24", nil, nil, false, linkRules{}, discoveryRules{Ports: []int{32410, 32414}, LAN: []string{"192.168.1.0/24", "192.168.2.0/24"}})
	if !strings.Contains(many, "ip saddr { 192.168.1.0/24, 192.168.2.0/24 } fib daddr type { local, broadcast } udp dport { 32410, 32414 } meta mark set 0xd15") {
		t.Errorf("two ports and two LANs:\n%s", many)
	}
	// With no LAN subnet nothing is relayed.
	if none, _ := nftRuleset("sync", "10.99.4.0/24", nil, nil, false, linkRules{}, discoveryRules{Ports: []int{21027}}); strings.Contains(none, "discovery") || strings.Contains(none, "0xd15") {
		t.Errorf("rules without a LAN:\n%s", none)
	}
}

func TestRelayMarkIsTheHostTables(t *testing.T) {
	t.Parallel()
	if RelayMark != hostcfg.RelayMark {
		t.Fatalf("stacks.RelayMark %#x, hostcfg.RelayMark %#x", RelayMark, hostcfg.RelayMark)
	}
	if !strings.Contains(hostcfg.Ruleset(hostcfg.Snapshot{}), "\t\tmeta mark 0xd15 accept\n") {
		t.Error("the host's table does not accept the relay's mark")
	}
}

func TestClassifyRelayPackets(t *testing.T) {
	t.Parallel()
	owner := RelayStack{Name: "sync", Iface: "ve-sync", Addr: netip.MustParseAddr("10.99.4.2"), Net: netip.MustParsePrefix("10.99.4.0/24"), Ports: []int{21027}}
	lan := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}
	local := func(a netip.Addr) bool {
		return a == netip.MustParseAddr("192.168.1.5") || a == netip.MustParseAddr("10.99.4.1")
	}
	ap := netip.MustParseAddrPort
	for _, tc := range []struct {
		name      string
		p         relayPacket
		answering bool
		want      relayAction
	}{
		{"stack to its subnet's broadcast", relayPacket{ap("10.99.4.2:40000"), ap("10.99.4.255:21027"), "ve-sync"}, false, relayToLAN},
		{"stack to the limited broadcast", relayPacket{ap("10.99.4.2:40000"), ap("255.255.255.255:21027"), "ve-sync"}, false, relayToLAN},
		{"stack unicast to the host", relayPacket{ap("10.99.4.2:40000"), ap("10.99.4.1:21027"), "ve-sync"}, false, relayDrop},
		{"spoofed source on the stack's link", relayPacket{ap("10.99.5.2:40000"), ap("10.99.4.255:21027"), "ve-sync"}, false, relayDrop},
		{"another stack's link", relayPacket{ap("10.99.4.2:40000"), ap("255.255.255.255:21027"), "ve-other"}, false, relayDrop},
		{"LAN to the subnet's broadcast", relayPacket{ap("192.168.1.20:5000"), ap("192.168.1.255:21027"), "eth0"}, false, relayToStack},
		{"LAN to the limited broadcast", relayPacket{ap("192.168.1.20:5000"), ap("255.255.255.255:21027"), "eth0"}, false, relayToStack},
		{"the host's own broadcast, looped back", relayPacket{ap("192.168.1.5:21027"), ap("192.168.1.255:21027"), "eth0"}, false, relayDrop},
		{"from outside the LAN", relayPacket{ap("203.0.113.9:5000"), ap("255.255.255.255:21027"), "eth0"}, false, relayDrop},
		{"another subnet's broadcast", relayPacket{ap("192.168.1.20:5000"), ap("192.168.2.255:21027"), "eth0"}, false, relayDrop},
		{"LAN answer to the stack's broadcast", relayPacket{ap("192.168.1.20:21027"), ap("192.168.1.5:21027"), "eth0"}, true, relayAnswerIn},
		{"LAN unicast long after a broadcast", relayPacket{ap("192.168.1.20:21027"), ap("192.168.1.5:21027"), "eth0"}, false, relayDrop},
	} {
		if got := classify(tc.p, owner, lan, local, tc.answering); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestBroadcastAddr(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"192.168.1.0/24": "192.168.1.255", "10.99.4.0/24": "10.99.4.255", "10.0.0.0/8": "10.255.255.255", "192.168.7.128/25": "192.168.7.255"} {
		if got := broadcastAddr(netip.MustParsePrefix(in)); got.String() != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestUDPPacket(t *testing.T) {
	t.Parallel()
	payload := []byte("hello")
	b := udpPacket(netip.MustParseAddrPort("192.168.1.20:5000"), netip.MustParseAddrPort("192.168.1.5:21027"), payload)
	if len(b) != 33 || b[0] != 0x45 || b[9] != 17 || binary.BigEndian.Uint16(b[2:]) != 33 {
		t.Fatalf("header % x", b[:20])
	}
	if net.IP(b[12:16]).String() != "192.168.1.20" || net.IP(b[16:20]).String() != "192.168.1.5" {
		t.Errorf("addresses % x", b[12:20])
	}
	u := b[20:]
	if binary.BigEndian.Uint16(u) != 5000 || binary.BigEndian.Uint16(u[2:]) != 21027 || binary.BigEndian.Uint16(u[4:]) != 13 || string(u[8:]) != "hello" {
		t.Errorf("udp % x", u)
	}
	// A datagram with a right checksum sums to 0xffff with its pseudo-header.
	var sum uint32
	for _, w := range [][]byte{b[12:20], {0, 17, 0, 13}, u, {0}} {
		for i := 0; i+1 < len(w); i += 2 {
			sum += uint32(binary.BigEndian.Uint16(w[i:]))
		}
	}
	sum += uint32(u[12]) << 8 // the odd last byte
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	if sum != 0xffff {
		t.Errorf("checksum %#x does not verify (%#x)", binary.BigEndian.Uint16(u[6:]), sum)
	}
}

// The listener reports each packet's destination, which tells a broadcast
// from a unicast.
func TestRelayListenerReadsTheDestination(t *testing.T) {
	t.Parallel()
	probe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	probe.Close()
	l, err := listenRelay(port)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("udp4", net.JoinHostPort("127.0.0.1", strings.TrimPrefix(l.LocalAddr().String(), "0.0.0.0:")))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	buf, oob := make([]byte, 16), make([]byte, 64)
	_, oobn, _, _, err := l.ReadMsgUDPAddrPort(buf, oob)
	if err != nil {
		t.Fatal(err)
	}
	dst, ifindex, ok := pktinfo(oob[:oobn])
	if !ok || dst.String() != "127.0.0.1" || ifindex == 0 {
		t.Errorf("pktinfo: %v %d %v", dst, ifindex, ok)
	}
}

package main

import (
	"encoding/binary"
	"net/netip"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"homelab-ngx.com/core/internal/mcast"
)

// ipUDP is an IPv4 UDP packet as a packet socket gives it.
func ipUDP(src, dst netip.AddrPort, payload []byte, frag uint16) []byte {
	b := make([]byte, 28+len(payload))
	b[0] = 0x45
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
	binary.BigEndian.PutUint16(b[6:], frag)
	b[9] = 17
	s, d := src.Addr().As4(), dst.Addr().As4()
	copy(b[12:], s[:])
	copy(b[16:], d[:])
	binary.BigEndian.PutUint16(b[20:], src.Port())
	binary.BigEndian.PutUint16(b[22:], dst.Port())
	binary.BigEndian.PutUint16(b[24:], uint16(8+len(payload)))
	copy(b[28:], payload)
	return b
}

func TestOutgoingUDP(t *testing.T) {
	t.Parallel()
	self := netip.MustParseAddr("10.99.1.2")
	group := netip.MustParseAddrPort("239.255.255.250:1900")
	from := netip.AddrPortFrom(self, 1900)
	dst, p, ok := outgoingUDP(append(ipUDP(from, group, []byte("NOTIFY *"), 0x4000), 0, 0), self)
	if !ok || dst != group || string(p) != "NOTIFY *" {
		t.Errorf("got %v %q %v", dst, p, ok)
	}
	if _, _, ok := outgoingUDP(ipUDP(netip.MustParseAddrPort("10.99.1.9:1900"), group, []byte("x"), 0), self); ok {
		t.Error("another source passed")
	}
	if _, _, ok := outgoingUDP(ipUDP(from, group, []byte("x"), 0x2000), self); ok {
		t.Error("a first fragment passed")
	}
	if _, _, ok := outgoingUDP(ipUDP(from, group, []byte("x"), 0)[:25], self); ok {
		t.Error("a short packet passed")
	}
}

func TestAnnouncesOnlyGrantedProtocols(t *testing.T) {
	t.Parallel()
	ssdp := mcast.Protocols["ssdp"].Group
	wsd := mcast.Protocols["wsd"].Group
	cfg := mcast.Config{Protocols: []string{"ssdp"}}
	if !announces(cfg, ssdp, []byte("NOTIFY * HTTP/1.1\r\n")) {
		t.Error("an SSDP NOTIFY is not passed on")
	}
	if announces(cfg, ssdp, []byte("M-SEARCH * HTTP/1.1\r\n")) {
		t.Error("the stack's own search is passed on")
	}
	if announces(cfg, wsd, []byte("<a>/discovery/Hello</a>")) || granted(cfg, wsd) {
		t.Error("an ungranted protocol is passed on")
	}
}

// runBPF runs the few classic BPF instructions announceFilter uses on an
// IPv4 packet of the given packet type, and returns what it keeps.
func runBPF(t *testing.T, prog []unix.SockFilter, pkt []byte, pktType uint32) uint32 {
	t.Helper()
	var a, x uint32
	for pc := 0; pc < len(prog); pc++ {
		in := prog[pc]
		switch in.Code {
		case unix.BPF_LD | unix.BPF_W | unix.BPF_ABS:
			if in.K != 0xfffff004 {
				t.Fatalf("load of %#x", in.K)
			}
			a = pktType
		case unix.BPF_LD | unix.BPF_B | unix.BPF_ABS:
			a = uint32(pkt[in.K])
		case unix.BPF_LD | unix.BPF_H | unix.BPF_ABS:
			a = uint32(binary.BigEndian.Uint16(pkt[in.K:]))
		case unix.BPF_LD | unix.BPF_H | unix.BPF_IND:
			a = uint32(binary.BigEndian.Uint16(pkt[x+in.K:]))
		case unix.BPF_LDX | unix.BPF_B | unix.BPF_MSH:
			x = 4 * uint32(pkt[in.K]&0x0f)
		case unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K:
			if a == in.K {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K:
			if a&in.K != 0 {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case unix.BPF_RET | unix.BPF_K:
			return in.K
		default:
			t.Fatalf("instruction %#x", in.Code)
		}
	}
	t.Fatal("ran off the end")
	return 0
}

func TestAnnounceFilter(t *testing.T) {
	t.Parallel()
	prog := announceFilter()
	self := netip.MustParseAddrPort("10.99.1.2:40000")
	ap := netip.MustParseAddrPort
	for _, tc := range []struct {
		name    string
		pkt     []byte
		pktType uint32
		keep    bool
	}{
		{"an SSDP NOTIFY", ipUDP(self, ap("239.255.255.250:1900"), []byte("NOTIFY"), 0x4000), unix.PACKET_OUTGOING, true},
		{"a WSD Hello", ipUDP(self, ap("239.255.255.250:3702"), []byte("Hello"), 0), unix.PACKET_OUTGOING, true},
		{"GDM, which announces nothing", ipUDP(self, ap("239.0.0.250:32414"), []byte("x"), 0), unix.PACKET_OUTGOING, false},
		{"a stream", ipUDP(self, ap("192.168.7.20:50000"), []byte("x"), 0), unix.PACKET_OUTGOING, false},
		{"incoming", ipUDP(ap("10.99.1.1:1900"), ap("239.255.255.250:1900"), []byte("x"), 0), unix.PACKET_HOST, false},
		{"a fragment", ipUDP(self, ap("239.255.255.250:1900"), []byte("x"), 0x2000), unix.PACKET_OUTGOING, false},
	} {
		if got := runBPF(t, prog, tc.pkt, tc.pktType) != 0; got != tc.keep {
			t.Errorf("%s: kept %v", tc.name, got)
		}
	}
	tcp := ipUDP(self, ap("239.255.255.250:1900"), []byte("x"), 0)
	tcp[9] = unix.IPPROTO_TCP
	if runBPF(t, prog, tcp, unix.PACKET_OUTGOING) != 0 {
		t.Error("TCP kept")
	}
}

func TestLANRules(t *testing.T) {
	t.Parallel()
	cfg := mcast.Config{
		Host: netip.MustParseAddr("10.99.2.1"), Self: netip.MustParseAddr("10.99.2.2"), LAN: netip.MustParseAddr("192.168.1.5"),
		LANNets:   []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("192.168.2.0/24")},
		Protocols: []string{"ssdp"},
	}
	reset := "table ip homelab_relay\ndelete table ip homelab_relay\n"
	on := lanRules(cfg, "host0", true)
	if !strings.HasPrefix(on, reset) {
		t.Errorf("the rules do not replace the table:\n%s", on)
	}
	want := `iifname "host0" ip saddr { 192.168.1.0/24, 192.168.2.0/24 } ip daddr 10.99.2.2 dnat to 192.168.1.5`
	if !strings.Contains(on, want) {
		t.Errorf("rules\n%s\nlack\n%s", on, want)
	}
	if off := lanRules(cfg, "host0", false); off != reset {
		t.Errorf("off: %q", off)
	}
	cfg.LANNets = nil
	if none := lanRules(cfg, "host0", true); none != reset {
		t.Errorf("without LAN subnets: %q", none)
	}
}

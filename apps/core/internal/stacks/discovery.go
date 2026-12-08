package stacks

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"homelab-ngx.com/core/internal/httpx"
)

// discoveryEnforcer relays UDP broadcast and multicast discovery traffic
// between a stack and the host's LAN.
var discoveryEnforcer = grantEnforcer{
	name: "discovery",
	owns: map[StackGrantKind]bool{
		GrantRoute:      false,
		GrantStorage:    false,
		GrantGPU:        false,
		GrantEgress:     false,
		GrantPort:       false,
		GrantDiscovery:  true,
		GrantAnnounce:   false,
		GrantContainers: false,
		GrantAPI:        false,
	},
	canBeIdle: map[StackGrantKind]bool{
		GrantDiscovery: true,
	},
	idle: func(e GrantEntry, m Manifest, vars []storedVar, nets Nets) (IdleGrant, bool) {
		d, ok := e.(Discovery)
		if !ok {
			return IdleGrant{}, false
		}
		if why, code, v, idle := idleRefs(m, vars, nets, []string{FromLAN}); idle {
			return IdleGrant{Grant: grantOf(d), Reason: why, ReasonCode: code, Variable: v}, true
		}
		return IdleGrant{}, false
	},
	clash: func(_ string, mine []GrantEntry, other string, theirs []GrantEntry) error {
		otherDisc := grantsOf[Discovery](theirs)
		for _, d := range grantsOf[Discovery](mine) {
			// Many stacks may share a protocol: each gets the LAN's
			// searches and answers for itself.
			if d.Protocol != "" {
				continue
			}
			for _, o := range otherDisc {
				if o.Protocol == "" && o.Port == d.Port {
					return httpx.Conflict("discovery_taken", "broadcasts on UDP port %d are already relayed to stack %q", d.Port, other)
				}
			}
		}
		return nil
	},
}

// The discovery relay carries IPv4 broadcasts on a stack's discovery ports
// between the host's LAN and the stack, which sits behind its own routed
// link and never sees the LAN's broadcasts. For each port a running stack
// relays, the daemon listens on 0.0.0.0:<port> and handles four kinds of
// packet (classify):
//
//   - a broadcast from the stack goes out to each LAN subnet's broadcast
//     address from the host's own address and the same port, so the LAN
//     sees the host as the sender and connects to its port grants;
//   - a broadcast from a LAN client L:r is written into the stack with a
//     raw socket as L:r → H:port, H being the host's address on that LAN,
//     marked RelayMark. The stack's table forwards it to the stack
//     (nftRuleset), so the stack sees the client's address and its reply is
//     that flow's answer: conntrack sends it back to L:r as from H:port;
//   - a unicast from a LAN client to H:port, within relayAnswerWindow of the
//     stack's last broadcast, is an answer to that broadcast: it is written
//     to the stack's port that broadcast, from the client's address,
//     untracked, so the stack cannot answer it beyond its egress grants;
//   - anything else is dropped.
//
// Protocols that put the stack's own address in the payload (SSDP, mDNS,
// WS-Discovery) are not helped by this, and multicast is not relayed.

// RelayMark marks the packets the relay writes, and the LAN packets a
// stack's table lets in to the relay; the host's table accepts it
// (hostcfg.Ruleset). It keeps clear of the bits Tailscale uses (0xff0000).
const RelayMark = 0xd15

// relayAnswerWindow is how long after a stack's broadcast a unicast from the
// LAN to the port counts as an answer to it, as long as conntrack keeps an
// unanswered UDP flow.
const relayAnswerWindow = 30 * time.Second

// RelayStack is a running stack as the discovery relay sees it.
type RelayStack struct {
	Name  string
	Iface string       // the host side of its veth
	Addr  netip.Addr   // the stack's address
	Net   netip.Prefix // its subnet
	Ports []int
}

// DiscoveryRelay carries a running stack's IPv4 broadcast discovery ports
// between the stack and the host's LAN.
type DiscoveryRelay interface {
	Set(st RelayStack, lan []string)
	Drop(name string)
}

// relayPacket is one packet the relay received: its source, its
// destination (the IP header's) and the interface it came in on.
type relayPacket struct {
	Src, Dst netip.AddrPort
	Iface    string
}

type relayAction int

const (
	relayDrop     relayAction = iota
	relayToLAN                // a stack's broadcast, out to the LAN
	relayToStack              // a LAN broadcast, into the stack
	relayAnswerIn             // a LAN answer to the stack's broadcast
)

// classify decides what the relay does with p, received on a port owner
// relays. lan are the host's LAN subnets; local reports whether an address
// is the host's own. answering is whether the stack broadcast on the port
// within relayAnswerWindow.
func classify(p relayPacket, owner RelayStack, lan []netip.Prefix, local func(netip.Addr) bool, answering bool) relayAction {
	src, dst := p.Src.Addr(), p.Dst.Addr()
	limited := dst == netip.AddrFrom4([4]byte{255, 255, 255, 255})
	if p.Iface == owner.Iface {
		if src == owner.Addr && (limited || dst == broadcastAddr(owner.Net)) {
			return relayToLAN
		}
		return relayDrop
	}
	if local(src) || !slices.ContainsFunc(lan, func(n netip.Prefix) bool { return n.Contains(src) }) {
		return relayDrop
	}
	if limited || slices.ContainsFunc(lan, func(n netip.Prefix) bool { return dst == broadcastAddr(n) }) {
		return relayToStack
	}
	if answering && local(dst) {
		return relayAnswerIn
	}
	return relayDrop
}

// broadcastAddr is n's directed broadcast address.
func broadcastAddr(n netip.Prefix) netip.Addr {
	a := n.Masked().Addr().As4()
	v := binary.BigEndian.Uint32(a[:]) | (1<<(32-n.Bits()) - 1)
	binary.BigEndian.PutUint32(a[:], v)
	return netip.AddrFrom4(a)
}

// udpPacket is an IPv4 UDP datagram from src to dst carrying payload, for a
// raw socket. The kernel fills in the IP header's checksum and id.
func udpPacket(src, dst netip.AddrPort, payload []byte) []byte {
	const ipLen, udpLen = 20, 8
	b := make([]byte, ipLen+udpLen+len(payload))
	b[0] = 0x45
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
	b[6] = 0x40 // don't fragment
	b[8] = 64
	b[9] = syscall.IPPROTO_UDP
	s, d := src.Addr().As4(), dst.Addr().As4()
	copy(b[12:], s[:])
	copy(b[16:], d[:])
	u := b[ipLen:]
	binary.BigEndian.PutUint16(u[0:], src.Port())
	binary.BigEndian.PutUint16(u[2:], dst.Port())
	binary.BigEndian.PutUint16(u[4:], uint16(udpLen+len(payload)))
	copy(u[udpLen:], payload)
	// The checksum covers a pseudo-header of the addresses, the protocol
	// and the length, then the UDP header and payload.
	var sum uint32
	add := func(p []byte) {
		for i := 0; i+1 < len(p); i += 2 {
			sum += uint32(binary.BigEndian.Uint16(p[i:]))
		}
		if len(p)%2 == 1 {
			sum += uint32(p[len(p)-1]) << 8
		}
	}
	add(b[12:20])
	sum += syscall.IPPROTO_UDP + uint32(len(u))
	add(u)
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	c := ^uint16(sum)
	if c == 0 {
		c = 0xffff
	}
	binary.BigEndian.PutUint16(u[6:], c)
	return b
}

// discoveryRelay runs the relay's listeners. Set and Drop keep it in step
// with the stacks' firewalls.
type discoveryRelay struct {
	log *slog.Logger

	mu     sync.Mutex
	lan    []netip.Prefix
	stacks map[string]RelayStack
	ports  map[int]*relayPort
	raw    int // the raw socket, -1 until the first write
}

// relayPort is one port's listener.
type relayPort struct {
	conn *net.UDPConn
	// last is the stack's last broadcast on the port: where it came from
	// and when. Guarded by discoveryRelay.mu.
	last   netip.AddrPort
	lastAt time.Time
}

// NewDiscoveryRelay returns the host's UDP broadcast discovery relay.
func NewDiscoveryRelay(log *slog.Logger) DiscoveryRelay {
	return newDiscoveryRelay(log)
}

func newDiscoveryRelay(log *slog.Logger) *discoveryRelay {
	return &discoveryRelay{log: log, stacks: map[string]RelayStack{}, ports: map[int]*relayPort{}, raw: -1}
}

// Set relays st's ports for the LAN subnets lan, replacing what it relayed
// before. A stack with no ports relays nothing.
func (r *discoveryRelay) Set(st RelayStack, lan []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lan = r.lan[:0]
	for _, c := range lan {
		if p, err := netip.ParsePrefix(c); err == nil && p.Addr().Is4() {
			r.lan = append(r.lan, p.Masked())
		}
	}
	if len(st.Ports) == 0 {
		delete(r.stacks, st.Name)
	} else {
		r.stacks[st.Name] = st
	}
	r.syncLocked()
}

// Drop stops relaying for the stack.
func (r *discoveryRelay) Drop(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.stacks, name)
	r.syncLocked()
}

// syncLocked opens a listener for each port a stack relays and closes the
// rest.
func (r *discoveryRelay) syncLocked() {
	want := map[int]bool{}
	if len(r.lan) > 0 {
		for _, st := range r.stacks {
			for _, p := range st.Ports {
				want[p] = true
			}
		}
	}
	for p, l := range r.ports {
		if !want[p] {
			_ = l.conn.Close()
			delete(r.ports, p)
		}
	}
	for p := range want {
		if r.ports[p] != nil {
			continue
		}
		conn, err := listenRelay(p)
		if err != nil {
			r.log.Error("discovery relay: cannot listen", "port", p, "error", err)
			continue
		}
		l := &relayPort{conn: conn}
		r.ports[p] = l
		go r.serve(p, l)
	}
}

// listenRelay listens on 0.0.0.0:port for broadcasts and unicast, with each
// packet's destination and interface. SO_REUSEADDR lets another socket on
// the host share the port.
func listenRelay(port int) (*net.UDPConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			for _, o := range [][2]int{{unix.SOL_SOCKET, unix.SO_REUSEADDR}, {unix.SOL_SOCKET, unix.SO_BROADCAST}, {unix.IPPROTO_IP, unix.IP_PKTINFO}} {
				if serr = unix.SetsockoptInt(int(fd), o[0], o[1], 1); serr != nil {
					return
				}
			}
		})
		return errors.Join(err, serr)
	}}
	c, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return nil, err
	}
	return c.(*net.UDPConn), nil
}

// serve relays what the port's listener receives until it is closed.
func (r *discoveryRelay) serve(port int, l *relayPort) {
	buf := make([]byte, 65535)
	oob := make([]byte, unix.CmsgSpace(unix.SizeofInet4Pktinfo))
	for {
		n, oobn, _, src, err := l.conn.ReadMsgUDPAddrPort(buf, oob)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				r.log.Error("discovery relay: reading", "port", port, "error", err)
			}
			return
		}
		dst, ifindex, ok := pktinfo(oob[:oobn])
		if !ok {
			continue
		}
		ifc, err := net.InterfaceByIndex(ifindex)
		if err != nil {
			continue
		}
		p := relayPacket{Src: netip.AddrPortFrom(src.Addr().Unmap(), src.Port()), Dst: netip.AddrPortFrom(dst, uint16(port)), Iface: ifc.Name}
		if err := r.handle(port, l, p, ifc, buf[:n]); err != nil {
			r.log.Warn("discovery relay: not relayed", "port", port, "from", p.Src, "to", p.Dst, "error", err)
		}
	}
}

// pktinfo reads the destination and interface of a packet from its control
// messages.
func pktinfo(oob []byte) (netip.Addr, int, bool) {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return netip.Addr{}, 0, false
	}
	for _, m := range msgs {
		if m.Header.Level == unix.IPPROTO_IP && m.Header.Type == unix.IP_PKTINFO && len(m.Data) >= unix.SizeofInet4Pktinfo {
			ifindex := int(binary.NativeEndian.Uint32(m.Data[0:4]))
			// Inet4Pktinfo: ifindex, spec_dst, addr (the header's destination).
			return netip.AddrFrom4([4]byte(m.Data[8:12])), ifindex, true
		}
	}
	return netip.Addr{}, 0, false
}

func (r *discoveryRelay) handle(port int, l *relayPort, p relayPacket, ifc *net.Interface, payload []byte) error {
	r.mu.Lock()
	var owner RelayStack
	found := false
	for _, st := range r.stacks {
		if slices.Contains(st.Ports, port) {
			owner, found = st, true
			break
		}
	}
	lan := slices.Clone(r.lan)
	answering := l.last.IsValid() && time.Since(l.lastAt) < relayAnswerWindow
	last := l.last
	r.mu.Unlock()
	if !found {
		return nil
	}
	switch classify(p, owner, lan, isLocalAddr, answering) {
	case relayToLAN:
		r.mu.Lock()
		l.last, l.lastAt = p.Src, time.Now()
		r.mu.Unlock()
		var errs []error
		for _, n := range lan {
			_, err := l.conn.WriteToUDPAddrPort(payload, netip.AddrPortFrom(broadcastAddr(n), uint16(port)))
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	case relayToStack:
		h, ok := ifaceAddrIn(ifc, lan, p.Src.Addr())
		if !ok {
			return fmt.Errorf("the host has no address on %s in the client's LAN", ifc.Name)
		}
		return r.writeRaw(udpPacket(p.Src, netip.AddrPortFrom(h, uint16(port)), payload), h)
	case relayAnswerIn:
		return r.writeRaw(udpPacket(p.Src, netip.AddrPortFrom(owner.Addr, last.Port()), payload), owner.Addr)
	}
	return nil
}

// writeRaw sends a whole IPv4 packet, marked RelayMark, towards dst.
func (r *discoveryRelay) writeRaw(pkt []byte, dst netip.Addr) error {
	r.mu.Lock()
	if r.raw < 0 {
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.IPPROTO_RAW)
		if err != nil {
			r.mu.Unlock()
			return fmt.Errorf("opening a raw socket: %w", err)
		}
		if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_MARK, RelayMark); err != nil {
			_ = unix.Close(fd)
			r.mu.Unlock()
			return fmt.Errorf("marking the raw socket: %w", err)
		}
		r.raw = fd
	}
	fd := r.raw
	r.mu.Unlock()
	return unix.Sendto(fd, pkt, 0, &unix.SockaddrInet4{Addr: dst.As4()})
}

// ifaceAddrIn is the host's IPv4 address on ifc in the LAN subnet that
// holds client.
func ifaceAddrIn(ifc *net.Interface, lan []netip.Prefix, client netip.Addr) (netip.Addr, bool) {
	addrs, err := ifc.Addrs()
	if err != nil {
		return netip.Addr{}, false
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP.To4())
		if !ok {
			continue
		}
		ones, _ := ipn.Mask.Size()
		if netip.PrefixFrom(ip, ones).Masked().Contains(client) {
			return ip, true
		}
	}
	return netip.Addr{}, false
}

// isLocalAddr reports whether a is one of the host's own addresses.
func isLocalAddr(a netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, x := range addrs {
		if ipn, ok := x.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP.To4()); ok && ip == a {
				return true
			}
		}
	}
	return false
}

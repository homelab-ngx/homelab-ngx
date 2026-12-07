package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"homelab-ngx.com/core/internal/mcast"
)

// The multicast tunnel is the host's half of a stack's discovery protocols
// (manifest version 12; package mcast has the other half's view). The host
// joins each granted protocol's group on its LAN. A LAN client's search
// there goes to every stack granted the protocol as a Query frame, to the
// relay in the stack on mcast.TunnelPort. The relay re-emits it in the
// stack, rewrites the stack's address in the answers to the host's LAN
// address, and sends them back as Reply frames, with the stack's own
// announcements as Announce frames.
//
// The tunnel reads no protocol. It holds a stack to its grant:
//
//   - frames count only from the stack's address on its own veth;
//   - a Reply goes to the client of a live Query (mcastFlowTTL) that went to
//     this stack, at most mcastFlowReplies times;
//   - an Announce goes only to a group the stack is granted;
//   - each stack has a token bucket of frames (mcastRate, mcastBurst), and
//     the LAN one of searches;
//   - payloads are at most mcast.MaxPayload bytes.
//
// What the stack's announcements say is its own; the grant is that the
// stack may announce on the group.
//
// The tunnel uses one LAN: the first of the host's LAN subnets it has an
// address in. That address is what the relay writes in place of the
// stack's, and the tunnel writes it into the stack's mcast.ConfigFile.

const (
	mcastFlowTTL     = 10 * time.Second
	mcastFlowReplies = 32
	mcastMaxFlows    = 1024
	mcastRate        = 50.0 // frames per second per stack
	mcastBurst       = 100.0
	mcastLANRate     = 50.0 // searches per second from the LAN
	mcastLANBurst    = 100.0
	mcastResync      = 30 * time.Second
	mcastTTL         = 2 // hops for what goes out to the LAN
)

// McastStack is a running stack with discovery protocols.
type McastStack struct {
	Name      string
	Iface     string     // the host side of its veth
	Host      netip.Addr // the host's address on the veth
	Addr      netip.Addr // the stack's
	Protocols []string
	// ConfigPath is the relay's config file in the stack's net directory.
	ConfigPath string
}

// McastTunnel carries a running stack's multicast discovery protocols between
// the stack's relay and the host's LAN.
type McastTunnel interface {
	Set(st McastStack, lan []string)
	Drop(name string)
}

func (st McastStack) granted(g netip.AddrPort) bool {
	return slices.ContainsFunc(st.Protocols, func(p string) bool { return mcast.Protocols[p].Group == g })
}

// bucket is a token bucket.
type bucket struct {
	tokens float64
	at     time.Time
}

func (b *bucket) take(now time.Time, rate, burst float64) bool {
	if b.at.IsZero() {
		b.tokens = burst
	} else {
		b.tokens = min(burst, b.tokens+now.Sub(b.at).Seconds()*rate)
	}
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// mcastFlow is a LAN client's search, which the stacks it went to answer.
type mcastFlow struct {
	Client  netip.AddrPort
	Port    uint16 // the group's port, which answers come from
	At      time.Time
	Replies map[string]int // by stack, the replies sent; a stack it went to has an entry
}

// mcastLAN is the LAN the tunnel uses.
type mcastLAN struct {
	Addr    netip.Addr
	Ifindex int
}

// mcastTunnel is the host's half. Its decisions (query, admit) take the
// time and touch no socket, for tests; run wires them to sockets.
type mcastTunnel struct {
	log *slog.Logger
	// findLAN is the host's address and interface in the first of lan it
	// has one in.
	findLAN func(lan []netip.Prefix) (mcastLAN, bool)

	mu       sync.Mutex
	lanNets  []netip.Prefix
	lan      mcastLAN // zero until found
	stacks   map[string]*McastStack
	buckets  map[string]*bucket
	lanQuota bucket
	flows    map[uint32]*mcastFlow
	next     uint32

	// Sockets, opened by sync while a stack has protocols.
	tun    *net.UDPConn
	ports  map[uint16]*net.UDPConn // LAN listeners by group port
	joined map[netip.AddrPort]int  // group → the ifindex it is joined on
	// stopResync stops the resync loop, which runs while a stack has
	// protocols.
	stopResync chan struct{}
}

// NewMcastTunnel returns the host's multicast discovery tunnel.
func NewMcastTunnel(log *slog.Logger) McastTunnel {
	return newMcastTunnel(log)
}

func newMcastTunnel(log *slog.Logger) *mcastTunnel {
	return &mcastTunnel{
		log: log, findLAN: findHostLAN,
		stacks: map[string]*McastStack{}, buckets: map[string]*bucket{}, flows: map[uint32]*mcastFlow{},
		ports: map[uint16]*net.UDPConn{}, joined: map[netip.AddrPort]int{},
	}
}

// Set tunnels st's protocols for the host's LAN subnets lan, replacing what
// it did before. A stack with none is dropped.
func (t *mcastTunnel) Set(st McastStack, lan []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lanNets = t.lanNets[:0]
	for _, c := range lan {
		if p, err := netip.ParsePrefix(c); err == nil && p.Addr().Is4() {
			t.lanNets = append(t.lanNets, p.Masked())
		}
	}
	if len(st.Protocols) == 0 {
		t.dropLocked(st.Name)
	} else {
		t.stacks[st.Name] = &st
	}
	t.syncLocked()
}

// Drop stops tunnelling for the stack.
func (t *mcastTunnel) Drop(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.dropLocked(name)
	t.syncLocked()
}

func (t *mcastTunnel) dropLocked(name string) {
	if st := t.stacks[name]; st != nil {
		if err := os.Remove(st.ConfigPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.log.Warn("multicast tunnel: removing the relay's config", "stack", name, "error", err)
		}
	}
	delete(t.stacks, name)
	delete(t.buckets, name)
}

// syncLocked finds the LAN, writes each stack's relay config, and opens,
// joins and closes sockets to match the stacks.
func (t *mcastTunnel) syncLocked() {
	lan, ok := mcastLAN{}, false
	if len(t.stacks) > 0 {
		lan, ok = t.findLAN(t.lanNets)
		if t.stopResync == nil {
			t.stopResync = make(chan struct{})
			go t.resync(t.stopResync)
		}
	} else if t.stopResync != nil {
		close(t.stopResync)
		t.stopResync = nil
	}
	t.lan = lan
	for _, st := range t.stacks {
		if !ok {
			continue
		}
		if err := writeRelayConfig(*st, lan.Addr, t.lanNets); err != nil {
			t.log.Error("multicast tunnel: writing the relay's config", "stack", st.Name, "error", err)
		}
	}
	want := map[netip.AddrPort]bool{}
	if ok {
		for _, st := range t.stacks {
			for _, p := range st.Protocols {
				want[mcast.Protocols[p].Group] = true
			}
		}
	}
	if len(want) == 0 {
		t.closeLocked()
		return
	}
	if t.tun == nil {
		c, err := listenMcast(mcast.TunnelPort, nil)
		if err != nil {
			t.log.Error("multicast tunnel: cannot listen", "port", mcast.TunnelPort, "error", err)
			return
		}
		t.tun = c
		go t.fromStacks(c)
	}
	for g, idx := range t.joined {
		if !want[g] || idx != lan.Ifindex {
			if c := t.ports[g.Port()]; c != nil {
				_ = membership(c, unix.IP_DROP_MEMBERSHIP, g.Addr(), idx)
			}
			delete(t.joined, g)
		}
	}
	for port, c := range t.ports {
		if !slices.ContainsFunc(mapKeys(want), func(g netip.AddrPort) bool { return g.Port() == port }) {
			_ = c.Close()
			delete(t.ports, port)
		}
	}
	for g := range want {
		c := t.ports[g.Port()]
		if c == nil {
			var err error
			if c, err = listenMcast(int(g.Port()), lanSender); err != nil {
				t.log.Error("multicast tunnel: cannot listen", "port", g.Port(), "error", err)
				continue
			}
			t.ports[g.Port()] = c
			go t.fromLAN(c, g.Port())
		}
		if err := setMcastIf(c, lan.Addr); err != nil {
			t.log.Error("multicast tunnel: choosing the LAN interface", "error", err)
		}
		if _, ok := t.joined[g]; ok {
			continue
		}
		if err := membership(c, unix.IP_ADD_MEMBERSHIP, g.Addr(), lan.Ifindex); err != nil {
			t.log.Error("multicast tunnel: joining", "group", g, "error", err)
			continue
		}
		t.joined[g] = lan.Ifindex
	}
}

func (t *mcastTunnel) closeLocked() {
	for _, c := range t.ports {
		_ = c.Close()
	}
	clear(t.ports)
	clear(t.joined)
	if t.tun != nil {
		_ = t.tun.Close()
		t.tun = nil
	}
}

// resync follows the host's LAN address, which DHCP may change or which
// may come up after the stacks, until stopped.
func (t *mcastTunnel) resync(stopped chan struct{}) {
	tick := time.NewTicker(mcastResync)
	defer tick.Stop()
	for {
		select {
		case <-stopped:
			return
		case <-tick.C:
			t.mu.Lock()
			if l, _ := t.findLAN(t.lanNets); l != t.lan {
				t.syncLocked()
			}
			// A stack's config may be missing or changed underneath.
			for _, st := range t.stacks {
				if t.lan.Addr.IsValid() {
					if err := writeRelayConfig(*st, t.lan.Addr, t.lanNets); err != nil {
						t.log.Error("multicast tunnel: writing the relay's config", "stack", st.Name, "error", err)
					}
				}
			}
			t.mu.Unlock()
		}
	}
}

// writeRelayConfig writes the stack's relay config when it differs from
// what is there.
func writeRelayConfig(st McastStack, lan netip.Addr, nets []netip.Prefix) error {
	b, err := json.Marshal(mcast.Config{Host: st.Host, Self: st.Addr, LAN: lan, LANNets: nets, Protocols: st.Protocols})
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(st.ConfigPath); err == nil && bytes.Equal(old, b) {
		return nil
	}
	if err := mkdirs(0o755, dirOf(st.ConfigPath)); err != nil {
		return err
	}
	// World-readable: inside the stack the directory belongs to nobody.
	return writeAtomic(st.ConfigPath, b, 0o644)
}

func dirOf(p string) string {
	if i := strings.LastIndexByte(p, '/'); i > 0 {
		return p[:i]
	}
	return "."
}

// query decides what a LAN packet to group, from src, becomes: a Query
// frame and the stacks to send it to. Nothing, when it is not a client's
// search the tunnel carries.
func (t *mcastTunnel) query(src, group netip.AddrPort, ifindex int, payload []byte, local func(netip.Addr) bool, now time.Time) ([]byte, []netip.Addr) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a := src.Addr()
	if t.lan.Ifindex == 0 || ifindex != t.lan.Ifindex || len(payload) > mcast.MaxPayload || local(a) ||
		!slices.ContainsFunc(t.lanNets, func(n netip.Prefix) bool { return n.Contains(a) }) {
		return nil, nil
	}
	var to []netip.Addr
	replies := map[string]int{}
	for _, st := range t.stacks {
		if st.granted(group) {
			to = append(to, st.Addr)
			replies[st.Name] = 0
		}
	}
	if len(to) == 0 || !t.lanQuota.take(now, mcastLANRate, mcastLANBurst) {
		return nil, nil
	}
	for id, f := range t.flows {
		if now.Sub(f.At) >= mcastFlowTTL {
			delete(t.flows, id)
		}
	}
	if len(t.flows) >= mcastMaxFlows {
		return nil, nil
	}
	t.next++
	t.flows[t.next] = &mcastFlow{Client: src, Port: group.Port(), At: now, Replies: replies}
	slices.SortFunc(to, func(x, y netip.Addr) int { return x.Compare(y) })
	return mcast.Frame{Type: mcast.Query, Flow: t.next, Addr: group, Payload: payload}.Marshal(), to
}

// admit decides what a frame from a stack's link becomes: a payload for
// the LAN, sent to dst from the group port's socket. ok false drops it,
// with why.
func (t *mcastTunnel) admit(src netip.Addr, iface string, b []byte, now time.Time) (dst netip.AddrPort, port uint16, payload []byte, why string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var st *McastStack
	for _, s := range t.stacks {
		if s.Addr == src && s.Iface == iface {
			st = s
		}
	}
	if st == nil {
		return dst, 0, nil, "not a stack with discovery protocols"
	}
	bk := t.buckets[st.Name]
	if bk == nil {
		bk = &bucket{}
		t.buckets[st.Name] = bk
	}
	if !bk.take(now, mcastRate, mcastBurst) {
		return dst, 0, nil, "over the rate"
	}
	f, err := mcast.Parse(b)
	if err != nil {
		return dst, 0, nil, err.Error()
	}
	switch f.Type {
	case mcast.Reply:
		fl := t.flows[f.Flow]
		if fl == nil || now.Sub(fl.At) >= mcastFlowTTL {
			return dst, 0, nil, "no live search"
		}
		n, sent := fl.Replies[st.Name]
		if !sent {
			return dst, 0, nil, "the search did not go to this stack"
		}
		if n >= mcastFlowReplies {
			return dst, 0, nil, "too many replies"
		}
		fl.Replies[st.Name] = n + 1
		return fl.Client, fl.Port, f.Payload, ""
	case mcast.Announce:
		if !st.granted(f.Addr) {
			return dst, 0, nil, "not a granted group"
		}
		return f.Addr, f.Addr.Port(), f.Payload, ""
	}
	return dst, 0, nil, "not a frame a stack sends"
}

// fromLAN reads one group port's LAN listener until it is closed.
func (t *mcastTunnel) fromLAN(c *net.UDPConn, port uint16) {
	buf := make([]byte, 65535)
	oob := make([]byte, unix.CmsgSpace(unix.SizeofInet4Pktinfo))
	for {
		n, oobn, _, src, err := c.ReadMsgUDPAddrPort(buf, oob)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				t.log.Error("multicast tunnel: reading the LAN", "port", port, "error", err)
			}
			return
		}
		dst, ifindex, ok := pktinfo(oob[:oobn])
		if !ok || !dst.IsMulticast() {
			continue
		}
		src = netip.AddrPortFrom(src.Addr().Unmap(), src.Port())
		frame, to := t.query(src, netip.AddrPortFrom(dst, port), ifindex, buf[:n], isLocalAddr, time.Now())
		t.mu.Lock()
		tun := t.tun
		t.mu.Unlock()
		for _, a := range to {
			if tun == nil {
				break
			}
			if _, err := tun.WriteToUDPAddrPort(frame, netip.AddrPortFrom(a, mcast.TunnelPort)); err != nil {
				t.log.Debug("multicast tunnel: to a stack", "stack", a, "error", err)
			}
		}
	}
}

// fromStacks reads the tunnel's socket until it is closed.
func (t *mcastTunnel) fromStacks(c *net.UDPConn) {
	buf := make([]byte, 65535)
	oob := make([]byte, unix.CmsgSpace(unix.SizeofInet4Pktinfo))
	for {
		n, oobn, _, src, err := c.ReadMsgUDPAddrPort(buf, oob)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				t.log.Error("multicast tunnel: reading frames", "error", err)
			}
			return
		}
		_, ifindex, ok := pktinfo(oob[:oobn])
		if !ok {
			continue
		}
		ifc, err := net.InterfaceByIndex(ifindex)
		if err != nil {
			continue
		}
		dst, port, payload, why := t.admit(src.Addr().Unmap(), ifc.Name, buf[:n], time.Now())
		if why != "" {
			t.log.Debug("multicast tunnel: frame dropped", "from", src, "why", why)
			continue
		}
		t.mu.Lock()
		out := t.ports[port]
		t.mu.Unlock()
		if out == nil {
			continue
		}
		if _, err := out.WriteToUDPAddrPort(payload, dst); err != nil {
			t.log.Debug("multicast tunnel: to the LAN", "to", dst, "error", err)
		}
	}
}

// listenMcast listens on 0.0.0.0:port with each packet's destination and
// interface; more sets options on the socket.
func listenMcast(port int, more func(fd int) error) (*net.UDPConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			for _, o := range [][2]int{{unix.SOL_SOCKET, unix.SO_REUSEADDR}, {unix.IPPROTO_IP, unix.IP_PKTINFO}} {
				if serr = unix.SetsockoptInt(int(fd), o[0], o[1], 1); serr != nil {
					return
				}
			}
			if more != nil {
				serr = more(int(fd))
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

// lanSender sets what the host's own multicast to the LAN needs: a few
// hops, and none of it looped back to the host.
func lanSender(fd int) error {
	if err := unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_MULTICAST_TTL, mcastTTL); err != nil {
		return err
	}
	return unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_MULTICAST_LOOP, 0)
}

func setMcastIf(c *net.UDPConn, a netip.Addr) error {
	return sockopt(c, func(fd int) error {
		return unix.SetsockoptInet4Addr(fd, unix.IPPROTO_IP, unix.IP_MULTICAST_IF, a.As4())
	})
}

func membership(c *net.UDPConn, opt int, group netip.Addr, ifindex int) error {
	return sockopt(c, func(fd int) error {
		return unix.SetsockoptIPMreqn(fd, unix.IPPROTO_IP, opt, &unix.IPMreqn{Multiaddr: group.As4(), Ifindex: int32(ifindex)})
	})
}

func sockopt(c *net.UDPConn, f func(fd int) error) error {
	rc, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	if err := rc.Control(func(fd uintptr) { serr = f(int(fd)) }); err != nil {
		return err
	}
	return serr
}

// findHostLAN is the host's address and interface in the first of lan it
// has one in, leaving out the stacks' links.
func findHostLAN(lan []netip.Prefix) (mcastLAN, bool) {
	ifcs, err := net.Interfaces()
	if err != nil {
		return mcastLAN{}, false
	}
	for _, n := range lan {
		for _, ifc := range ifcs {
			if strings.HasPrefix(ifc.Name, "ve-") || ifc.Flags&net.FlagUp == 0 {
				continue
			}
			addrs, err := ifc.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipn, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				if ip, ok := netip.AddrFromSlice(ipn.IP.To4()); ok && n.Contains(ip) {
					return mcastLAN{Addr: ip, Ifindex: ifc.Index}, true
				}
			}
		}
	}
	return mcastLAN{}, false
}

func mapKeys[K comparable, V any](m map[K]V) []K {
	out := make([]K, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

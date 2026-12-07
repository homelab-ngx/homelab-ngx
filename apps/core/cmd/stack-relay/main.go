// Command homelab-stack-relay is the stack's half of its discovery
// protocols (package mcast). The host binds it into a stack whose manifest
// grants a protocol, and the stack's base module runs it as the
// homelab-stack-relay unit.
//
// It re-emits a LAN client's search, which the host sends as a Query frame,
// on the stack's own link without letting it leave (TTL 0), so the stack's
// services answer as they would on a LAN. It sends their answers back as
// Reply frames and their announcements on the protocols' groups as
// Announce frames, with the stack's own address replaced by the host's LAN
// address. The host checks each frame against the grant.
package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"homelab-ngx.com/core/internal/mcast"
)

const (
	// answerWindow is how long the services' answers to one search are
	// collected: SSDP's MX is at most 5 s, and clients wait about as long.
	answerWindow = 4 * time.Second
	maxAnswers   = 64
	pollConfig   = 5 * time.Second
	// lanLink is the dummy interface that holds the host's LAN address.
	lanLink = "homelab-lan"
	// lanTable is the nft table that moves the LAN's connections to the
	// stack's own address onto the host's LAN address.
	lanTable = "homelab_relay"
)

var log = slog.New(slog.NewTextHandler(os.Stderr, nil))

func main() {
	configPath := flag.String("config", "/run/homelab/net/"+mcast.ConfigFile, "the host's config for the relay")
	ipBin := flag.String("ip", "ip", "the ip command, for the dummy interface")
	nftBin := flag.String("nft", "", "the nft command, for the LAN's connections to the LAN address; none leaves them on the stack's own")
	link := flag.String("link", "host0", "the stack's link to the host")
	flag.Parse()
	r := &relay{ipBin: *ipBin, nftBin: *nftBin, link: *link}
	if err := r.run(*configPath); err != nil {
		log.Error("relay stopped", "error", err)
		os.Exit(1)
	}
}

type relay struct {
	ipBin, nftBin, link string

	mu    sync.Mutex
	cfg   mcast.Config // zero until read
	lanOK bool         // the dummy interface matches cfg
	tun   *net.UDPConn
}

func (r *relay) config() mcast.Config {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg
}

func (r *relay) run(configPath string) error {
	r.reload(configPath)
	notifyReady()
	tun, err := net.ListenUDP("udp4", &net.UDPAddr{Port: mcast.TunnelPort})
	if err != nil {
		return err
	}
	r.tun = tun
	go func() {
		for range time.Tick(pollConfig) {
			r.reload(configPath)
		}
	}()
	go func() {
		if err := r.announcements(); err != nil {
			log.Error("announcements are not passed on", "error", err)
		}
	}()
	buf := make([]byte, 65535)
	for {
		n, src, err := tun.ReadFromUDPAddrPort(buf)
		if err != nil {
			return err
		}
		cfg := r.config()
		if !cfg.Host.IsValid() || src.Addr().Unmap() != cfg.Host {
			continue
		}
		f, err := mcast.Parse(buf[:n])
		if err != nil || f.Type != mcast.Query || !granted(cfg, f.Addr) {
			continue
		}
		go r.query(cfg, f.Flow, f.Addr, bytes.Clone(f.Payload))
	}
}

// reload reads the config again and, when it changed or the last try
// failed, sets the dummy interface to match. A missing or bad config keeps
// the last one.
func (r *relay) reload(path string) {
	cfg, err := mcast.ReadConfig(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Warn("reading the config", "error", err)
		}
		return
	}
	r.mu.Lock()
	same := reflect.DeepEqual(cfg, r.cfg)
	if !same {
		r.cfg = cfg
		r.lanOK = false
	}
	ok := r.lanOK
	r.mu.Unlock()
	if !same {
		log.Info("config", "self", cfg.Self, "lan", cfg.LAN, "protocols", cfg.Protocols)
	}
	if ok {
		return
	}
	if err := r.lanAddress(cfg); err != nil {
		log.Error("setting the LAN address", "error", err)
		return
	}
	r.mu.Lock()
	if reflect.DeepEqual(cfg, r.cfg) {
		r.lanOK = true
	}
	r.mu.Unlock()
}

// lanAddress gives the stack the host's LAN address on the dummy
// interface when a protocol needs it, and removes the interface otherwise.
func (r *relay) lanAddress(cfg mcast.Config) error {
	need := slices.ContainsFunc(cfg.Protocols, func(p string) bool { return mcast.Protocols[p].LANAddress })
	_, err := net.InterfaceByName(lanLink)
	exists := err == nil
	if !need {
		if err := r.nft(lanRules(cfg, r.link, false)); err != nil {
			return err
		}
		if exists {
			return r.ip("link", "del", lanLink)
		}
		return nil
	}
	if !exists {
		if err := r.ip("link", "add", lanLink, "type", "dummy"); err != nil {
			return err
		}
	}
	if err := r.ip("addr", "flush", "dev", lanLink); err != nil {
		return err
	}
	if err := r.ip("addr", "add", cfg.LAN.String()+"/32", "dev", lanLink); err != nil {
		return err
	}
	if err := r.ip("link", "set", lanLink, "up"); err != nil {
		return err
	}
	return r.nft(lanRules(cfg, r.link, true))
}

// lanRules is the nft script for lanTable. With on, a connection from the
// LAN to the stack's own address goes to the host's LAN address on the
// dummy interface instead: the host forwards the LAN's connections to the
// stack's own address, and a DLNA server builds its stream URLs from the
// address a request came in on, which must be one the LAN can reach.
// Without on, the table is removed.
func lanRules(cfg mcast.Config, link string, on bool) string {
	s := fmt.Sprintf("table ip %[1]s\ndelete table ip %[1]s\n", lanTable)
	if !on || len(cfg.LANNets) == 0 {
		return s
	}
	nets := make([]string, len(cfg.LANNets))
	for i, n := range cfg.LANNets {
		nets[i] = n.String()
	}
	return s + fmt.Sprintf(`table ip %s {
	chain lan_in {
		type nat hook prerouting priority dstnat - 10; policy accept;
		iifname %q ip saddr { %s } ip daddr %s dnat to %s
	}
}
`, lanTable, link, strings.Join(nets, ", "), cfg.Self, cfg.LAN)
}

func (r *relay) nft(script string) error {
	if r.nftBin == "" {
		return nil
	}
	cmd := exec.Command(r.nftBin, "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("nft: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func (r *relay) ip(args ...string) error {
	out, err := exec.Command(r.ipBin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ip %v: %w: %s", args, err, bytes.TrimSpace(out))
	}
	return nil
}

func granted(cfg mcast.Config, g netip.AddrPort) bool {
	return slices.ContainsFunc(cfg.Protocols, func(p string) bool { return mcast.Protocols[p].Group == g })
}

// query re-emits one search in the stack on a socket of its own, and sends
// each distinct answer back for the flow.
func (r *relay) query(cfg mcast.Config, flow uint32, group netip.AddrPort, payload []byte) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: cfg.Self.AsSlice()})
	if err != nil {
		log.Warn("a search socket", "error", err)
		return
	}
	defer c.Close()
	err = sockopt(c, func(fd int) error {
		// TTL 0: the search reaches the stack's own services through
		// multicast loopback and never leaves on the link.
		if err := unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_MULTICAST_TTL, 0); err != nil {
			return err
		}
		if err := unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_MULTICAST_LOOP, 1); err != nil {
			return err
		}
		return unix.SetsockoptInet4Addr(fd, unix.IPPROTO_IP, unix.IP_MULTICAST_IF, cfg.Self.As4())
	})
	if err != nil {
		log.Warn("a search socket", "error", err)
		return
	}
	if _, err := c.WriteToUDPAddrPort(payload, group); err != nil {
		log.Warn("re-emitting a search", "group", group, "error", err)
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(answerWindow))
	seen := map[[32]byte]bool{}
	buf := make([]byte, 65535)
	for len(seen) < maxAnswers {
		n, _, err := c.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		// A service may answer once per address it has.
		sum := sha256.Sum256(buf[:n])
		if seen[sum] {
			continue
		}
		seen[sum] = true
		r.send(mcast.Frame{Type: mcast.Reply, Flow: flow, Payload: mcast.Rewrite(buf[:n], cfg.Self, cfg.LAN)}, cfg)
	}
}

func (r *relay) send(f mcast.Frame, cfg mcast.Config) {
	if len(f.Payload) > mcast.MaxPayload {
		log.Warn("too long to pass on", "bytes", len(f.Payload))
		return
	}
	if _, err := r.tun.WriteToUDPAddrPort(f.Marshal(), netip.AddrPortFrom(cfg.Host, mcast.TunnelPort)); err != nil {
		log.Warn("sending to the host", "error", err)
	}
}

// announcements reads what the stack sends out on its link with a packet
// socket and passes on its announcements to granted groups. A socket that
// joins the group does not see the stack's own multicast; a packet socket
// for every protocol (ETH_P_ALL) gets a copy of each outgoing frame.
func (r *relay) announcements() error {
	ifc, err := net.InterfaceByName(r.link)
	if err != nil {
		return err
	}
	all := htons(unix.ETH_P_ALL)
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, int(all))
	if err != nil {
		return fmt.Errorf("a packet socket: %w", err)
	}
	defer unix.Close(fd)
	// Only the outgoing UDP to an announcing protocol's port comes up to
	// the relay, not each packet of the stack's other traffic.
	prog := announceFilter()
	if err := unix.SetsockoptSockFprog(fd, unix.SOL_SOCKET, unix.SO_ATTACH_FILTER, &unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}); err != nil {
		return fmt.Errorf("filtering the packet socket: %w", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: all, Ifindex: ifc.Index}); err != nil {
		return fmt.Errorf("binding the packet socket to %s: %w", r.link, err)
	}
	buf := make([]byte, 65535)
	for {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return err
		}
		ll, ok := from.(*unix.SockaddrLinklayer)
		if !ok || ll.Pkttype != unix.PACKET_OUTGOING || ll.Protocol != htons(unix.ETH_P_IP) {
			continue
		}
		cfg := r.config()
		dst, payload, ok := outgoingUDP(buf[:n], cfg.Self)
		if !ok || !granted(cfg, dst) {
			continue
		}
		if !announces(cfg, dst, payload) {
			continue
		}
		r.send(mcast.Frame{Type: mcast.Announce, Addr: dst, Payload: mcast.Rewrite(payload, cfg.Self, cfg.LAN)}, cfg)
	}
}

// announceFilter is a classic BPF program for the packet socket, which
// sees IPv4 headers (SOCK_DGRAM): it keeps outgoing, unfragmented UDP to
// the port of a protocol that announces.
func announceFilter() []unix.SockFilter {
	var ports []uint32
	for _, n := range mcast.ProtocolNames() {
		if p := mcast.Protocols[n]; p.Announces != nil && !slices.Contains(ports, uint32(p.Group.Port())) {
			ports = append(ports, uint32(p.Group.Port()))
		}
	}
	const (
		ldW   = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		ldB   = unix.BPF_LD | unix.BPF_B | unix.BPF_ABS
		ldH   = unix.BPF_LD | unix.BPF_H | unix.BPF_ABS
		ldHX  = unix.BPF_LD | unix.BPF_H | unix.BPF_IND
		ldxIP = unix.BPF_LDX | unix.BPF_B | unix.BPF_MSH
		jeq   = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		jset  = unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K
		ret   = unix.BPF_RET | unix.BPF_K
		// The packet type, an ancillary field (SKF_AD_OFF + SKF_AD_PKTTYPE).
		pktType = 0xfffff000 + 4
	)
	n := uint8(len(ports))
	// Jumps are relative to the next instruction: drop is the second to
	// last, keep the last.
	prog := []unix.SockFilter{
		{Code: ldW, K: pktType},
		{Code: jeq, Jt: 0, Jf: 6 + n, K: unix.PACKET_OUTGOING},
		{Code: ldB, K: 9}, // the protocol
		{Code: jeq, Jt: 0, Jf: 4 + n, K: unix.IPPROTO_UDP},
		{Code: ldH, K: 6}, // flags and fragment offset
		{Code: jset, Jt: 2 + n, Jf: 0, K: 0x3fff},
		{Code: ldxIP, K: 0}, // X = the IP header's length
		{Code: ldHX, K: 2},  // the destination port
	}
	for i, p := range ports {
		prog = append(prog, unix.SockFilter{Code: jeq, Jt: n - uint8(i), Jf: 0, K: p})
	}
	return append(prog, unix.SockFilter{Code: ret, K: 0}, unix.SockFilter{Code: ret, K: 0xffff})
}

// announces reports whether payload, to group dst, is an announcement of a
// granted protocol on that group.
func announces(cfg mcast.Config, dst netip.AddrPort, payload []byte) bool {
	for _, p := range cfg.Protocols {
		pr := mcast.Protocols[p]
		if pr.Group == dst && pr.Announces != nil && pr.Announces(payload) {
			return true
		}
	}
	return false
}

// outgoingUDP is the destination and payload of an IPv4 UDP packet from
// self, unfragmented.
func outgoingUDP(b []byte, self netip.Addr) (netip.AddrPort, []byte, bool) {
	if len(b) < 20 || b[0]>>4 != 4 || b[9] != unix.IPPROTO_UDP {
		return netip.AddrPort{}, nil, false
	}
	ihl := int(b[0]&0x0f) * 4
	if ihl < 20 || len(b) < ihl+8 {
		return netip.AddrPort{}, nil, false
	}
	// More fragments, or an offset: not a whole datagram.
	if b[6]&0x20 != 0 || (uint16(b[6]&0x1f)<<8|uint16(b[7])) != 0 {
		return netip.AddrPort{}, nil, false
	}
	if netip.AddrFrom4([4]byte(b[12:16])) != self {
		return netip.AddrPort{}, nil, false
	}
	dst := netip.AddrPortFrom(netip.AddrFrom4([4]byte(b[16:20])), uint16(b[ihl+2])<<8|uint16(b[ihl+3]))
	end := min(len(b), ihl+int(uint16(b[ihl+4])<<8|uint16(b[ihl+5])))
	if end < ihl+8 {
		return netip.AddrPort{}, nil, false
	}
	return dst, b[ihl+8 : end], true
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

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

// notifyReady tells systemd the relay is ready (Type=notify).
func notifyReady() {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return
	}
	if path[0] == '@' {
		path = "\x00" + path[1:]
	}
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		log.Warn("notifying systemd", "error", err)
		return
	}
	defer c.Close()
	_, _ = c.Write([]byte("READY=1"))
}

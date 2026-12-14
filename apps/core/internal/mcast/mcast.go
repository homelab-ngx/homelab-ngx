// Package mcast is what the two halves of a stack's multicast discovery
// share: the host's tunnel in the daemon (stacks/mcast.go) and the relay in
// the stack (cmd/stack-relay).
//
// A stack sits behind a routed link, so LAN multicast never reaches it, and
// its services put their own address, which the LAN cannot reach, in what
// they announce. The host carries the multicast across in frames on the
// link and parses none of it. The relay in the stack re-emits a LAN
// client's search there, sends back the answers, catches the stack's own
// announcements, and puts the host's LAN address where the stack's own
// address was. The LAN then reaches the stack through its port grants.
package mcast

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
)

// Version is the frame format's version. A frame of another version is
// dropped at both ends. The relay in a running stack is the binary of the
// core it started under, so a new version reaches it at its restart.
const Version = 1

// Frame types.
const (
	// Query, host to stack: a LAN client's search on group Addr, to
	// re-emit in the stack.
	Query byte = 1
	// Reply, stack to host: an answer to the Query of the same Flow, for
	// the client that sent it.
	Reply byte = 2
	// Announce, stack to host: one of the stack's announcements, for
	// group Addr on the LAN.
	Announce byte = 3
)

const (
	// Header is a frame's length before its payload: version, type, flow,
	// IPv4 address and port.
	Header = 12
	// MaxPayload is the largest payload either end carries: a UDP payload
	// that fits a 1500-byte Ethernet frame unfragmented.
	MaxPayload = 1472
)

// TunnelPort is the UDP port of the tunnel at both ends of a stack's link.
const TunnelPort = 47900

// Frame is one message on the tunnel.
type Frame struct {
	Type    byte
	Flow    uint32
	Addr    netip.AddrPort
	Payload []byte
}

// Marshal is f on the wire. An invalid Addr is sent as 0.0.0.0:0.
func (f Frame) Marshal() []byte {
	b := make([]byte, Header+len(f.Payload))
	b[0], b[1] = Version, f.Type
	binary.BigEndian.PutUint32(b[2:], f.Flow)
	if f.Addr.Addr().Is4() {
		a := f.Addr.Addr().As4()
		copy(b[6:], a[:])
		binary.BigEndian.PutUint16(b[10:], f.Addr.Port())
	}
	copy(b[Header:], f.Payload)
	return b
}

// Parse reads a frame. Its payload shares b.
func Parse(b []byte) (Frame, error) {
	if len(b) < Header {
		return Frame{}, errors.New("short frame")
	}
	if b[0] != Version {
		return Frame{}, fmt.Errorf("frame version %d, want %d", b[0], Version)
	}
	if len(b)-Header > MaxPayload {
		return Frame{}, fmt.Errorf("payload of %d bytes, over %d", len(b)-Header, MaxPayload)
	}
	switch b[1] {
	case Query, Reply, Announce:
	default:
		return Frame{}, fmt.Errorf("frame type %d", b[1])
	}
	return Frame{
		Type:    b[1],
		Flow:    binary.BigEndian.Uint32(b[2:]),
		Addr:    netip.AddrPortFrom(netip.AddrFrom4([4]byte(b[6:10])), binary.BigEndian.Uint16(b[10:])),
		Payload: b[Header:],
	}, nil
}

// Protocol is a discovery protocol a stack may be granted.
type Protocol struct {
	// Name is the manifest's word for it.
	Name string
	// Title names it for the operator.
	Title string
	// Group is where its searches and announcements go.
	Group netip.AddrPort
	// Announces reports whether payload is one of the stack's own
	// announcements, to send to the LAN. Nil: the protocol has none the
	// relay passes on.
	Announces func(payload []byte) bool
	// LANAddress gives the stack the host's LAN address on an interface
	// of its own, so a service that builds absolute URLs from the address
	// a request came in on (a DLNA server's stream URLs) builds ones the
	// LAN can reach.
	LANAddress bool
}

// Protocols are the protocols a stack may be granted, by name.
var Protocols = map[string]Protocol{
	"ssdp": {
		Name: "ssdp", Title: "SSDP (DLNA, UPnP)",
		Group: netip.MustParseAddrPort("239.255.255.250:1900"),
		Announces: func(p []byte) bool {
			return bytes.HasPrefix(p, []byte("NOTIFY "))
		},
		LANAddress: true,
	},
	"wsd": {
		Name: "wsd", Title: "WS-Discovery (Windows network)",
		Group: netip.MustParseAddrPort("239.255.255.250:3702"),
		Announces: func(p []byte) bool {
			return bytes.Contains(p, []byte("/discovery/Hello<")) || bytes.Contains(p, []byte("/discovery/Bye<"))
		},
	},
	"gdm": {
		Name: "gdm", Title: "Plex GDM",
		Group: netip.MustParseAddrPort("239.0.0.250:32414"),
	},
}

// ProtocolNames are the protocols' names, sorted.
func ProtocolNames() []string {
	out := make([]string, 0, len(Protocols))
	for n := range Protocols {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// Rewrite is payload with every whole occurrence of the address self,
// written as dotted decimal, replaced by lan. An occurrence inside a longer
// number (self 10.99.1.2 in 110.99.1.25) is left alone. payload itself is
// not changed.
func Rewrite(payload []byte, self, lan netip.Addr) []byte {
	from, to := []byte(self.String()), []byte(lan.String())
	var out []byte
	rest, start := payload, 0
	for {
		i := bytes.Index(rest[start:], from)
		if i < 0 {
			break
		}
		i += start
		end := i + len(from)
		if (i > 0 && addrByte(rest[i-1])) || (end < len(rest) && addrByte(rest[end])) {
			start = i + 1
			continue
		}
		if out == nil {
			out = make([]byte, 0, len(payload)+8)
		}
		out = append(out, rest[:i]...)
		out = append(out, to...)
		rest, start = rest[end:], 0
	}
	if out == nil {
		return payload
	}
	return append(out, rest...)
}

// addrByte reports whether c may continue a dotted-decimal address.
func addrByte(c byte) bool { return c >= '0' && c <= '9' || c == '.' }

// Config is what the host tells the stack's relay, in the file ConfigFile
// in the stack's /run/homelab/net.
type Config struct {
	// Host is the host's address on the stack's link, where frames go.
	Host netip.Addr `json:"host"`
	// Self is the stack's own address on the link.
	Self netip.Addr `json:"self"`
	// LAN is the host's address on its LAN: what goes in place of Self.
	LAN netip.Addr `json:"lan"`
	// LANNets are the host's LAN subnets. With a protocol that needs
	// LANAddress, a connection from one of them to Self is moved to LAN,
	// so the service sees the address the client used.
	LANNets []netip.Prefix `json:"lanNets,omitempty"`
	// Protocols are the stack's granted protocols, by name.
	Protocols []string `json:"protocols"`
}

// ConfigFile is the relay's config's name in the stack's net directory.
const ConfigFile = "relay.json"

// ReadConfig reads and checks a relay config.
func ReadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if !c.Host.Is4() || !c.Self.Is4() || !c.LAN.Is4() {
		return Config{}, fmt.Errorf("%s: host, self and lan must be IPv4 addresses", path)
	}
	for _, n := range c.LANNets {
		if !n.Addr().Is4() {
			return Config{}, fmt.Errorf("%s: lanNets must be IPv4 subnets", path)
		}
	}
	for _, p := range c.Protocols {
		if _, ok := Protocols[p]; !ok {
			return Config{}, fmt.Errorf("%s: unknown protocol %q (known: %s)", path, p, strings.Join(ProtocolNames(), ", "))
		}
	}
	return c, nil
}

// Sockopt applies a socket option while the descriptor is valid.
func Sockopt(c *net.UDPConn, f func(fd int) error) error {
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

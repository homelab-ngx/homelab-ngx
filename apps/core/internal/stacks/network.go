package stacks

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/mcast"
	"homelab-ngx.com/core/internal/store"
)

// firewallEnforcer enforces a stack's nftables rules for egress, inbound ports,
// discovery relay/tunnel rules, IPv6 announce resets, and the stack API port.
var firewallEnforcer = grantEnforcer{
	name: "firewall",
	owns: map[StackGrantKind]bool{
		GrantRoute:      false,
		GrantStorage:    false,
		GrantGPU:        false,
		GrantEgress:     true,
		GrantPort:       true,
		GrantDiscovery:  true,
		GrantAnnounce:   true,
		GrantContainers: false,
		GrantAPI:        true,
	},
	canBeIdle: map[StackGrantKind]bool{
		GrantEgress: true,
		GrantPort:   true,
	},
	idle: func(e GrantEntry, m Manifest, vars []storedVar, nets Nets) (IdleGrant, bool) {
		switch g := e.(type) {
		case Egress:
			if g.To == EgressHost {
				return IdleGrant{}, false
			}
			if why, code, v, ok := idleRefs(m, vars, nets, []string{g.To}); ok {
				return IdleGrant{Grant: grantOf(g), Reason: why, ReasonCode: code, Variable: v}, true
			}
		case Port:
			if why, code, v, ok := idleRefs(m, vars, nets, g.From); ok {
				return IdleGrant{Grant: grantOf(g), Reason: why, ReasonCode: code, Variable: v}, true
			}
		}
		return IdleGrant{}, false
	},
	clash: func(_ string, mine []GrantEntry, other string, theirs []GrantEntry) error {
		otherPorts := grantsOf[Port](theirs)
		for _, p := range grantsOf[Port](mine) {
			for _, o := range otherPorts {
				if p.Port == o.Port && p.Proto == o.Proto {
					return httpx.Conflict("port_taken", "host port %d/%s is already forwarded to stack %q", p.Port, p.Proto, other)
				}
			}
		}
		return nil
	},
}

// Every stack gets one /24 out of 10.99.0.0/16: the host is .1 on the veth
// `ve-<stack>`, the stack is .2 on `host0`.
const subnetCount = 256

func subnetAt(i int) string { return fmt.Sprintf("10.99.%d.0/24", i) }

// allocSubnet returns the lowest subnet no stack has.
func allocSubnet(used []string) (string, error) {
	taken := map[string]bool{}
	for _, u := range used {
		taken[u] = true
	}
	for i := 0; i < subnetCount; i++ {
		if s := subnetAt(i); !taken[s] {
			return s, nil
		}
	}
	return "", errors.New("every stack subnet is in use")
}

// addrs returns the host's and the stack's address in subnet.
func addrs(subnet string) (host, stack netip.Addr, err error) {
	p, err := netip.ParsePrefix(subnet)
	if err != nil || !p.Addr().Is4() || p.Bits() != 24 {
		return netip.Addr{}, netip.Addr{}, fmt.Errorf("stored subnet %q is not an IPv4 /24", subnet)
	}
	host = p.Masked().Addr().Next()
	return host, host.Next(), nil
}

// stackAddr is the stack's address, or "" before a subnet is allocated.
func stackAddr(subnet string) string {
	if _, a, err := addrs(subnet); err == nil {
		return a.String()
	}
	return ""
}

// gatewayAddr is the host's address in the stack's subnet, or "" before a
// subnet is allocated.
func gatewayAddr(subnet string) string {
	if h, _, err := addrs(subnet); err == nil {
		return h.String()
	}
	return ""
}

// ifaceNameLen is how much of a stack's name its host interface keeps: the
// kernel allows an interface name 15 bytes, and `ve-` takes 3.
const ifaceNameLen = 12

// HostIface is the host side of the stack's veth: `ve-` and the first 12
// characters of its name. nspawn names the link and cuts a long name the
// same way only under an old naming scheme (namingScheme in nspawnArgs).
// Two installed stacks may not share it (Add).
func HostIface(name string) string { return "ve-" + name[:min(len(name), ifaceNameLen)] }

// A stack has no say over its address: this file is bound into the stack
// where its systemd-networkd reads it ahead of the built-in host0 default.
// The resolvers are public ones because the stack cannot reach the LAN's.
func networkFile(subnet string) (string, error) {
	host, stack, err := addrs(subnet)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`[Match]
Name=host0

[Network]
Address=%s/24
Gateway=%s
DNS=1.1.1.1
DNS=9.9.9.9
LinkLocalAddressing=no
IPv6AcceptRA=no
`, stack, host), nil
}

// blockedNets are where a stack may not go without an egress grant: private
// ranges (the LAN, the VPN peers, the other stacks), the Tailscale range and
// link-local.
var blockedNets = []string{"10.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"}

func nftTable(name string) string { return "homelab_stack_" + strings.ReplaceAll(name, "-", "_") }

// linkPeer is another stack this one is linked to (Out) or linked from (In).
type linkPeer struct {
	Name string
	Addr netip.Addr
}

// linkRules are the stack-to-stack links loaded into one stack's nft table.
type linkRules struct {
	Out []linkPeer
	In  []linkPeer
}

// discoveryRules are a stack's discovery ports and protocols, and the LAN
// subnets whose broadcasts and multicast on them are relayed (discovery.go,
// mcast.go). Without the LAN there are no discovery rules.
type discoveryRules struct {
	Ports     []int
	Protocols []string
	LAN       []string
	// Reset6 are the TCP ports the stack announces by mDNS, which the
	// host answers over IPv6 with a reset (announce.go).
	Reset6 []int
}

func (d discoveryRules) on() bool    { return len(d.Ports) > 0 && len(d.LAN) > 0 }
func (d discoveryRules) mcast() bool { return len(d.Protocols) > 0 && len(d.LAN) > 0 }

// groups are the protocols' groups as an nft set of address . port.
func (d discoveryRules) groups() string {
	var g []string
	for _, p := range d.Protocols {
		pr := mcast.Protocols[p]
		e := fmt.Sprintf("%s . %d", pr.Group.Addr(), pr.Group.Port())
		if !slices.Contains(g, e) {
			g = append(g, e)
		}
	}
	return "{ " + strings.Join(g, ", ") + " }"
}

// nftRuleset is the whole of a stack's firewall as one nft script, replacing
// any earlier version in a single transaction. A stack reaches the internet
// and Caddy on the host's port 443; everything else on the host, the private
// ranges and IPv6 are refused unless an egress grant or a stack link opens
// them. Nothing but the host opens a connection into the stack, except the
// clients a port grant names (whose connections to that port on any of the
// host's own addresses are forwarded to the stack with their source kept) and
// stacks linked to this one.
//
// With api set (an approved `api` grant), the stack may also reach the
// stack listener on APIPort, where its token decides the rest.
//
// With discovery ports, the daemon's relay gets the stack's broadcasts on
// them and the LAN's packets to the host on them (marked RelayMark, which
// the host's table lets in). A relayed LAN broadcast the relay writes to
// the host's own address with RelayMark is forwarded to the stack, so the
// stack's reply is that flow's answer; what the relay writes straight to
// the stack is not tracked, so the stack cannot answer it beyond its grants.
//
// With discovery protocols, the LAN's multicast to their groups is marked
// for the daemon's tunnel, and the stack may send frames to the tunnel's
// port on the host.
//
// The host's own firewall trusts `ve-*` interfaces, so these rules are the
// only filter between a stack and the host. They are loaded before the
// interface gets its address.
func nftRuleset(name, subnet string, egress []Egress, ports []Port, api bool, links linkRules, disc discoveryRules) (string, error) {
	p, err := netip.ParsePrefix(subnet)
	if err != nil {
		return "", fmt.Errorf("stored subnet %q: %w", subnet, err)
	}
	_, stack, err := addrs(subnet)
	if err != nil {
		return "", err
	}
	table, ifc := nftTable(name), HostIface(name)
	var toHost, toNet []string
	for _, e := range egress {
		var port string
		if e.PortEnd > e.Port {
			port = fmt.Sprintf("%s dport %d-%d accept", e.Proto, e.Port, e.PortEnd)
		} else {
			port = fmt.Sprintf("%s dport %d accept", e.Proto, e.Port)
		}
		if e.To == EgressHost {
			toHost = append(toHost, port)
			continue
		}
		c, err := netip.ParsePrefix(e.To)
		if err != nil {
			return "", fmt.Errorf("egress grant %q: %w", e.To, err)
		}
		fam := "ip"
		if c.Addr().Is6() {
			fam = "ip6"
		}
		// A granted range may hold one of the host's own addresses, which
		// arrives on the input hook rather than the forward hook.
		rule := fmt.Sprintf("%s daddr %s %s", fam, c, port)
		toHost = append(toHost, rule)
		toNet = append(toNet, rule)
	}

	var b strings.Builder
	line := func(depth int, format string, a ...any) {
		b.WriteString(strings.Repeat("\t", depth))
		fmt.Fprintf(&b, format, a...)
		b.WriteByte('\n')
	}
	// Declaring the table first makes the delete succeed on the first load.
	line(0, "table inet %s", table)
	line(0, "delete table inet %s", table)
	line(0, "table inet %s {", table)
	line(1, "chain input {")
	line(2, "type filter hook input priority filter - 10; policy accept;")
	line(2, "iifname != %q return", ifc)
	line(2, "ct state established,related accept")
	line(2, "tcp dport 443 accept")
	if api {
		line(2, "tcp dport %d accept", APIPort)
	}
	if disc.on() {
		line(2, "fib daddr type broadcast udp dport %s accept", nftSet(disc.Ports))
	}
	if disc.mcast() {
		line(2, "ip saddr %s fib daddr type local udp dport %d accept", stack, mcast.TunnelPort)
	}
	for _, r := range toHost {
		line(2, "%s", r)
	}
	line(2, "reject with icmpx admin-prohibited")
	line(1, "}")
	line(1, "chain forward {")
	line(2, "type filter hook forward priority filter - 10; policy accept;")
	line(2, "oifname %q ct state established,related accept", ifc)
	for _, f := range ports {
		line(2, "oifname %q ip saddr { %s } ip daddr %s %s dport %d ct status dnat accept",
			ifc, strings.Join(f.From, ", "), stack, f.Proto, f.To)
	}
	for _, peer := range links.In {
		line(2, "iifname %q ip saddr %s oifname %q accept", HostIface(peer.Name), peer.Addr, ifc)
	}
	line(2, "oifname %q drop", ifc)
	line(2, "iifname != %q return", ifc)
	line(2, "ct state established,related accept")
	for _, r := range toNet {
		line(2, "%s", r)
	}
	for _, peer := range links.Out {
		line(2, "ip daddr %s accept", peer.Addr)
	}
	line(2, "ip daddr { %s } reject with icmpx admin-prohibited", strings.Join(blockedNets, ", "))
	line(2, "meta nfproto ipv6 reject with icmpx admin-prohibited")
	line(2, "accept")
	line(1, "}")
	if len(ports) > 0 {
		line(1, "chain prerouting {")
		line(2, "type nat hook prerouting priority dstnat; policy accept;")
		// Never DNAT host-local loopback traffic (including systemd-resolved on 127.0.0.53/54).
		line(2, `iifname "lo" return`)
		line(2, "ip daddr 127.0.0.0/8 return")
		for _, f := range ports {
			line(2, "ip saddr { %s } fib daddr type local %s dport %d dnat ip to %s:%d",
				strings.Join(f.From, ", "), f.Proto, f.Port, stack, f.To)
		}
		line(1, "}")
	}
	if disc.on() || disc.mcast() {
		line(1, "chain discovery_in {")
		line(2, "type filter hook prerouting priority filter; policy accept;")
		if disc.on() {
			line(2, "iifname != \"ve-*\" ip saddr { %s } fib daddr type { local, broadcast } udp dport %s meta mark set 0x%x",
				strings.Join(disc.LAN, ", "), nftSet(disc.Ports), RelayMark)
		}
		if disc.mcast() {
			line(2, "iifname != \"ve-*\" ip saddr { %s } ip daddr . udp dport %s meta mark set 0x%x",
				strings.Join(disc.LAN, ", "), disc.groups(), RelayMark)
		}
		line(1, "}")
	}
	if len(disc.LAN) > 0 && len(disc.Reset6) > 0 {
		line(1, "chain announce_v6 {")
		line(2, "type filter hook input priority filter - 10; policy accept;")
		line(2, "iifname != \"ve-*\" meta nfproto ipv6 tcp dport %s reject with tcp reset", nftSet(disc.Reset6))
		line(1, "}")
	}
	if disc.on() {
		line(1, "chain discovery_untracked {")
		line(2, "type filter hook output priority raw; policy accept;")
		line(2, "meta mark 0x%x ip daddr %s notrack", RelayMark, stack)
		line(1, "}")
		line(1, "chain discovery_out {")
		line(2, "type nat hook output priority dstnat; policy accept;")
		line(2, "meta mark 0x%x ip daddr != %s udp dport %s dnat ip to %s", RelayMark, stack, nftSet(disc.Ports), stack)
		line(1, "}")
	}
	line(1, "chain postrouting {")
	line(2, "type nat hook postrouting priority srcnat; policy accept;")
	// Keep the client stack's own source address when talking to a linked
	// stack, so the target does not mistake a linked stack for its gateway.
	for _, peer := range links.Out {
		line(2, "ip daddr %s return", peer.Addr)
	}
	line(2, "ip saddr %s oifname != %q masquerade", p.Masked(), ifc)
	line(1, "}")
	line(0, "}")
	return b.String(), nil
}

// nftSet is ports as an nft set, or the one port alone.
func nftSet(ports []int) string {
	if len(ports) == 1 {
		return strconv.Itoa(ports[0])
	}
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = strconv.Itoa(p)
	}
	return "{ " + strings.Join(s, ", ") + " }"
}

// applyRules loads the stack's firewall for ev. The stack listener is open
// only while both ev and the approved manifest grant an API scope.
func (s *Service) applyRules(ctx context.Context, r store.Stack, subnet string, ev enabledView) error {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	return s.applyRulesLocked(ctx, r, subnet, ev)
}

// applyRulesLocked is applyRules; the caller holds s.netMu, so the host's
// networks it reads are not older than the last rules loaded.
func (s *Service) applyRulesLocked(ctx context.Context, r store.Stack, subnet string, ev enabledView) error {
	name := r.Name
	eff := ev.effective
	effEntries := eff.GrantEntries()
	fwEntries := firewallEnforcer.selectFrom(effEntries)
	api := len(grantsOf[APIGrant](fwEntries)) > 0
	if api {
		approved, ok, err := s.approvedManifest(r)
		effApproved := viewEnabledRow(r, approved).effective
		api = err == nil && ok && len(grantsOf[APIGrant](firewallEnforcer.selectFrom(effApproved.GrantEntries()))) > 0
	}
	stored, err := s.loadStored(name)
	if err != nil {
		return err
	}
	nets := s.hostNets()
	egress, ports := concreteNet(eff, stored.Variables, nets)
	for _, e := range concreteAddedEgress(stored.Egress, nets) {
		if !slices.Contains(egress, e) {
			egress = append(egress, e)
		}
	}
	links, err := s.linkPeersLocked(ctx, name)
	if err != nil {
		return err
	}
	discEntries := discoveryEnforcer.selectFrom(effEntries)
	annEntries := announceEnforcer.selectFrom(effEntries)
	disc := discoveryRules{
		LAN:       nets.LAN,
		Ports:     discoveryPortsFrom(discEntries),
		Protocols: discoveryProtocolsFrom(discEntries),
		Reset6:    reset6From(annEntries),
	}
	rules, err := nftRuleset(name, subnet, egress, ports, api, links, disc)
	if err != nil {
		return err
	}
	if _, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "nft", Args: []string{"-f", "-"}, Stdin: strings.NewReader(rules),
	}); err != nil {
		return fmt.Errorf("loading the firewall rules: %w", err)
	}
	if s.relay != nil {
		_, addr, _ := addrs(subnet)
		pfx, _ := netip.ParsePrefix(subnet)
		s.relay.Set(RelayStack{Name: name, Iface: HostIface(name), Addr: addr, Net: pfx.Masked(), Ports: disc.Ports}, nets.LAN)
	}
	if s.tunnel != nil {
		if slices.ContainsFunc(disc.Protocols, func(p string) bool { return mcast.Protocols[p].LANAddress }) {
			// The relay's dummy interface (stack-base.nix) needs the module,
			// and a stack cannot load one from its user namespace.
			if _, err := s.r.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: "modprobe", Args: []string{"dummy"}}); err != nil {
				s.log.Warn("loading the dummy interface module", "stack", name, "error", err)
			}
		}
		host, addr, _ := addrs(subnet)
		var cfgPath string
		if loc := s.resolveState(ctx, name); loc.Path != "" {
			cfgPath = filepath.Join(netDirAt(loc.Path), mcast.ConfigFile)
		}
		s.tunnel.Set(McastStack{
			Name: name, Iface: HostIface(name), Host: host, Addr: addr, Protocols: disc.Protocols,
			ConfigPath: cfgPath,
		}, nets.LAN)
	}
	if s.announcer != nil {
		var services []AnnounceService
		if len(nets.LAN) > 0 {
			services = announceServices(name, eff, stored.Variables)
		}
		s.announcer.Set(name, HostIface(name), services)
	}
	return nil
}

// concreteNet is m's egress and port grants with every address variable
// ($NAME) replaced by the addresses stored for it, and "lan" and the words
// in those addresses by the host's networks they stand for. A grant whose
// variable has no valid value opens nothing, and a port grant left with no
// clients is dropped.
func concreteNet(m Manifest, vars []storedVar, nets Nets) ([]Egress, []Port) {
	fwEntries := firewallEnforcer.selectFrom(m.GrantEntries())
	egress := []Egress{}
	for _, e := range grantsOf[Egress](fwEntries) {
		if e.To == EgressHost {
			egress = append(egress, e)
			continue
		}
		for _, a := range netRef(m, vars, nets, e.To) {
			c := Egress{To: a, Port: e.Port, Proto: e.Proto}
			if !slices.Contains(egress, c) {
				egress = append(egress, c)
			}
		}
	}
	ports := []Port{}
	for _, p := range grantsOf[Port](fwEntries) {
		var from []string
		for _, c := range p.From {
			for _, a := range netRef(m, vars, nets, c) {
				if !slices.Contains(from, a) {
					from = append(from, a)
				}
			}
		}
		if len(from) > 0 {
			p.From = from
			ports = append(ports, p)
		}
	}
	return egress, ports
}

// netRef is the CIDRs a grant's address stands for on this host: "lan",
// an address variable's value, or a CIDR as written.
func netRef(m Manifest, vars []storedVar, nets Nets, ref string) []string {
	if ref == FromLAN {
		return slices.Clone(nets.LAN)
	}
	n, ok := varRef(ref)
	if !ok {
		return []string{ref}
	}
	d, ok := m.Variable(n)
	if !ok || d.Kind != VarAddress {
		return nil
	}
	value, src := resolve(d, vars, "")
	if src == SourceUnset {
		return nil
	}
	return nets.Resolve(value)
}

type idleCause struct {
	reason   string
	code     StackIdleReasonCode
	variable string
}

// whyNothingCauses says why ref, a grant's address that stands for no network
// on this host, opens nothing: the setting or the value it waits for, with
// its machine-readable reason code.
func whyNothingCauses(m Manifest, vars []storedVar, nets Nets, ref string) []idleCause {
	if ref == FromLAN {
		return []idleCause{{reason: nets.why(WordLAN), code: IdleReasonNoLAN}}
	}
	n, ok := varRef(ref)
	if !ok {
		return nil
	}
	d, ok := m.Variable(n)
	if !ok || d.Kind != VarAddress {
		return []idleCause{{reason: n + " is not an address variable", code: IdleReasonVariableInvalid, variable: n}}
	}
	value, src := resolve(d, vars, "")
	if src == SourceUnset {
		return []idleCause{{reason: n + " has no value", code: IdleReasonVariableUnset, variable: n}}
	}
	entries, _, err := ParseAddresses(value)
	if err != nil {
		return []idleCause{{reason: n + " has no valid value", code: IdleReasonVariableInvalid, variable: n}}
	}
	var out []idleCause
	for _, e := range entries {
		if cidrs, word := nets.Word(e); word && len(cidrs) == 0 {
			out = append(out, idleCause{
				reason:   fmt.Sprintf("%s is %s, and %s", n, e, nets.why(e)),
				code:     nets.whyCode(e),
				variable: n,
			})
		}
	}
	return out
}

// whyNothing says why ref, a grant's address that stands for no network
// on this host, opens nothing: the setting or the value it waits for.
func whyNothing(m Manifest, vars []storedVar, nets Nets, ref string) []string {
	causes := whyNothingCauses(m, vars, nets, ref)
	if len(causes) == 0 {
		return nil
	}
	out := make([]string, len(causes))
	for i, c := range causes {
		out[i] = c.reason
	}
	return out
}

func idleCodeRank(c StackIdleReasonCode) int {
	switch c {
	case IdleReasonNoLAN:
		return 1
	case IdleReasonVPNOff:
		return 2
	case IdleReasonNoTailnet:
		return 3
	case IdleReasonVariableUnset:
		return 4
	case IdleReasonVariableInvalid:
		return 5
	default:
		return 6
	}
}

// IdleGrant is a grant that opens nothing on this host now, and why.
type IdleGrant struct {
	Grant
	Reason     string
	ReasonCode StackIdleReasonCode
	Variable   string
}

// refreshNet loads a running stack's firewall again, and delivers its
// variables again, under what the host's networks and its address
// variables stand for now. The firewall takes effect at once; a service
// that reads an address variable sees the new value at the stack's next
// restart, which the stack reports as needed. A stack that is not running
// is left alone: its start does the same.
func (s *Service) refreshNet(ctx context.Context, name string) error {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	return s.refreshNetLocked(ctx, name, true)
}

func (s *Service) refreshNetLocked(ctx context.Context, name string, render bool) error {
	if !s.isRunning(ctx, name) {
		return nil
	}
	r, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	if r.Subnet == "" {
		return nil
	}
	m, err := s.runningManifest(ctx, r)
	if err != nil {
		return err
	}
	if render {
		if err := s.renderVars(ctx, name, m); err != nil {
			return fmt.Errorf("delivering the stack's variables: %w", err)
		}
	}
	return s.applyRulesLocked(ctx, r, r.Subnet, viewEnabledRow(r, m))
}

// refreshNets is refreshNet for every stack, after the host's networks
// changed.
func (s *Service) refreshNets(ctx context.Context) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Error("host networks changed; stacks not refreshed", "error", err)
		return
	}
	for _, r := range rows {
		if err := s.refreshNet(ctx, r.Name); err != nil {
			s.log.Error("host networks changed; stack firewall not refreshed", "stack", r.Name, "error", err)
		}
	}
}

// The daemon alone configures the host end of a stack's veth. systemd-networkd
// would otherwise take it too: the stock 80-container-ve.network matches every
// ve-* link and gives it an address of networkd's own, and each time networkd
// configures such a link again it drops the address the daemon put there,
// which cuts the stack off from the host and from Caddy. That happens on
// `networkctl reconfigure`, on a networkd restart, and on the first reload
// after /etc changes in a boot, which the first host settings change after a
// boot causes. This file, ahead of the stock one, leaves ve-* links
// unmanaged. It lives in /run, so every daemon start writes it again before
// any stack starts; a host that updates with stacks running takes it at the
// daemon's start, and connect puts their addresses back.
const (
	unmanagedFile  = "10-homelab-stacks.network"
	unmanagedLinks = "[Match]\nKind=veth\nName=ve-*\n\n[Link]\nUnmanaged=yes\n"
)

// ownLinks makes networkd leave the stacks' veths alone, and reloads it when
// that file was missing or different.
func (s *Service) ownLinks(ctx context.Context) error {
	if s.host.NetworkDir == "" {
		return nil
	}
	p := filepath.Join(s.host.NetworkDir, unmanagedFile)
	if b, err := os.ReadFile(p); err == nil && string(b) == unmanagedLinks {
		return nil
	}
	if err := writeFile(p, unmanagedLinks, 0o644); err != nil {
		return fmt.Errorf("leaving the stacks' links to the daemon: %w", err)
	}
	if _, err := s.r.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: "networkctl", Args: []string{"reload"}}); err != nil {
		return fmt.Errorf("leaving the stacks' links to the daemon: %w", err)
	}
	return nil
}

// forward turns IPv4 forwarding on, which a stack needs to reach the
// internet through the host's masquerade. networkd used to do it for a link
// it managed (IPMasquerade= in the stock file); IPv6 is left as it is, as a
// stack has none.
func (s *Service) forward() error {
	if s.host.ProcSys == "" {
		return nil
	}
	p := filepath.Join(s.host.ProcSys, "net/ipv4/ip_forward")
	if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) == "1" {
		return nil
	}
	if err := os.WriteFile(p, []byte("1"), 0o644); err != nil {
		return fmt.Errorf("turning on IPv4 forwarding: %w", err)
	}
	return nil
}

// linkUp gives the host side of the stack's veth its address, and turns on
// forwarding for the stack's traffic. nspawn creates the interface; nothing
// else on the host configures it (ownLinks). expect lists exit codes that
// are an expected answer, such as `ip` finding no interface yet.
func (s *Service) linkUp(ctx context.Context, name, subnet string, expect ...int) error {
	host, _, err := addrs(subnet)
	if err != nil {
		return err
	}
	ifc := HostIface(name)
	for _, args := range [][]string{
		{"address", "replace", host.String() + "/24", "dev", ifc},
		{"link", "set", ifc, "up"},
	} {
		if _, err := s.r.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: "ip", Args: args, ExpectExit: expect}); err != nil {
			return fmt.Errorf("configuring %s: %w", ifc, err)
		}
	}
	return s.forward()
}

// removeRules deletes the stack's firewall; `destroy` accepts a table that
// is not loaded.
func (s *Service) removeRules(ctx context.Context, name string) error {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	if s.relay != nil {
		s.relay.Drop(name)
	}
	if s.tunnel != nil {
		s.tunnel.Drop(name)
	}
	if s.announcer != nil {
		s.announcer.Drop(name)
	}
	if _, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "nft", Args: []string{"destroy", "table", "inet", nftTable(name)},
	}); err != nil {
		return fmt.Errorf("removing the firewall rules: %w", err)
	}
	return nil
}

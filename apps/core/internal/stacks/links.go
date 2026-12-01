package stacks

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// An added link lets one stack open connections to another installed stack on
// any port the target's own NixOS firewall opens, and resolves the target's
// installed name to its address via the daemon-written hosts file. Links are
// one-way, need no approval, and are stored in the client stack's
// variables.age alongside its variables and added folders.

// maxLinks bounds a stack's added links.
const maxLinks = 64

// SetLinks replaces the stack's added links. Self-links and unknown targets
// are refused. Changes rewrite the stack's hosts file and reload both
// stacks' nftables tables live without a restart.
func (s *Service) SetLinks(ctx context.Context, name string, in StackLinksSet) (Stack, error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	if len(in.Links) > maxLinks {
		return Stack{}, httpx.Unprocessable("too_many_links", "a stack takes at most %d added links", maxLinks)
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return Stack{}, err
	}
	installed := make(map[string]store.Stack, len(rows))
	for _, row := range rows {
		installed[row.Name] = row
	}
	now := s.now().UnixMilli()
	seen := map[string]bool{}
	out := make([]storedLink, 0, len(in.Links))
	for _, target := range in.Links {
		if target == name {
			return Stack{}, httpx.Unprocessable("self_link", "stack %q cannot link to itself", name)
		}
		if _, ok := installed[target]; !ok {
			return Stack{}, httpx.Unprocessable("unknown_target", "no stack named %q is installed", target)
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		out = append(out, storedLink{Target: target, UpdatedAt: now})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Target < out[j].Target })

	var oldTargets []string
	err = func() error {
		s.varsMu.Lock()
		defer s.varsMu.Unlock()
		old, err := s.loadLinks(name)
		if err != nil {
			return varsUnreadable(name, err)
		}
		for _, was := range old {
			oldTargets = append(oldTargets, was.Target)
		}
		for i, l := range out { // an unchanged link keeps its time
			for _, was := range old {
				if was.Target == l.Target {
					out[i].UpdatedAt = was.UpdatedAt
				}
			}
		}
		if err := s.saveLinks(name, out); err != nil {
			return fmt.Errorf("storing the added links: %w", err)
		}
		return nil
	}()
	if err != nil {
		return Stack{}, err
	}

	newTargets := make([]string, len(out))
	for i, l := range out {
		newTargets[i] = l.Target
	}
	if err := s.applyLinkChanges(ctx, r, oldTargets, newTargets); err != nil {
		return Stack{}, err
	}
	s.log.Info("stack links set", "stack", name, "links", newTargets)
	return s.Get(ctx, name)
}

// applyLinkChanges rewrites client's hosts file and reloads the nftables
// tables of client and every target added or removed, serialised with netMu.
func (s *Service) applyLinkChanges(ctx context.Context, client store.Stack, oldTargets, newTargets []string) error {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	if client.Subnet != "" {
		if err := s.writeHostsLocked(ctx, client.Name, client.Subnet); err != nil {
			return fmt.Errorf("writing the stack's hosts file: %w", err)
		}
	}
	if err := s.refreshNetLocked(ctx, client.Name, false); err != nil {
		return err
	}
	changed := map[string]bool{}
	for _, t := range oldTargets {
		if !slices.Contains(newTargets, t) {
			changed[t] = true
		}
	}
	for _, t := range newTargets {
		if !slices.Contains(oldTargets, t) {
			changed[t] = true
		}
	}
	targets := sortedKeys(changed)
	for _, t := range targets {
		if err := s.refreshNetLocked(ctx, t, false); err != nil {
			return err
		}
	}
	return nil
}

// hostsContent renders the stack's /run/homelab/net/hosts file: localhost,
// its own name, its host gateway as "host", and one line per linked stack
// that has an address.
func hostsContent(name, subnet string, out []linkPeer) (string, error) {
	host, _, err := addrs(subnet)
	if err != nil {
		return "", err
	}
	peers := slices.Clone(out)
	sort.Slice(peers, func(i, j int) bool { return peers[i].Name < peers[j].Name })
	var b strings.Builder
	b.WriteString("127.0.0.1 localhost\n")
	b.WriteString("::1 localhost\n")
	fmt.Fprintf(&b, "127.0.0.2 %s\n", name)
	fmt.Fprintf(&b, "%s host\n", host)
	for _, p := range peers {
		fmt.Fprintf(&b, "%s %s\n", p.Addr, p.Name)
	}
	return b.String(), nil
}

// writeHosts writes the stack's hosts file atomically inside <stateDir>/net.
func (s *Service) writeHosts(ctx context.Context, name, subnet string) error {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	return s.writeHostsLocked(ctx, name, subnet)
}

func (s *Service) writeHostsLocked(ctx context.Context, name, subnet string) error {
	links, err := s.linkPeersLocked(ctx, name)
	if err != nil {
		return err
	}
	content, err := hostsContent(name, subnet, links.Out)
	if err != nil {
		return err
	}
	// World-readable on purpose: inside the container the directory belongs to
	// nobody, and resolved and services need to read /run/homelab/net/hosts.
	if err := mkdirs(0o755, s.netDir(name)); err != nil {
		return err
	}
	return writeAtomic(s.hostsFile(name), []byte(content), 0o644)
}

// linkPeersLocked returns the outgoing and incoming link peers for name that
// currently have a subnet allocated. The caller holds s.netMu.
func (s *Service) linkPeersLocked(ctx context.Context, name string) (linkRules, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return linkRules{}, err
	}
	stackAddrs := make(map[string]netip.Addr, len(rows))
	for _, r := range rows {
		if _, a, err := addrs(r.Subnet); err == nil {
			stackAddrs[r.Name] = a
		}
	}
	var rules linkRules
	s.varsMu.Lock()
	defer s.varsMu.Unlock()
	if outLinks, err := s.loadLinks(name); err == nil {
		for _, l := range outLinks {
			if a, ok := stackAddrs[l.Target]; ok {
				rules.Out = append(rules.Out, linkPeer{Name: l.Target, Addr: a})
			}
		}
	}
	for _, r := range rows {
		if r.Name == name {
			continue
		}
		a, ok := stackAddrs[r.Name]
		if !ok {
			continue
		}
		peerLinks, err := s.loadLinks(r.Name)
		if err != nil {
			continue
		}
		for _, l := range peerLinks {
			if l.Target == name {
				rules.In = append(rules.In, linkPeer{Name: r.Name, Addr: a})
				break
			}
		}
	}
	sort.Slice(rules.Out, func(i, j int) bool { return rules.Out[i].Name < rules.Out[j].Name })
	sort.Slice(rules.In, func(i, j int) bool { return rules.In[i].Name < rules.In[j].Name })
	return rules, nil
}

// refreshLinkedPeers reloads the hosts files and firewalls of stacks linked
// to or from name, e.g. when name starts and may have just received a subnet.
func (s *Service) refreshLinkedPeers(ctx context.Context, name string) {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Warn("listing stacks to refresh linked peers", "stack", name, "error", err)
		return
	}
	byName := make(map[string]store.Stack, len(rows))
	for _, r := range rows {
		byName[r.Name] = r
	}
	links, err := s.linkPeersLocked(ctx, name)
	if err != nil {
		s.log.Warn("reading linked peers", "stack", name, "error", err)
		return
	}
	for _, client := range links.In {
		if r, ok := byName[client.Name]; ok && r.Subnet != "" {
			if err := s.writeHostsLocked(ctx, r.Name, r.Subnet); err != nil {
				s.log.Warn("rewriting linked stack's hosts file", "stack", r.Name, "target", name, "error", err)
			}
		}
		if err := s.refreshNetLocked(ctx, client.Name, false); err != nil {
			s.log.Warn("reloading linked stack's firewall", "stack", client.Name, "target", name, "error", err)
		}
	}
	for _, target := range links.Out {
		if err := s.refreshNetLocked(ctx, target.Name, false); err != nil {
			s.log.Warn("reloading target stack's firewall", "stack", target.Name, "client", name, "error", err)
		}
	}
}

// dropLinksTo removes every link targeting target from all other installed
// stacks, and reloads their hosts files and firewalls. Called after target is
// removed.
func (s *Service) dropLinksTo(ctx context.Context, target string) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Warn("listing stacks to drop links to removed stack", "target", target, "error", err)
		return
	}
	var affected []store.Stack
	for _, r := range rows {
		if r.Name == target {
			continue
		}
		changed := false
		s.varsMu.Lock()
		links, err := s.loadLinks(r.Name)
		if err == nil {
			kept := make([]storedLink, 0, len(links))
			for _, l := range links {
				if l.Target == target {
					changed = true
					continue
				}
				kept = append(kept, l)
			}
			if changed {
				if serr := s.saveLinks(r.Name, kept); serr != nil {
					s.log.Warn("dropping link to removed stack failed", "stack", r.Name, "target", target, "error", serr)
					changed = false
				}
			}
		}
		s.varsMu.Unlock()
		if changed {
			affected = append(affected, r)
		}
	}
	if len(affected) == 0 {
		return
	}
	s.netMu.Lock()
	defer s.netMu.Unlock()
	for _, r := range affected {
		if r.Subnet != "" {
			if err := s.writeHostsLocked(ctx, r.Name, r.Subnet); err != nil {
				s.log.Warn("rewriting hosts file after target removed", "stack", r.Name, "target", target, "error", err)
			}
		}
		if err := s.refreshNetLocked(ctx, r.Name, false); err != nil {
			s.log.Warn("reloading firewall after target removed", "stack", r.Name, "target", target, "error", err)
		}
		s.log.Info("dropped link to removed stack", "stack", r.Name, "target", target)
	}
}

// pruneMissingLinks drops any link in the given stacks whose target is not
// currently installed. Returns a map of client stack name -> dropped targets.
func (s *Service) pruneMissingLinks(ctx context.Context, names []string) map[string][]string {
	if len(names) == 0 {
		return nil
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Warn("listing stacks to check restored links", "error", err)
		return nil
	}
	installed := make(map[string]bool, len(rows))
	for _, r := range rows {
		installed[r.Name] = true
	}
	dropped := map[string][]string{}
	for _, name := range names {
		s.varsMu.Lock()
		links, err := s.loadLinks(name)
		if err == nil && len(links) > 0 {
			var kept []storedLink
			var removed []string
			for _, l := range links {
				if l.Target != name && installed[l.Target] {
					kept = append(kept, l)
				} else {
					removed = append(removed, l.Target)
				}
			}
			if len(removed) > 0 {
				if serr := s.saveLinks(name, kept); serr != nil {
					s.log.Warn("dropping missing links during restore failed", "stack", name, "error", serr)
				} else {
					sort.Strings(removed)
					dropped[name] = removed
					s.log.Info("dropped links to missing stacks during restore", "stack", name, "targets", removed)
				}
			}
		}
		s.varsMu.Unlock()
	}
	return dropped
}

// linksAndNetworkView builds the stack's added links view, added egress view
// and its resolved network view from the same concreteNet resolution the
// firewall uses.
func (s *Service) linksAndNetworkView(
	ctx context.Context,
	r store.Stack,
	m, approved Manifest,
	hasApproved bool,
	vars []storedVar,
	outLinks []storedLink,
	addedEgress []storedEgress,
	varsOK bool,
) ([]StackLink, []StackEgress, StackNetwork) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		rows = nil
	}
	type peerState struct {
		row     store.Stack
		addr    string
		running bool
		frozen  bool
	}
	peers := make(map[string]peerState, len(rows))
	for _, row := range rows {
		if row.Name == r.Name {
			continue
		}
		run := s.isRunning(ctx, row.Name)
		frz := run && s.frozen(ctx, row.Name)
		peers[row.Name] = peerState{
			row:     row,
			addr:    stackAddr(row.Subnet),
			running: run,
			frozen:  frz,
		}
	}

	linkIdle := func(p peerState) (bool, string) {
		if !p.running {
			return true, p.row.Name + " is stopped"
		}
		if p.frozen {
			return true, p.row.Name + " is frozen"
		}
		return false, ""
	}

	// Outgoing links view.
	outView := make([]StackLink, 0, len(outLinks))
	outMap := make(map[string]StackLink, len(outLinks))
	for _, l := range outLinks {
		p, ok := peers[l.Target]
		if !ok {
			continue
		}
		idle, reason := linkIdle(p)
		v := StackLink{
			Target:     l.Target,
			Address:    p.addr,
			Running:    p.running,
			Frozen:     p.frozen,
			Idle:       idle,
			IdleReason: reason,
			UpdatedAt:  time.UnixMilli(l.UpdatedAt),
		}
		outView = append(outView, v)
		outMap[l.Target] = v
	}

	// Incoming links (stacks linking to r.Name).
	reachableFrom := []StackLinkPeer{}
	inMap := map[string]peerState{}
	s.varsMu.Lock()
	for _, row := range rows {
		if row.Name == r.Name {
			continue
		}
		pl, err := s.loadLinks(row.Name)
		if err != nil {
			continue
		}
		for _, l := range pl {
			if l.Target == r.Name {
				p := peers[row.Name]
				inMap[row.Name] = p
				reachableFrom = append(reachableFrom, StackLinkPeer{
					Stack:   row.Name,
					Address: p.addr,
					Running: p.running,
					Frozen:  p.frozen,
				})
				break
			}
		}
	}
	s.varsMu.Unlock()
	sort.Slice(reachableFrom, func(i, j int) bool { return reachableFrom[i].Stack < reachableFrom[j].Stack })

	nets := s.hostNets()
	addr := stackAddr(r.Subnet)
	gw := gatewayAddr(r.Subnet)
	gwSlice := nonEmptySlice(gw)

	// 1. Internet.
	internetNode := StackNetworkNode{
		Kind:     NetworkInternet,
		ID:       "internet",
		Label:    "Internet",
		Active:   true,
		Outbound: []StackNetworkPath{{Protocol: "all", Detail: "IPv4 outbound", Source: NetworkSourceBuiltin}},
		Inbound:  []StackNetworkPath{},
	}

	// 2. Reverse proxy.
	rpInbound := make([]StackNetworkPath, 0, len(m.Routes))
	for _, rt := range m.Routes {
		rpInbound = append(rpInbound, StackNetworkPath{
			Protocol:   "https",
			Port:       443,
			TargetPort: rt.Port,
			Hostname:   rt.Host,
			Detail:     fmt.Sprintf("%s -> :%d", rt.Host, rt.Port),
			Source:     NetworkSourceManifest,
		})
	}
	rpNode := StackNetworkNode{
		Kind:   NetworkReverseProxy,
		ID:     "reverse_proxy",
		Label:  "Reverse proxy",
		Active: true,
		Outbound: []StackNetworkPath{{
			Protocol:  "tcp",
			Port:      443,
			Addresses: gwSlice,
			Detail:    "443/tcp (Caddy)",
			Source:    NetworkSourceBuiltin,
		}},
		Inbound: rpInbound,
	}

	// 3. Host.
	hostOut := []StackNetworkPath{}
	if len(m.API) > 0 && hasApproved && len(approved.API) > 0 {
		hostOut = append(hostOut, StackNetworkPath{
			Protocol:  "tcp",
			Port:      APIPort,
			Addresses: gwSlice,
			Detail:    fmt.Sprintf("%d/tcp (API: %s)", APIPort, strings.Join(m.API, ", ")),
			Source:    NetworkSourceManifest,
		})
	}
	for _, e := range m.Egress {
		if e.To == EgressHost {
			hostOut = append(hostOut, StackNetworkPath{
				Protocol:  e.Proto,
				Port:      e.Port,
				Addresses: gwSlice,
				Detail:    fmt.Sprintf("%d/%s", e.Port, e.Proto),
				Source:    NetworkSourceManifest,
			})
		}
	}
	hostNode := StackNetworkNode{
		Kind:      NetworkHost,
		ID:        "host",
		Label:     "Host",
		Active:    true,
		Addresses: gwSlice,
		Outbound:  hostOut,
		Inbound:   []StackNetworkPath{},
	}

	// 4. LAN, VPN, Tailnet, Custom (manifest egress and port grants).
	lanNode := StackNetworkNode{
		Kind:      NetworkLAN,
		ID:        "lan",
		Label:     "LAN",
		Active:    len(nets.LAN) > 0,
		Addresses: slices.Clone(nets.LAN),
		Outbound:  []StackNetworkPath{},
		Inbound:   []StackNetworkPath{},
	}
	vpnNode := StackNetworkNode{
		Kind:      NetworkVPN,
		ID:        "vpn",
		Label:     "VPN",
		Active:    nets.VPN != "",
		Addresses: nonEmptySlice(nets.VPN),
		Outbound:  []StackNetworkPath{},
		Inbound:   []StackNetworkPath{},
	}
	tailnetNode := StackNetworkNode{
		Kind:      NetworkTailnet,
		ID:        "tailnet",
		Label:     "Tailnet",
		Active:    nets.Tailnet,
		Addresses: boolSlice(nets.Tailnet, TailnetRange),
		Outbound:  []StackNetworkPath{},
		Inbound:   []StackNetworkPath{},
	}
	customNode := StackNetworkNode{
		Kind:     NetworkCustom,
		ID:       "custom",
		Label:    "Other addresses",
		Active:   true,
		Outbound: []StackNetworkPath{},
		Inbound:  []StackNetworkPath{},
	}

	nodeFor := func(kind StackNetworkKind) *StackNetworkNode {
		switch kind {
		case NetworkLAN:
			return &lanNode
		case NetworkVPN:
			return &vpnNode
		case NetworkTailnet:
			return &tailnetNode
		default:
			return &customNode
		}
	}

	if varsOK {
		for _, e := range m.Egress {
			if e.To == EgressHost {
				continue
			}
			resolved := netRef(m, vars, nets, e.To)
			if m.Version < 8 {
				resolved = []string{e.To}
			}
			if len(resolved) == 0 {
				why := strings.Join(whyNothing(m, vars, nets, e.To), "; ")
				for _, k := range idleRefKinds(m, vars, nets, []string{e.To}) {
					n := nodeFor(k)
					n.Outbound = append(n.Outbound, StackNetworkPath{
						Protocol:   e.Proto,
						Port:       e.Port,
						Detail:     e.detail(),
						Source:     NetworkSourceManifest,
						Idle:       true,
						IdleReason: why,
					})
				}
				continue
			}
			grouped := groupCIDRsByNet(resolved, nets)
			for _, k := range []StackNetworkKind{NetworkLAN, NetworkVPN, NetworkTailnet, NetworkCustom} {
				cidrs := grouped[k]
				if len(cidrs) == 0 {
					continue
				}
				n := nodeFor(k)
				n.Outbound = append(n.Outbound, StackNetworkPath{
					Protocol:  e.Proto,
					Port:      e.Port,
					Addresses: cidrs,
					Detail:    fmt.Sprintf("%s %d/%s", strings.Join(cidrs, ", "), e.Port, e.Proto),
					Source:    NetworkSourceManifest,
				})
			}
		}

		for _, p := range m.Ports {
			var resolved []string
			if m.Version < 8 {
				resolved = slices.Clone(p.From)
			} else {
				for _, c := range p.From {
					for _, a := range netRef(m, vars, nets, c) {
						if !slices.Contains(resolved, a) {
							resolved = append(resolved, a)
						}
					}
				}
			}
			if len(resolved) == 0 {
				var why []string
				for _, c := range p.From {
					for _, w := range whyNothing(m, vars, nets, c) {
						if !slices.Contains(why, w) {
							why = append(why, w)
						}
					}
				}
				reason := strings.Join(why, "; ")
				for _, k := range idleRefKinds(m, vars, nets, p.From) {
					n := nodeFor(k)
					n.Inbound = append(n.Inbound, StackNetworkPath{
						Protocol:   p.Proto,
						Port:       p.Port,
						TargetPort: p.To,
						Detail:     p.detail(),
						Source:     NetworkSourceManifest,
						Idle:       true,
						IdleReason: reason,
					})
				}
				continue
			}
			grouped := groupCIDRsByNet(resolved, nets)
			for _, k := range []StackNetworkKind{NetworkLAN, NetworkVPN, NetworkTailnet, NetworkCustom} {
				cidrs := grouped[k]
				if len(cidrs) == 0 {
					continue
				}
				n := nodeFor(k)
				n.Inbound = append(n.Inbound, StackNetworkPath{
					Protocol:   p.Proto,
					Port:       p.Port,
					TargetPort: p.To,
					Addresses:  cidrs,
					Detail:     fmt.Sprintf("%d/%s -> :%d", p.Port, p.Proto, p.To),
					Source:     NetworkSourceManifest,
				})
			}
		}

		for _, e := range addedEgress {
			portSpec := FormatPortSpec(e.Port, e.PortEnd, e.Proto)
			if e.To == EgressHost {
				hostNode.Outbound = append(hostNode.Outbound, StackNetworkPath{
					Protocol:  e.Proto,
					Port:      e.Port,
					PortEnd:   e.PortEnd,
					Addresses: gwSlice,
					Detail:    portSpec,
					Source:    NetworkSourceAdded,
				})
				continue
			}
			if cidrs, ok := nets.Word(e.To); ok {
				var k StackNetworkKind
				switch e.To {
				case WordLAN:
					k = NetworkLAN
				case WordVPN:
					k = NetworkVPN
				case WordTailnet:
					k = NetworkTailnet
				default:
					k = NetworkCustom
				}
				n := nodeFor(k)
				if len(cidrs) == 0 {
					n.Outbound = append(n.Outbound, StackNetworkPath{
						Protocol:   e.Proto,
						Port:       e.Port,
						PortEnd:    e.PortEnd,
						Detail:     fmt.Sprintf("%s %s", e.To, portSpec),
						Source:     NetworkSourceAdded,
						Idle:       true,
						IdleReason: nets.why(e.To),
					})
				} else {
					n.Outbound = append(n.Outbound, StackNetworkPath{
						Protocol:  e.Proto,
						Port:      e.Port,
						PortEnd:   e.PortEnd,
						Addresses: cidrs,
						Detail:    fmt.Sprintf("%s %s", strings.Join(cidrs, ", "), portSpec),
						Source:    NetworkSourceAdded,
					})
				}
				continue
			}
			cidr := egressCIDR(e.To)
			n := nodeFor(classifyCIDR(cidr, nets))
			n.Outbound = append(n.Outbound, StackNetworkPath{
				Protocol:  e.Proto,
				Port:      e.Port,
				PortEnd:   e.PortEnd,
				Addresses: []string{cidr},
				Detail:    fmt.Sprintf("%s %s", e.To, portSpec),
				Source:    NetworkSourceAdded,
			})
		}
	}

	nodes := []StackNetworkNode{internetNode, rpNode, hostNode, lanNode}
	if vpnNode.Active || len(vpnNode.Outbound) > 0 || len(vpnNode.Inbound) > 0 {
		nodes = append(nodes, vpnNode)
	}
	if tailnetNode.Active || len(tailnetNode.Outbound) > 0 || len(tailnetNode.Inbound) > 0 {
		nodes = append(nodes, tailnetNode)
	}
	if len(customNode.Outbound) > 0 || len(customNode.Inbound) > 0 {
		nodes = append(nodes, customNode)
	}

	// 5. Linked stacks (union of outgoing and incoming, sorted by name).
	linkedNames := map[string]bool{}
	for k := range outMap {
		linkedNames[k] = true
	}
	for k := range inMap {
		linkedNames[k] = true
	}
	for _, peerName := range sortedKeys(linkedNames) {
		p := peers[peerName]
		sn := StackNetworkNode{
			Kind:      NetworkStack,
			ID:        "stack:" + peerName,
			Label:     title(p.row),
			Stack:     peerName,
			Active:    p.running && !p.frozen,
			Addresses: nonEmptySlice(p.addr),
			Outbound:  []StackNetworkPath{},
			Inbound:   []StackNetworkPath{},
		}
		if ol, ok := outMap[peerName]; ok {
			sn.Outbound = append(sn.Outbound, StackNetworkPath{
				Protocol:   "all",
				Addresses:  nonEmptySlice(p.addr),
				Detail:     "all ports",
				Source:     NetworkSourceAdded,
				Idle:       ol.Idle,
				IdleReason: ol.IdleReason,
			})
		}
		if ip, ok := inMap[peerName]; ok {
			idle, reason := linkIdle(ip)
			sn.Inbound = append(sn.Inbound, StackNetworkPath{
				Protocol:   "all",
				Addresses:  nonEmptySlice(ip.addr),
				Detail:     "all ports",
				Source:     NetworkSourceAdded,
				Idle:       idle,
				IdleReason: reason,
			})
		}
		nodes = append(nodes, sn)
	}

	// 6. Other stacks (blocked in both directions).
	otherStacks := 0
	for peerName := range peers {
		if !linkedNames[peerName] {
			otherStacks++
		}
	}
	if otherStacks > 0 {
		label := fmt.Sprintf("%d other stacks", otherStacks)
		if otherStacks == 1 {
			label = "1 other stack"
		}
		nodes = append(nodes, StackNetworkNode{
			Kind:     NetworkOtherStacks,
			ID:       "other_stacks",
			Label:    label,
			Active:   true,
			Outbound: []StackNetworkPath{},
			Inbound:  []StackNetworkPath{},
		})
	}

	egressView := addedEgressView(addedEgress, gw, nets)
	return outView, egressView, StackNetwork{
		Address:       addr,
		Gateway:       gw,
		Nodes:         nodes,
		ReachableFrom: reachableFrom,
		OtherStacks:   otherStacks,
	}
}

func nonEmptySlice(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func boolSlice(on bool, s string) []string {
	if !on {
		return nil
	}
	return []string{s}
}

// groupCIDRsByNet classifies each resolved CIDR into LAN, VPN, Tailnet or Custom.
func groupCIDRsByNet(cidrs []string, nets Nets) map[StackNetworkKind][]string {
	out := map[StackNetworkKind][]string{}
	for _, c := range cidrs {
		k := classifyCIDR(c, nets)
		if !slices.Contains(out[k], c) {
			out[k] = append(out[k], c)
		}
	}
	return out
}

func classifyCIDR(cidr string, nets Nets) StackNetworkKind {
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		if a, aerr := netip.ParseAddr(cidr); aerr == nil {
			p = netip.PrefixFrom(a, a.BitLen())
		} else {
			return NetworkCustom
		}
	}
	for _, lan := range nets.LAN {
		if lp, err := netip.ParsePrefix(lan); err == nil && prefixWithin(p, lp) {
			return NetworkLAN
		}
	}
	if nets.VPN != "" {
		if vp, err := netip.ParsePrefix(nets.VPN); err == nil && prefixWithin(p, vp) {
			return NetworkVPN
		}
	}
	if nets.Tailnet {
		if tp, err := netip.ParsePrefix(TailnetRange); err == nil && prefixWithin(p, tp) {
			return NetworkTailnet
		}
	}
	return NetworkCustom
}

// prefixWithin reports whether sub is equal to or contained within super.
func prefixWithin(sub, super netip.Prefix) bool {
	return super.Contains(sub.Addr()) && sub.Bits() >= super.Bits()
}

// idleRefKinds returns which network node(s) an idle grant reference belongs to.
func idleRefKinds(m Manifest, vars []storedVar, nets Nets, refs []string) []StackNetworkKind {
	var kinds []StackNetworkKind
	add := func(k StackNetworkKind) {
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	for _, ref := range refs {
		if ref == FromLAN {
			add(NetworkLAN)
			continue
		}
		n, ok := varRef(ref)
		if !ok {
			add(NetworkCustom)
			continue
		}
		d, ok := m.Variable(n)
		if !ok || d.Kind != VarAddress {
			add(NetworkCustom)
			continue
		}
		value, src := resolve(d, vars)
		if src == SourceUnset {
			add(NetworkCustom)
			continue
		}
		entries, _, err := ParseAddresses(value)
		if err != nil {
			add(NetworkCustom)
			continue
		}
		for _, e := range entries {
			if cidrs, word := nets.Word(e); word && len(cidrs) == 0 {
				switch e {
				case WordLAN:
					add(NetworkLAN)
				case WordVPN:
					add(NetworkVPN)
				case WordTailnet:
					add(NetworkTailnet)
				}
			}
		}
	}
	if len(kinds) == 0 {
		add(NetworkCustom)
	}
	return kinds
}

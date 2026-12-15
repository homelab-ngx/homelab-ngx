package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// An added link lets one installed stack open connections to another (one-way
// or two-way) on any port the target's own NixOS firewall opens, and resolves
// the peer's installed name via the daemon-written hosts file. Links need no
// approval and are stored in one shared file (<stateDir>/links.json) with at
// most one record per pair of stacks.

// LinksFile is the shared link store in the stacks state directory, backed up
// with Core beside stacks.lock.json.
const LinksFile = "links.json"

// LinksVersion is the links.json format this daemon writes and reads.
const LinksVersion = 1

// maxLinks bounds how many added links one stack may participate in.
const maxLinks = 64

// linkRecord is one pair entry in links.json. When TwoWay is true, From < To.
type linkRecord struct {
	From      string `json:"from"`
	To        string `json:"to"`
	TwoWay    bool   `json:"two_way,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

type linksFile struct {
	Version int          `json:"version"`
	Links   []linkRecord `json:"links"`
}

func (s *Service) linksPath() string { return filepath.Join(s.host.StateDir, LinksFile) }

func canonicalLink(r linkRecord) linkRecord {
	if r.TwoWay && r.From > r.To {
		r.From, r.To = r.To, r.From
	}
	return r
}

func linkInvolves(r linkRecord, a, b string) bool {
	return (r.From == a && r.To == b) || (r.From == b && r.To == a)
}

func sortLinkRecords(recs []linkRecord) {
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].From != recs[j].From {
			return recs[i].From < recs[j].From
		}
		return recs[i].To < recs[j].To
	})
}

func mergeLinkRecord(recs []linkRecord, add linkRecord) []linkRecord {
	if add.From == "" || add.To == "" || add.From == add.To {
		return recs
	}
	add = canonicalLink(add)
	for i := range recs {
		if !linkInvolves(recs[i], add.From, add.To) {
			continue
		}
		if add.UpdatedAt > recs[i].UpdatedAt {
			recs[i].UpdatedAt = add.UpdatedAt
		}
		if add.TwoWay || recs[i].TwoWay || (recs[i].From == add.To && recs[i].To == add.From) {
			recs[i].TwoWay = true
			recs[i] = canonicalLink(recs[i])
		}
		return recs
	}
	return append(recs, add)
}

// loadLinkRecords reads all link records, migrating legacy per-stack links
// from variables.age on first read when links.json does not exist yet.
func (s *Service) loadLinkRecords(ctx context.Context) ([]linkRecord, error) {
	s.linksMu.Lock()
	defer s.linksMu.Unlock()
	return s.loadLinkRecordsLocked(ctx)
}

// loadLinkRecordsLocked reads links.json, or migrates legacy variables.age
// links once if links.json is absent. The caller holds s.linksMu.
func (s *Service) loadLinkRecordsLocked(ctx context.Context) ([]linkRecord, error) {
	raw, err := os.ReadFile(s.linksPath())
	if err == nil {
		var f linksFile
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("reading %s: %w", LinksFile, err)
		}
		out := make([]linkRecord, 0, len(f.Links))
		for _, r := range f.Links {
			out = mergeLinkRecord(out, r)
		}
		sortLinkRecords(out)
		return out, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("reading %s: %w", LinksFile, err)
	}

	// One-time migration from legacy variables.age links.
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	var migrated []linkRecord
	s.varsMu.Lock()
	for _, row := range rows {
		vf, lerr := s.loadVarsFile(row.Name)
		if lerr != nil {
			continue
		}
		for _, l := range vf.Links {
			migrated = mergeLinkRecord(migrated, linkRecord{
				From:      row.Name,
				To:        l.Target,
				UpdatedAt: l.UpdatedAt,
			})
		}
	}
	s.varsMu.Unlock()
	sortLinkRecords(migrated)
	if len(migrated) > 0 {
		if serr := s.saveLinkRecordsLocked(migrated); serr != nil {
			s.log.Warn("migrating legacy stack links to links.json failed", "error", serr)
		} else {
			s.log.Info("migrated legacy stack links to links.json", "count", len(migrated))
		}
	}
	return migrated, nil
}

// saveLinkRecordsLocked writes links.json atomically. The caller holds s.linksMu.
func (s *Service) saveLinkRecordsLocked(records []linkRecord) error {
	out := make([]linkRecord, 0, len(records))
	for _, r := range records {
		out = mergeLinkRecord(out, r)
	}
	sortLinkRecords(out)
	raw, err := json.MarshalIndent(linksFile{Version: LinksVersion, Links: out}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := mkdirs(0o755, filepath.Dir(s.linksPath())); err != nil {
		return err
	}
	return writeAtomic(s.linksPath(), raw, 0o644)
}

// AddLink adds a one-way or two-way link between name and in.Target, or
// upgrades an existing reverse/one-way link to two-way. Changes rewrite
// affected hosts files and reload both stacks' nftables tables live.
func (s *Service) AddLink(ctx context.Context, name string, in StackLinkAdd) (Stack, error) {
	if _, err := s.row(ctx, name); err != nil {
		return Stack{}, err
	}
	target := strings.TrimSpace(in.Target)
	if target == name {
		return Stack{}, httpx.Unprocessable("self_link", "stack %q cannot link to itself", name)
	}
	if _, err := s.row(ctx, target); err != nil {
		if problemIs(err, "unknown_stack") {
			return Stack{}, httpx.Unprocessable("unknown_target", "no stack named %q is installed", target)
		}
		return Stack{}, err
	}
	now := s.now().UnixMilli()

	err := func() error {
		s.linksMu.Lock()
		defer s.linksMu.Unlock()
		recs, err := s.loadLinkRecordsLocked(ctx)
		if err != nil {
			return fmt.Errorf("reading stack links: %w", err)
		}
		found := -1
		nameCount, targetCount := 0, 0
		for i, r := range recs {
			if r.From == name || r.To == name {
				nameCount++
			}
			if r.From == target || r.To == target {
				targetCount++
			}
			if linkInvolves(r, name, target) {
				found = i
			}
		}
		if found >= 0 {
			cur := recs[found]
			if in.TwoWay {
				if !cur.TwoWay {
					cur.TwoWay = true
					cur.UpdatedAt = now
					recs[found] = canonicalLink(cur)
				}
			} else if !cur.TwoWay && cur.From == target && cur.To == name {
				cur.TwoWay = true
				cur.UpdatedAt = now
				recs[found] = canonicalLink(cur)
			}
		} else {
			if nameCount >= maxLinks {
				return httpx.Unprocessable("too_many_links", "a stack takes at most %d added links", maxLinks)
			}
			if in.TwoWay && targetCount >= maxLinks {
				return httpx.Unprocessable("too_many_links", "stack %q already has %d added links", target, maxLinks)
			}
			recs = append(recs, canonicalLink(linkRecord{
				From:      name,
				To:        target,
				TwoWay:    in.TwoWay,
				UpdatedAt: now,
			}))
		}
		if err := s.saveLinkRecordsLocked(recs); err != nil {
			return fmt.Errorf("storing stack links: %w", err)
		}
		return nil
	}()
	if err != nil {
		return Stack{}, err
	}

	if err := s.applyLinkPairChanges(ctx, name, target); err != nil {
		return Stack{}, err
	}
	s.log.Info("stack link added", "stack", name, "target", target, "two_way", in.TwoWay)
	return s.Get(ctx, name)
}

// RemoveLink removes the link between name and target regardless of direction,
// rewrites affected hosts files, and reloads both firewalls live.
func (s *Service) RemoveLink(ctx context.Context, name, target string) (Stack, error) {
	if _, err := s.row(ctx, name); err != nil {
		return Stack{}, err
	}
	target = strings.TrimSpace(target)
	err := func() error {
		s.linksMu.Lock()
		defer s.linksMu.Unlock()
		recs, err := s.loadLinkRecordsLocked(ctx)
		if err != nil {
			return fmt.Errorf("reading stack links: %w", err)
		}
		kept := make([]linkRecord, 0, len(recs))
		removed := false
		for _, r := range recs {
			if linkInvolves(r, name, target) {
				removed = true
				continue
			}
			kept = append(kept, r)
		}
		if !removed {
			return httpx.NotFound("link_not_found", "%s is not linked to %s", name, target)
		}
		if err := s.saveLinkRecordsLocked(kept); err != nil {
			return fmt.Errorf("storing stack links: %w", err)
		}
		return nil
	}()
	if err != nil {
		return Stack{}, err
	}

	if err := s.applyLinkPairChanges(ctx, name, target); err != nil {
		return Stack{}, err
	}
	s.log.Info("stack link removed", "stack", name, "target", target)
	return s.Get(ctx, name)
}

func problemIs(err error, code string) bool {
	var p *httpx.Problem
	return errors.As(err, &p) && p.Code == code
}

// applyLinkPairChanges rewrites the hosts files and reloads the nftables
// tables of both stacks involved in a link change, serialised with netMu.
func (s *Service) applyLinkPairChanges(ctx context.Context, a, b string) error {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	names := []string{a}
	if b != "" && b != a {
		names = append(names, b)
	}
	for _, n := range names {
		r, err := s.st.Queries().GetStack(ctx, n)
		if err != nil {
			continue
		}
		if r.Subnet != "" {
			if err := s.writeHostsLocked(ctx, r.Name, r.Subnet); err != nil {
				return fmt.Errorf("writing %s hosts file: %w", r.Name, err)
			}
		}
		if err := s.refreshNetLocked(ctx, r.Name, false); err != nil {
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
	stateDir, err := s.stateDirWrite(ctx, name)
	if err != nil {
		return err
	}
	// World-readable on purpose: inside the container the directory belongs to
	// nobody, and resolved and services need to read /run/homelab/net/hosts.
	if err := mkdirs(0o755, netDirAt(stateDir)); err != nil {
		return err
	}
	return writeAtomic(hostsFileAt(stateDir), []byte(content), 0o644)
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
	recs, err := s.loadLinkRecords(ctx)
	if err != nil {
		return linkRules{}, err
	}
	var rules linkRules
	for _, rec := range recs {
		switch {
		case rec.From == name:
			if a, ok := stackAddrs[rec.To]; ok {
				rules.Out = append(rules.Out, linkPeer{Name: rec.To, Addr: a})
				if rec.TwoWay {
					rules.In = append(rules.In, linkPeer{Name: rec.To, Addr: a})
				}
			}
		case rec.To == name:
			if a, ok := stackAddrs[rec.From]; ok {
				rules.In = append(rules.In, linkPeer{Name: rec.From, Addr: a})
				if rec.TwoWay {
					rules.Out = append(rules.Out, linkPeer{Name: rec.From, Addr: a})
				}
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

// dropLinksTo removes every link involving target and reloads affected peers'
// hosts files and firewalls. Called after target is removed.
func (s *Service) dropLinksTo(ctx context.Context, target string) {
	affectedSet := map[string]bool{}
	s.linksMu.Lock()
	recs, err := s.loadLinkRecordsLocked(ctx)
	if err != nil {
		s.linksMu.Unlock()
		s.log.Warn("reading stack links to drop removed stack", "target", target, "error", err)
		return
	}
	kept := make([]linkRecord, 0, len(recs))
	for _, rec := range recs {
		if rec.From == target {
			affectedSet[rec.To] = true
			continue
		}
		if rec.To == target {
			affectedSet[rec.From] = true
			continue
		}
		kept = append(kept, rec)
	}
	if len(affectedSet) > 0 {
		if serr := s.saveLinkRecordsLocked(kept); serr != nil {
			s.log.Warn("dropping links to removed stack failed", "target", target, "error", serr)
			affectedSet = nil
		}
	}
	s.linksMu.Unlock()
	if len(affectedSet) == 0 {
		return
	}

	s.netMu.Lock()
	defer s.netMu.Unlock()
	for _, peer := range sortedKeys(affectedSet) {
		r, gerr := s.st.Queries().GetStack(ctx, peer)
		if gerr != nil {
			continue
		}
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

// pruneMissingLinks drops any link in links.json referencing a stack that is
// not currently installed. Returns a map of installed stack -> dropped peers.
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
	s.linksMu.Lock()
	defer s.linksMu.Unlock()
	recs, err := s.loadLinkRecordsLocked(ctx)
	if err != nil {
		s.log.Warn("reading stack links during restore", "error", err)
		return nil
	}
	kept := make([]linkRecord, 0, len(recs))
	changed := false
	for _, rec := range recs {
		if rec.From != rec.To && installed[rec.From] && installed[rec.To] {
			kept = append(kept, rec)
			continue
		}
		changed = true
		if installed[rec.From] && !slices.Contains(dropped[rec.From], rec.To) {
			dropped[rec.From] = append(dropped[rec.From], rec.To)
		}
		if rec.From != rec.To && installed[rec.To] && !slices.Contains(dropped[rec.To], rec.From) {
			dropped[rec.To] = append(dropped[rec.To], rec.From)
		}
	}
	if !changed {
		return nil
	}
	if serr := s.saveLinkRecordsLocked(kept); serr != nil {
		s.log.Warn("dropping missing links during restore failed", "error", serr)
		return nil
	}
	for k := range dropped {
		sort.Strings(dropped[k])
		s.log.Info("dropped links to missing stacks during restore", "stack", k, "targets", dropped[k])
	}
	return dropped
}

// linksAndNetworkView builds the stack's added links view, added egress view
// and its resolved network view from the same concreteNet resolution the
// firewall uses.
func (s *Service) linksAndNetworkView(
	ctx context.Context,
	r store.Stack,
	rows []store.Stack,
	l *live,
	m, approved Manifest,
	hasApproved bool,
	vars []storedVar,
	addedEgress []storedEgress,
	varsOK bool,
) ([]StackLink, []StackEgress, StackNetwork) {
	type peerState struct {
		row     store.Stack
		addr    string
		running bool
		frozen  bool
	}
	others := make(map[string]store.Stack, len(rows))
	for _, row := range rows {
		if row.Name != r.Name {
			others[row.Name] = row
		}
	}
	// A peer's state is read only for a stack this one is linked with.
	peers := map[string]peerState{}
	peer := func(name string) (peerState, bool) {
		if p, ok := peers[name]; ok {
			return p, true
		}
		row, ok := others[name]
		if !ok {
			return peerState{}, false
		}
		p := peerState{row: row, addr: stackAddr(row.Subnet)}
		p.running, p.frozen = l.state(ctx, name)
		peers[name] = p
		return p, true
	}

	linkIdle := func(p peerState) (bool, StackIdleReasonCode) {
		if !p.running {
			return true, IdleReasonStackStopped
		}
		if p.frozen {
			return true, IdleReasonStackFrozen
		}
		return false, ""
	}

	bestIdleCause := func(refs []string, nets Nets) (StackIdleReasonCode, string) {
		var code StackIdleReasonCode
		var variable string
		bestRank := 99
		for _, ref := range refs {
			for _, c := range whyNothingCauses(m, vars, nets, ref) {
				if rank := idleCodeRank(c.code); rank < bestRank {
					bestRank = rank
					code = c.code
					variable = c.variable
				}
			}
		}
		return code, variable
	}

	recs, err := s.loadLinkRecords(ctx)
	if err != nil {
		s.log.Warn("reading stack links failed", "stack", r.Name, "error", err)
		recs = nil
	}
	var linkedPeers []string
	for _, rec := range recs {
		switch {
		case rec.From == r.Name:
			if _, ok := others[rec.To]; ok {
				linkedPeers = append(linkedPeers, rec.To)
			}
		case rec.To == r.Name:
			if _, ok := others[rec.From]; ok {
				linkedPeers = append(linkedPeers, rec.From)
			}
		}
	}
	l.read(ctx, linkedPeers)

	linksView := make([]StackLink, 0)
	outMap := make(map[string]StackLink)
	inMap := make(map[string]peerState)
	reachableFrom := []StackLinkPeer{}

	for _, rec := range recs {
		var peerName string
		var dir StackLinkDirection
		switch {
		case rec.From == r.Name:
			peerName = rec.To
			dir = StackLinkOutbound
			if rec.TwoWay {
				dir = StackLinkTwoWay
			}
		case rec.To == r.Name:
			peerName = rec.From
			dir = StackLinkInbound
			if rec.TwoWay {
				dir = StackLinkTwoWay
			}
		default:
			continue
		}
		p, ok := peer(peerName)
		if !ok {
			continue
		}
		idle, reasonCode := linkIdle(p)
		v := StackLink{
			Target:         peerName,
			Direction:      dir,
			Address:        p.addr,
			Running:        p.running,
			Frozen:         p.frozen,
			Idle:           idle,
			IdleReasonCode: reasonCode,
			UpdatedAt:      time.UnixMilli(rec.UpdatedAt),
		}
		linksView = append(linksView, v)
		if dir == StackLinkOutbound || dir == StackLinkTwoWay {
			outMap[peerName] = v
		}
		if dir == StackLinkInbound || dir == StackLinkTwoWay {
			inMap[peerName] = p
			reachableFrom = append(reachableFrom, StackLinkPeer{
				Stack:   peerName,
				Address: p.addr,
				Running: p.running,
				Frozen:  p.frozen,
			})
		}
	}
	sort.Slice(linksView, func(i, j int) bool { return linksView[i].Target < linksView[j].Target })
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
		Outbound: []StackNetworkPath{{Protocol: "all", Source: NetworkSourceBuiltin}},
		Inbound:  []StackNetworkPath{},
	}

	// 2. Reverse proxy.
	var rpInbound []StackNetworkPath
	if s.routes != nil {
		hostRoutes := s.routes.StackRoutes(ctx, r.Name)
		rpInbound = make([]StackNetworkPath, 0, len(hostRoutes))
		for _, hr := range hostRoutes {
			src := NetworkSourceAdded
			if hr.Suggested {
				src = NetworkSourceManifest
			}
			rpInbound = append(rpInbound, StackNetworkPath{
				Protocol:   "https",
				Port:       443,
				TargetPort: hr.Port,
				Hostname:   hr.Host,
				Source:     src,
			})
		}
	} else {
		routes := grantsOf[Route](routesEnforcer.selectFrom(m.GrantEntries()))
		rpInbound = make([]StackNetworkPath, 0, len(routes))
		for _, rt := range routes {
			rpInbound = append(rpInbound, StackNetworkPath{
				Protocol:   "https",
				Port:       443,
				TargetPort: rt.Port,
				Hostname:   rt.Host,
				Source:     NetworkSourceManifest,
			})
		}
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
			Source:    NetworkSourceBuiltin,
		}},
		Inbound: rpInbound,
	}

	// 3. Host.
	fwEntries := firewallEnforcer.selectFrom(m.GrantEntries())
	mAPI := apiScopesFrom(fwEntries)
	approvedAPI := apiScopesFrom(firewallEnforcer.selectFrom(approved.GrantEntries()))
	mEgress := grantsOf[Egress](fwEntries)
	mPorts := grantsOf[Port](fwEntries)
	hostOut := []StackNetworkPath{}
	if len(mAPI) > 0 && hasApproved && len(approvedAPI) > 0 {
		hostOut = append(hostOut, StackNetworkPath{
			Protocol:  "tcp",
			Port:      APIPort,
			Addresses: gwSlice,
			Scopes:    mAPI,
			Source:    NetworkSourceManifest,
		})
	}
	for _, e := range mEgress {
		if e.To == EgressHost {
			hostOut = append(hostOut, StackNetworkPath{
				Protocol:  e.Proto,
				Port:      e.Port,
				Addresses: gwSlice,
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
		for _, e := range mEgress {
			if e.To == EgressHost {
				continue
			}
			resolved := netRef(m, vars, nets, e.To)
			if len(resolved) == 0 {
				code, variable := bestIdleCause([]string{e.To}, nets)
				for _, k := range idleRefKinds(m, vars, nets, []string{e.To}) {
					n := nodeFor(k)
					n.Outbound = append(n.Outbound, StackNetworkPath{
						Protocol:       e.Proto,
						Port:           e.Port,
						PortEnd:        e.PortEnd,
						Target:         addrValue(e.To),
						Source:         NetworkSourceManifest,
						Idle:           true,
						IdleReasonCode: code,
						IdleVariable:   variable,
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
					PortEnd:   e.PortEnd,
					Addresses: cidrs,
					Source:    NetworkSourceManifest,
				})
			}
		}

		for _, p := range mPorts {
			var resolved []string
			for _, c := range p.From {
				for _, a := range netRef(m, vars, nets, c) {
					if !slices.Contains(resolved, a) {
						resolved = append(resolved, a)
					}
				}
			}
			if len(resolved) == 0 {
				code, variable := bestIdleCause(p.From, nets)
				for _, k := range idleRefKinds(m, vars, nets, p.From) {
					n := nodeFor(k)
					n.Inbound = append(n.Inbound, StackNetworkPath{
						Protocol:       p.Proto,
						Port:           p.Port,
						TargetPort:     p.To,
						Source:         NetworkSourceManifest,
						Idle:           true,
						IdleReasonCode: code,
						IdleVariable:   variable,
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
					Source:     NetworkSourceManifest,
				})
			}
		}

		for _, e := range addedEgress {
			if e.To == EgressHost {
				hostNode.Outbound = append(hostNode.Outbound, StackNetworkPath{
					Protocol:  e.Proto,
					Port:      e.Port,
					PortEnd:   e.PortEnd,
					Addresses: gwSlice,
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
						Protocol:       e.Proto,
						Port:           e.Port,
						PortEnd:        e.PortEnd,
						Target:         e.To,
						Source:         NetworkSourceAdded,
						Idle:           true,
						IdleReasonCode: nets.whyCode(e.To),
					})
				} else {
					n.Outbound = append(n.Outbound, StackNetworkPath{
						Protocol:  e.Proto,
						Port:      e.Port,
						PortEnd:   e.PortEnd,
						Addresses: cidrs,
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
				Target:    e.To,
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
				Protocol:       "all",
				Addresses:      nonEmptySlice(p.addr),
				Source:         NetworkSourceAdded,
				Idle:           ol.Idle,
				IdleReasonCode: ol.IdleReasonCode,
			})
		}
		if ip, ok := inMap[peerName]; ok {
			idle, reasonCode := linkIdle(ip)
			sn.Inbound = append(sn.Inbound, StackNetworkPath{
				Protocol:       "all",
				Addresses:      nonEmptySlice(ip.addr),
				Source:         NetworkSourceAdded,
				Idle:           idle,
				IdleReasonCode: reasonCode,
			})
		}
		nodes = append(nodes, sn)
	}

	// 6. Other stacks (blocked in both directions).
	otherStacks := 0
	for peerName := range others {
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
	return linksView, egressView, StackNetwork{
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
		value, src := resolve(d, vars, "")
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

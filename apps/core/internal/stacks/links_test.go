package stacks

import (
	"context"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNftRulesetWithLinks(t *testing.T) {
	t.Parallel()
	aAddr := netip.MustParseAddr("10.99.0.2")
	bAddr := netip.MustParseAddr("10.99.1.2")

	// A links to B (one-way): A opens outbound to B only and skips masquerade
	// to B so B sees A's address rather than B's gateway.
	rulesA, err := nftRuleset("arr", "10.99.0.0/24", nil, nil, false, linkRules{
		Out: []linkPeer{{Name: "media", Addr: bAddr}},
	}, discoveryRules{})
	if err != nil {
		t.Fatal(err)
	}
	wantAOut := "\t\tip daddr 10.99.1.2 accept\n\t\tip daddr { 10.0.0.0/8,"
	if !strings.Contains(rulesA, wantAOut) {
		t.Errorf("A's forward chain does not accept B before private-range reject:\n%s", rulesA)
	}
	wantAPost := "\t\tip daddr 10.99.1.2 return\n\t\tip saddr 10.99.0.0/24 oifname != \"ve-arr\" masquerade\n"
	if !strings.Contains(rulesA, wantAPost) {
		t.Errorf("A's postrouting chain does not preserve source address to B:\n%s", rulesA)
	}
	if strings.Contains(rulesA, `iifname "ve-media"`) {
		t.Errorf("A unexpectedly accepts new inbound connections from B:\n%s", rulesA)
	}

	// B accepts new inbound connections from A on ve-arr -> ve-media before
	// dropping inbound traffic, and does not open outbound to A.
	rulesB, err := nftRuleset("media", "10.99.1.0/24", nil, nil, false, linkRules{
		In: []linkPeer{{Name: "arr", Addr: aAddr}},
	}, discoveryRules{})
	if err != nil {
		t.Fatal(err)
	}
	wantBIn := "\t\tiifname \"ve-arr\" ip saddr 10.99.0.2 oifname \"ve-media\" accept\n\t\toifname \"ve-media\" drop\n"
	if !strings.Contains(rulesB, wantBIn) {
		t.Errorf("B's forward chain does not accept A before drop:\n%s", rulesB)
	}
	if strings.Contains(rulesB, "ip daddr 10.99.0.2 accept") {
		t.Errorf("B unexpectedly opens outbound to A:\n%s", rulesB)
	}

	// Without links, neither stack opens to the other.
	plain, err := nftRuleset("arr", "10.99.0.0/24", nil, nil, false, linkRules{}, discoveryRules{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "10.99.1.2") || strings.Contains(plain, "return\n\t\tip saddr") {
		t.Errorf("unlinked stack has link rules:\n%s", plain)
	}
}

func TestHostsContent(t *testing.T) {
	t.Parallel()
	got, err := hostsContent("arr", "10.99.0.0/24", []linkPeer{
		{Name: "players", Addr: netip.MustParseAddr("10.99.2.2")},
		{Name: "media", Addr: netip.MustParseAddr("10.99.1.2")},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "127.0.0.1 localhost\n::1 localhost\n127.0.0.2 arr\n10.99.0.1 host\n10.99.1.2 media\n10.99.2.2 players\n"
	if got != want {
		t.Errorf("hosts =\n%s\nwant:\n%s", got, want)
	}
}

func TestNspawnArgsBindsNetDirAndTriggersRestart(t *testing.T) {
	t.Parallel()
	m := mustParse(t, immichManifest)
	args := nspawnArgs("immich", "/state/immich", "/profiles/immich", "/vars/immich", "", m, nil)
	wantBind := "--bind-ro=/state/immich/net:/run/homelab/net"
	if !slices.Contains(args, wantBind) {
		t.Errorf("nspawnArgs missing %s: %v", wantBind, args)
	}
	// A container booted before the net directory bind existed differs in sameBoot.
	old := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == wantBind })
	if sameBoot(old, args) {
		t.Error("sameBoot treated args without /run/homelab/net bind as equal")
	}
}

func TestBaseModuleOwnsHostsAndRefusesExtraHosts(t *testing.T) {
	t.Parallel()
	if !strings.Contains(BaseModule, `environment.etc.hosts.source = lib.mkForce "/run/homelab/net/hosts";`) {
		t.Errorf("stack-base.nix missing environment.etc.hosts.source:\n%s", BaseModule)
	}
	if !strings.Contains(BaseModule, `config.networking.extraHosts == ""`) {
		t.Errorf("stack-base.nix missing extraHosts assertion:\n%s", BaseModule)
	}
	files, err := (Wrapper{Name: "arr", Ref: "github:o/arr/r", NixpkgsRev: "0123456789abcdef0123456789abcdef01234567"}).Files()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(files[BaseModuleFile], "/run/homelab/net/hosts") {
		t.Error("wrapper base module missing hosts source")
	}
}

func TestAddRemoveLinksLifecycleAndTwoWay(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()

	// Add a second stack "media" and start immich so immich has a subnet and runs.
	mediaManifest := `{"version":"1.0","name":"media","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"media.example.com","port":8096}]},"health":{"units":["jellyfin.service"]}}`
	fs.set("mmmmmmm1", mediaManifest)
	if _, err := svc.Add(ctx, "github:o/media", "media"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "media", "mmmmmmm1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetAutostart(ctx, "media", false); err != nil {
		t.Fatal(err)
	}
	// Restore fs to immich's manifest for immich start.
	fs.set("aaaaaaa1", immichManifest)
	finished(t, svc, svc.Start)

	// Refusals.
	if _, err := svc.AddLink(ctx, "immich", StackLinkAdd{Target: "immich"}); problemCode(err) != "self_link" {
		t.Errorf("self-link: err = %v, want self_link", err)
	}
	if _, err := svc.AddLink(ctx, "immich", StackLinkAdd{Target: "nope"}); problemCode(err) != "unknown_target" {
		t.Errorf("unknown target: err = %v, want unknown_target", err)
	}
	if _, err := svc.AddLink(ctx, "nope", StackLinkAdd{Target: "media"}); problemCode(err) != "unknown_stack" {
		t.Errorf("unknown stack: err = %v, want unknown_stack", err)
	}
	if _, err := svc.RemoveLink(ctx, "immich", "media"); problemCode(err) != "link_not_found" {
		t.Errorf("remove missing link: err = %v, want link_not_found", err)
	}

	// Keep a variable beside the link to verify variables.age stays untouched.
	if _, err := svc.SetVariable(ctx, "immich", "TZ", StackVariableSet{Value: "UTC"}); err != nil {
		t.Fatal(err)
	}

	// Link immich -> media (one-way). While media is stopped, the link stays and is idle.
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	s, err := svc.AddLink(ctx, "immich", StackLinkAdd{Target: "media"})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Links) != 1 || s.Links[0].Target != "media" || s.Links[0].Direction != StackLinkOutbound || !s.Links[0].Idle || s.Links[0].IdleReasonCode != IdleReasonStackStopped {
		t.Errorf("links = %+v", s.Links)
	}
	if !slices.ContainsFunc(s.IdleGrants, func(g StackIdleGrant) bool {
		return g.Kind == StackGrantKindLink && g.Subject == "media" && g.ReasonCode == IdleReasonStackStopped
	}) {
		t.Errorf("idle grants = %+v", s.IdleGrants)
	}
	if v := varByName(t, s, "TZ"); v.Value != "UTC" {
		t.Errorf("TZ lost after AddLink: %+v", v)
	}

	// media sees immich as an inbound link and in ReachableFrom, without an idle grant warning on media.
	ms, err := svc.Get(ctx, "media")
	if err != nil {
		t.Fatal(err)
	}
	if len(ms.Links) != 1 || ms.Links[0].Target != "immich" || ms.Links[0].Direction != StackLinkInbound {
		t.Errorf("media links = %+v", ms.Links)
	}
	if len(ms.Network.ReachableFrom) != 1 || ms.Network.ReachableFrom[0].Stack != "immich" {
		t.Errorf("media reachable_from = %+v", ms.Network.ReachableFrom)
	}

	// When running, the link is active (not idle).
	h.mu.Lock()
	h.running = true
	h.mu.Unlock()
	s, err = svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Links) != 1 || s.Links[0].Idle {
		t.Errorf("running target should not be idle: %+v", s.Links)
	}

	// Allocate media's subnet and rewrite hosts + rules via refreshLinkedPeers.
	mediaSubnet, err := svc.ensureSubnet(ctx, "media")
	if err != nil {
		t.Fatal(err)
	}
	svc.refreshLinkedPeers(ctx, "media")
	hostsData, err := os.ReadFile(svc.hostsFile("immich"))
	if err != nil {
		t.Fatal(err)
	}
	wantLine := stackAddr(mediaSubnet) + " media\n"
	if !strings.Contains(string(hostsData), wantLine) {
		t.Errorf("immich hosts file missing %q:\n%s", wantLine, string(hostsData))
	}
	if !strings.Contains(string(hostsData), "10.99.0.1 host\n") {
		t.Errorf("immich hosts file missing host entry:\n%s", string(hostsData))
	}

	// Adding reverse one-way media -> immich upgrades the single record to two-way.
	ms, err = svc.AddLink(ctx, "media", StackLinkAdd{Target: "immich"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ms.Links) != 1 || ms.Links[0].Target != "immich" || ms.Links[0].Direction != StackLinkTwoWay {
		t.Errorf("media upgraded links = %+v", ms.Links)
	}
	s, err = svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Links) != 1 || s.Links[0].Target != "media" || s.Links[0].Direction != StackLinkTwoWay {
		t.Errorf("immich upgraded links = %+v", s.Links)
	}
	// Two-way writes both hosts files and opens both directions on the stack node.
	mediaHosts, err := os.ReadFile(svc.hostsFile("media"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mediaHosts), s.Address+" immich\n") {
		t.Errorf("media hosts file missing immich entry:\n%s", string(mediaHosts))
	}
	if recs, err := svc.loadLinkRecords(ctx); err != nil || len(recs) != 1 || recs[0].From != "immich" || recs[0].To != "media" || !recs[0].TwoWay {
		t.Errorf("canonical links.json records = %+v, err = %v", recs, err)
	}

	// Removing from the media side drops the shared record and cleans both hosts files.
	if _, err := svc.RemoveLink(ctx, "media", "immich"); err != nil {
		t.Fatal(err)
	}
	s, err = svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Links) != 0 {
		t.Errorf("immich still has links after RemoveLink from media: %+v", s.Links)
	}
	mediaHosts, err = os.ReadFile(svc.hostsFile("media"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mediaHosts), "immich\n") {
		t.Errorf("media hosts still has immich after RemoveLink:\n%s", string(mediaHosts))
	}

	// Re-add direct two-way link, then remove media stack: cascade drops link and cleans immich's hosts file.
	if _, err := svc.AddLink(ctx, "immich", StackLinkAdd{Target: "media", TwoWay: true}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	if err := svc.Remove(ctx, "media"); err != nil {
		t.Fatal(err)
	}
	s, err = svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Links) != 0 {
		t.Errorf("link to removed stack was not dropped: %+v", s.Links)
	}
	hostsData, err = os.ReadFile(svc.hostsFile("immich"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(hostsData), "media") {
		t.Errorf("removed stack still in immich hosts file:\n%s", string(hostsData))
	}
}

func TestLegacyVariablesLinkMigrationCollapsesMutualPairs(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newRuntime(t)
	ctx := context.Background()

	mediaManifest := `{"version":"1.0","name":"media","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"media.example.com","port":8096}]},"health":{"units":["jellyfin.service"]}}`
	fs.set("mmmmmmm1", mediaManifest)
	if _, err := svc.Add(ctx, "github:o/media", "media"); err != nil {
		t.Fatal(err)
	}
	notesManifest := `{"version":"1.0","name":"notes","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"notes.example.com","port":8080}]},"health":{"units":["notes.service"]}}`
	fs.set("nnnnnnn1", notesManifest)
	if _, err := svc.Add(ctx, "github:o/notes", "notes"); err != nil {
		t.Fatal(err)
	}

	// Seed legacy per-stack variables.age links: immich <-> media (mutual) and media -> notes (one-way).
	now := time.Now().UnixMilli()
	svc.varsMu.Lock()
	if err := svc.saveLinks("immich", []storedLink{{Target: "media", UpdatedAt: now}}); err != nil {
		svc.varsMu.Unlock()
		t.Fatal(err)
	}
	if err := svc.saveLinks("media", []storedLink{
		{Target: "immich", UpdatedAt: now + 100},
		{Target: "notes", UpdatedAt: now},
	}); err != nil {
		svc.varsMu.Unlock()
		t.Fatal(err)
	}
	svc.varsMu.Unlock()

	recs, err := svc.loadLinkRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("migrated records = %+v, want 2", recs)
	}
	if recs[0].From != "immich" || recs[0].To != "media" || !recs[0].TwoWay {
		t.Errorf("expected canonical two-way immich<->media, got %+v", recs[0])
	}
	if recs[1].From != "media" || recs[1].To != "notes" || recs[1].TwoWay {
		t.Errorf("expected one-way media->notes, got %+v", recs[1])
	}
	if _, err := os.Stat(svc.linksPath()); err != nil {
		t.Errorf("links.json was not written on migration: %v", err)
	}
}

func TestRestoreDropsLinksToMissingStacks(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()

	mediaManifest := `{"version":"1.0","name":"media","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"media.example.com","port":8096}]},"health":{"units":["jellyfin.service"]}}`
	fs.set("mmmmmmm1", mediaManifest)
	if _, err := svc.Add(ctx, "github:o/media", "media"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "media", "mmmmmmm1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetAutostart(ctx, "media", false); err != nil {
		t.Fatal(err)
	}
	fs.set("aaaaaaa1", immichManifest)
	finished(t, svc, svc.Start)

	// Store two links in immich's variables.age: one to media (will be in lock)
	// and one to ghost (not in lock).
	svc.varsMu.Lock()
	err := svc.saveLinks("immich", []storedLink{
		{Target: "media", UpdatedAt: time.Now().UnixMilli()},
		{Target: "ghost", UpdatedAt: time.Now().UnixMilli()},
	})
	svc.varsMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	l := readLockFile(t, svc)
	// Wipe DB as if restoring onto a fresh DB with existing state dir.
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	q := svc.st.Queries()
	for _, n := range []string{"immich", "media"} {
		_ = q.DeleteStackGenerations(ctx, n)
		_, _ = q.DeleteStack(ctx, n)
	}

	res, err := svc.Restore(ctx, l, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.DroppedLinks["immich"], []string{"ghost"}) {
		t.Errorf("dropped_links = %+v, want immich:[ghost]", res.DroppedLinks)
	}
	// Wait for any restored stack start operations to finish before test cleanup.
	for _, n := range []string{"immich", "media"} {
		svc.mu.Lock()
		o := svc.ops[n]
		svc.mu.Unlock()
		if o != nil {
			select {
			case <-o.done:
			case <-time.After(10 * time.Second):
				t.Fatalf("start %s did not finish; phase %q", n, o.phase)
			}
		}
	}
	after, err := svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Links) != 1 || after.Links[0].Target != "media" {
		t.Errorf("restored links = %+v, want only media", after.Links)
	}
}

func TestNetworkView(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newRuntime(t)
	ctx := context.Background()
	svc.SetHostValues("example.com", "https://dash.example.com", Nets{LAN: []string{"192.168.1.0/24"}})

	// Install a stack with route, host egress, LAN egress, VPN (idle) egress,
	// custom egress, LAN port grant, and API grant.
	richManifest := `{
		"version": "1.0",
		"name": "immich",
		"nixpkgs": "nixos-unstable",
		"grants": {
			"routes": [{"host": "photos.example.com", "port": 2283}],
			"egress": [
				{"to": "host", "port": 25, "proto": "tcp"},
				{"to": "$LAN_HOST", "port": 1883, "proto": "tcp"},
				{"to": "$VPN_HOST", "port": 53, "proto": "udp"},
				{"to": "203.0.113.10/32", "port": 8443, "proto": "tcp"}
			],
			"ports": [
				{"port": 32400, "stack_port": 32400, "proto": "tcp", "from": ["lan"]}
			],
			"api": ["read"]
		},
		"variables": [
			{"name": "LAN_HOST", "kind": "address", "description": "LAN device"},
			{"name": "VPN_HOST", "kind": "address", "description": "VPN device"}
		],
		"health": {"units": ["immich-server.service"]}
	}`
	release(t, svc, fs, "rrrrrrrr", richManifest)
	if _, err := svc.SetVariable(ctx, "immich", "LAN_HOST", StackVariableSet{Value: "192.168.1.50"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetVariable(ctx, "immich", "VPN_HOST", StackVariableSet{Value: "vpn"}); err != nil {
		t.Fatal(err)
	}
	finished(t, svc, svc.Start)

	// Add two more stacks: media (linked) and other (unlinked).
	otherManifest := `{"version":"1.0","name":"media","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"m.example.com","port":8096}]},"health":{"units":["m.service"]}}`
	fs.set("mmmmmmm1", otherManifest)
	if _, err := svc.Add(ctx, "github:o/media", "media"); err != nil {
		t.Fatal(err)
	}
	otherManifest2 := `{"version":"1.0","name":"notes","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"n.example.com","port":8080}]},"health":{"units":["n.service"]}}`
	fs.set("nnnnnnn1", otherManifest2)
	if _, err := svc.Add(ctx, "github:o/notes", "notes"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddLink(ctx, "immich", StackLinkAdd{Target: "media"}); err != nil {
		t.Fatal(err)
	}

	s, err := svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	net := s.Network
	if net.Address != "10.99.0.2" || net.Gateway != "10.99.0.1" {
		t.Errorf("address/gateway = %q / %q", net.Address, net.Gateway)
	}
	if net.OtherStacks != 1 {
		t.Errorf("other_stacks = %d, want 1", net.OtherStacks)
	}

	findNode := func(id string) *StackNetworkNode {
		for i := range net.Nodes {
			if net.Nodes[i].ID == id {
				return &net.Nodes[i]
			}
		}
		return nil
	}

	if n := findNode("internet"); n == nil || len(n.Outbound) != 1 || n.Outbound[0].Source != NetworkSourceBuiltin {
		t.Errorf("internet node = %+v", n)
	}
	if n := findNode("reverse_proxy"); n == nil || len(n.Inbound) != 1 || n.Inbound[0].Hostname != "photos.example.com" || len(n.Outbound) != 1 {
		t.Errorf("reverse_proxy node = %+v", n)
	}
	if n := findNode("host"); n == nil || len(n.Outbound) != 2 {
		t.Errorf("host node (want API + port 25) = %+v", n)
	}
	if n := findNode("lan"); n == nil || len(n.Outbound) != 1 || n.Outbound[0].Port != 1883 || len(n.Inbound) != 1 || n.Inbound[0].Port != 32400 {
		t.Errorf("lan node = %+v", n)
	}
	if n := findNode("vpn"); n == nil || n.Active || len(n.Outbound) != 1 || !n.Outbound[0].Idle {
		t.Errorf("vpn node (want idle egress) = %+v", n)
	}
	if n := findNode("custom"); n == nil || len(n.Outbound) != 1 || n.Outbound[0].Port != 8443 {
		t.Errorf("custom node = %+v", n)
	}
	if n := findNode("stack:media"); n == nil || len(n.Outbound) != 1 || n.Outbound[0].Source != NetworkSourceAdded {
		t.Errorf("stack:media node = %+v", n)
	}
	if n := findNode("other_stacks"); n == nil || n.Label != "1 other stack" {
		t.Errorf("other_stacks node = %+v", n)
	}
}

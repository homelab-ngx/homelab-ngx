package stacks

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
)

func TestNftRulesetWithAddedEgress(t *testing.T) {
	t.Parallel()
	nets := Nets{
		LAN:     []string{"192.168.1.0/24"},
		VPN:     "", // VPN is off -> idle
		Tailnet: true,
	}
	added := []storedEgress{
		{To: "192.168.1.20", Port: 445, Proto: "tcp"},
		{To: "lan", Port: 8000, PortEnd: 8100, Proto: "udp"},
		{To: "host", Port: 25, Proto: "tcp"},
		{To: "host", Port: 9000, PortEnd: 9010, Proto: "tcp"},
		{To: "vpn", Port: 5432, Proto: "tcp"},
		{To: "tailnet", Port: 8443, Proto: "tcp"},
	}

	resolved := concreteAddedEgress(added, nets)
	rules, err := nftRuleset("arr", "10.99.0.0/24", resolved, nil, false, linkRules{}, discoveryRules{})
	if err != nil {
		t.Fatal(err)
	}

	inputSection, rest, ok := strings.Cut(rules, "chain forward {")
	if !ok {
		t.Fatalf("missing forward chain:\n%s", rules)
	}
	forwardSection, _, _ := strings.Cut(rest, "chain postrouting {")

	// Single IPv4 address -> /32 in both input and forward.
	wantSingle := "ip daddr 192.168.1.20/32 tcp dport 445 accept"
	if !strings.Contains(inputSection, wantSingle) || !strings.Contains(forwardSection, wantSingle) {
		t.Errorf("missing single-port rule %q:\n%s", wantSingle, rules)
	}

	// Port range to lan -> resolved LAN CIDR with dport 8000-8100 in both input and forward.
	wantRange := "ip daddr 192.168.1.0/24 udp dport 8000-8100 accept"
	if !strings.Contains(inputSection, wantRange) || !strings.Contains(forwardSection, wantRange) {
		t.Errorf("missing port-range rule %q:\n%s", wantRange, rules)
	}

	// Host rules go to input only, never forward.
	for _, wantHost := range []string{"tcp dport 25 accept", "tcp dport 9000-9010 accept"} {
		if !strings.Contains(inputSection, wantHost) {
			t.Errorf("input chain missing %q:\n%s", wantHost, inputSection)
		}
		if strings.Contains(forwardSection, wantHost) {
			t.Errorf("forward chain unexpectedly has host rule %q:\n%s", wantHost, forwardSection)
		}
	}

	// Tailnet is on -> 100.64.0.0/10.
	wantTailnet := "ip daddr 100.64.0.0/10 tcp dport 8443 accept"
	if !strings.Contains(forwardSection, wantTailnet) {
		t.Errorf("forward chain missing tailnet rule %q:\n%s", wantTailnet, forwardSection)
	}

	// VPN is off -> port 5432 must not appear anywhere.
	if strings.Contains(rules, "5432") {
		t.Errorf("idle vpn egress unexpectedly emitted a rule:\n%s", rules)
	}
}

func TestSetEgressValidationRefusals(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newRuntime(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", immichManifest)
	finished(t, svc, svc.Start)

	if _, err := svc.SetEgress(ctx, "nope", StackEgressSet{}); problemCode(err) != "unknown_stack" {
		t.Errorf("unknown stack: err = %v, want unknown_stack", err)
	}

	badCases := []struct {
		name  string
		entry StackEgressIn
	}{
		{"empty to", StackEgressIn{To: "", Port: 80, Proto: "tcp"}},
		{"slash zero", StackEgressIn{To: "0.0.0.0/0", Port: 80, Proto: "tcp"}},
		{"ipv6 addr", StackEgressIn{To: "::1", Port: 80, Proto: "tcp"}},
		{"ipv6 cidr", StackEgressIn{To: "fe80::/10", Port: 80, Proto: "tcp"}},
		{"unknown word", StackEgressIn{To: "internet", Port: 80, Proto: "tcp"}},
		{"port zero (no all-ports)", StackEgressIn{To: "lan", Port: 0, Proto: "tcp"}},
		{"port too high", StackEgressIn{To: "lan", Port: 70000, Proto: "tcp"}},
		{"port_end before port", StackEgressIn{To: "lan", Port: 8100, PortEnd: 8000, Proto: "tcp"}},
		{"port_end too high", StackEgressIn{To: "lan", Port: 8000, PortEnd: 70000, Proto: "tcp"}},
		{"bad proto", StackEgressIn{To: "lan", Port: 80, Proto: "icmp"}},
	}
	for _, tc := range badCases {
		_, err := svc.SetEgress(ctx, "immich", StackEgressSet{Egress: []StackEgressIn{tc.entry}})
		if problemCode(err) != "invalid_egress" {
			t.Errorf("%s: err = %v, want invalid_egress", tc.name, err)
		}
	}

	tooMany := make([]StackEgressIn, maxAddedEgress+1)
	for i := range tooMany {
		tooMany[i] = StackEgressIn{To: "lan", Port: 1000 + i, Proto: "tcp"}
	}
	if _, err := svc.SetEgress(ctx, "immich", StackEgressSet{Egress: tooMany}); problemCode(err) != "too_many_egress" {
		t.Errorf("too many: err = %v, want too_many_egress", err)
	}
}

func TestSetEgressNetworkViewAndIdleAndRestore(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	var nftMu sync.Mutex
	var lastNFT string
	h.On("nft", "-f").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		b, _ := io.ReadAll(c.Stdin)
		nftMu.Lock()
		lastNFT = string(b)
		nftMu.Unlock()
		return cmdrunner.Result{}, nil
	})
	ctx := context.Background()
	svc.SetHostValues("example.com", "", Nets{LAN: []string{"192.168.1.0/24"}, VPN: "", Tailnet: false})
	fs.set("aaaaaaa1", immichManifest)
	finished(t, svc, svc.Start)

	// Keep a variable beside added egress to verify variables.age preserves both.
	if _, err := svc.SetVariable(ctx, "immich", "TZ", StackVariableSet{Value: "UTC"}); err != nil {
		t.Fatal(err)
	}

	s, err := svc.SetEgress(ctx, "immich", StackEgressSet{
		Egress: []StackEgressIn{
			{To: "host", Port: 25, Proto: "tcp"},
			{To: "lan", Port: 8000, PortEnd: 8100, Proto: "udp"},
			{To: "192.168.1.50", Port: 445, PortEnd: 445, Proto: "tcp"}, // equal port_end normalized to 0
			{To: "10.20.30.40", Port: 9100, Proto: "tcp"},
			{To: "vpn", Port: 5432, Proto: "tcp"}, // VPN off -> idle
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.AddedEgress) != 5 {
		t.Fatalf("added_egress len = %d, want 5: %+v", len(s.AddedEgress), s.AddedEgress)
	}
	if v := varByName(t, s, "TZ"); v.Value != "UTC" {
		t.Errorf("TZ lost after SetEgress: %+v", v)
	}

	// Verify equal port_end was normalized to 0.
	var foundNAS bool
	for _, e := range s.AddedEgress {
		if e.To == "192.168.1.50" {
			foundNAS = true
			if e.PortEnd != 0 {
				t.Errorf("192.168.1.50 PortEnd = %d, want 0", e.PortEnd)
			}
		}
	}
	if !foundNAS {
		t.Errorf("missing 192.168.1.50 in %+v", s.AddedEgress)
	}

	// Verify idle VPN entry is reported in AddedEgress and IdleGrants.
	if !slices.ContainsFunc(s.AddedEgress, func(e StackEgress) bool {
		return e.To == "vpn" && e.Idle && e.IdleReasonCode == IdleReasonVPNOff
	}) {
		t.Errorf("expected idle vpn entry in AddedEgress: %+v", s.AddedEgress)
	}
	if !slices.ContainsFunc(s.IdleGrants, func(g StackIdleGrant) bool {
		return g.Kind == StackGrantKindEgress && g.Subject == "vpn" && slices.Contains(g.Fields, StackGrantField{Name: "port", Value: "5432/tcp"}) && g.ReasonCode == IdleReasonVPNOff
	}) {
		t.Errorf("expected idle vpn entry in IdleGrants: %+v", s.IdleGrants)
	}

	// Verify network view marks added egress paths with Source == added.
	findNode := func(kind StackNetworkKind) *StackNetworkNode {
		for i := range s.Network.Nodes {
			if s.Network.Nodes[i].Kind == kind {
				return &s.Network.Nodes[i]
			}
		}
		return nil
	}
	hostNode := findNode(NetworkHost)
	if hostNode == nil || !slices.ContainsFunc(hostNode.Outbound, func(p StackNetworkPath) bool {
		return p.Port == 25 && p.Protocol == "tcp" && p.Source == NetworkSourceAdded
	}) {
		t.Errorf("host node missing added 25/tcp: %+v", hostNode)
	}
	lanNode := findNode(NetworkLAN)
	if lanNode == nil || !slices.ContainsFunc(lanNode.Outbound, func(p StackNetworkPath) bool {
		return p.Port == 8000 && p.PortEnd == 8100 && p.Protocol == "udp" && p.Source == NetworkSourceAdded
	}) {
		t.Errorf("lan node missing added 8000-8100/udp: %+v", lanNode)
	}
	vpnNode := findNode(NetworkVPN)
	if vpnNode == nil || !slices.ContainsFunc(vpnNode.Outbound, func(p StackNetworkPath) bool {
		return p.Port == 5432 && p.Source == NetworkSourceAdded && p.Idle && p.IdleReasonCode == IdleReasonVPNOff
	}) {
		t.Errorf("vpn node missing idle added 5432/tcp: %+v", vpnNode)
	}
	customNode := findNode(NetworkCustom)
	if customNode == nil || !slices.ContainsFunc(customNode.Outbound, func(p StackNetworkPath) bool {
		return p.Port == 9100 && p.Source == NetworkSourceAdded
	}) {
		t.Errorf("custom node missing added 10.20.30.40 9100/tcp: %+v", customNode)
	}

	// Verify live nft reload included the added egress rules.
	nftMu.Lock()
	gotNFT := lastNFT
	nftMu.Unlock()
	if !strings.Contains(gotNFT, "ip daddr 192.168.1.0/24 udp dport 8000-8100 accept") {
		t.Errorf("last nft rules missing added range:\n%s", gotNFT)
	}

	// Verify restore keeps added egress (variables.age survives DB wipe + restore).
	lock, err := svc.CurrentLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.st.Queries().DeleteStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Restore(ctx, lock, "", []string{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.Restored, "immich") {
		t.Fatalf("immich not restored: %+v", res)
	}
	restored, err := svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if len(restored.AddedEgress) != 5 {
		t.Errorf("added_egress after restore = %+v, want 5 entries", restored.AddedEgress)
	}
}

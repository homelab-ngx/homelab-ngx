package stacks

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
)

// Added egress lets the operator open outbound destinations on top of a
// stack's manifest without forking the stack: a destination (lan, vpn,
// tailnet, host, an IPv4 address or a CIDR), one port or a port range, and
// tcp or udp. There is no all-ports option and no added inbound. Entries are
// stored in variables.age alongside variables, added folders and links, need
// no approval, and reload the stack's nftables table live without a restart.

// maxAddedEgress bounds a stack's operator-added egress entries.
const maxAddedEgress = 64

// ParseEgressTo validates and canonicalizes an added egress destination:
// "host", "lan", "vpn", "tailnet", an IPv4 address, or a non-/0 IPv4 CIDR.
func ParseEgressTo(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", fmt.Errorf("destination is required (lan, vpn, tailnet, host, an IPv4 address or a CIDR)")
	}
	if v == EgressHost {
		return EgressHost, nil
	}
	if _, ok := (Nets{}).Word(v); ok {
		return v, nil
	}
	if a, err := netip.ParseAddr(v); err == nil {
		if !a.Is4() {
			return "", fmt.Errorf("%q is not IPv4", raw)
		}
		return a.String(), nil
	}
	if p, err := netip.ParsePrefix(v); err == nil {
		if !p.Addr().Is4() {
			return "", fmt.Errorf("%q is not IPv4", raw)
		}
		if p.Bits() == 0 {
			return "", fmt.Errorf("%q covers every address", raw)
		}
		return p.Masked().String(), nil
	}
	return "", fmt.Errorf("%q must be lan, vpn, tailnet, host, an IPv4 address or a CIDR", raw)
}

// ParseEgressPortSpec parses "<port>[-<port>][/proto]" into port, portEnd
// (0 for a single port) and proto ("tcp" when omitted).
func ParseEgressPortSpec(raw string) (port, portEnd int, proto string, err error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0, 0, "", fmt.Errorf("port is required (e.g. 8080/tcp or 8000-8100/udp)")
	}
	proto = "tcp"
	if p, pr, ok := strings.Cut(s, "/"); ok {
		s = p
		if pr != "tcp" && pr != "udp" {
			return 0, 0, "", fmt.Errorf("protocol %q must be tcp or udp", pr)
		}
		proto = pr
	}
	if lo, hi, ok := strings.Cut(s, "-"); ok {
		p1, err := strconv.Atoi(lo)
		if err != nil {
			return 0, 0, "", fmt.Errorf("%q is not a valid port range", raw)
		}
		p2, err := strconv.Atoi(hi)
		if err != nil {
			return 0, 0, "", fmt.Errorf("%q is not a valid port range", raw)
		}
		if err := validateEgressPorts(p1, p2); err != nil {
			return 0, 0, "", err
		}
		if p1 == p2 {
			return p1, 0, proto, nil
		}
		return p1, p2, proto, nil
	}
	p1, err := strconv.Atoi(s)
	if err != nil {
		return 0, 0, "", fmt.Errorf("%q is not a valid port", raw)
	}
	if err := validPort(p1); err != nil {
		return 0, 0, "", err
	}
	return p1, 0, proto, nil
}

func validateEgressPorts(port, portEnd int) error {
	if err := validPort(port); err != nil {
		return err
	}
	if portEnd == 0 {
		return nil
	}
	if err := validPort(portEnd); err != nil {
		return err
	}
	if portEnd < port {
		return fmt.Errorf("port range %d-%d has end before start", port, portEnd)
	}
	return nil
}

// FormatPortSpec formats a port or port range with its protocol, e.g.
// "8080/tcp" or "8000-8100/udp".
func FormatPortSpec(port, portEnd int, proto string) string {
	if portEnd > port {
		return fmt.Sprintf("%d-%d/%s", port, portEnd, proto)
	}
	return fmt.Sprintf("%d/%s", port, proto)
}

func egressCIDR(to string) string {
	if a, err := netip.ParseAddr(to); err == nil {
		return netip.PrefixFrom(a, a.BitLen()).String()
	}
	if p, err := netip.ParsePrefix(to); err == nil {
		return p.Masked().String()
	}
	return to
}

// SetEgress replaces the stack's added egress entries and reloads its
// nftables table live without a restart.
func (s *Service) SetEgress(ctx context.Context, name string, in StackEgressSet) (Stack, error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	if len(in.Egress) > maxAddedEgress {
		return Stack{}, httpx.Unprocessable("too_many_egress", "a stack takes at most %d added outbound access entries", maxAddedEgress)
	}

	type key struct {
		to      string
		port    int
		portEnd int
		proto   string
	}
	now := s.now().UnixMilli()
	seen := map[key]bool{}
	out := make([]storedEgress, 0, len(in.Egress))
	for i, e := range in.Egress {
		to, err := ParseEgressTo(e.To)
		if err != nil {
			return Stack{}, httpx.Unprocessable("invalid_egress", "egress[%d].to: %v", i, err)
		}
		if err := validateEgressPorts(e.Port, e.PortEnd); err != nil {
			return Stack{}, httpx.Unprocessable("invalid_egress", "egress[%d].port: %v", i, err)
		}
		portEnd := e.PortEnd
		if portEnd == e.Port {
			portEnd = 0
		}
		proto := strings.ToLower(strings.TrimSpace(string(e.Proto)))
		if proto == "" {
			proto = "tcp"
		}
		if proto != "tcp" && proto != "udp" {
			return Stack{}, httpx.Unprocessable("invalid_egress", "egress[%d].proto: %q must be tcp or udp", i, e.Proto)
		}
		k := key{to: to, port: e.Port, portEnd: portEnd, proto: proto}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, storedEgress{
			To:        to,
			Port:      e.Port,
			PortEnd:   portEnd,
			Proto:     proto,
			UpdatedAt: now,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].To != out[j].To {
			return out[i].To < out[j].To
		}
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		if out[i].PortEnd != out[j].PortEnd {
			return out[i].PortEnd < out[j].PortEnd
		}
		return out[i].Proto < out[j].Proto
	})

	err = func() error {
		s.varsMu.Lock()
		defer s.varsMu.Unlock()
		vf, err := s.loadVarsFile(name)
		if err != nil {
			return varsUnreadable(name, err)
		}
		for i, cur := range out { // an unchanged entry keeps its time
			for _, was := range vf.Egress {
				if was.To == cur.To && was.Port == cur.Port && was.PortEnd == cur.PortEnd && was.Proto == cur.Proto {
					out[i].UpdatedAt = was.UpdatedAt
					break
				}
			}
		}
		vf.Egress = out
		if err := s.saveVarsFile(name, vf); err != nil {
			return fmt.Errorf("storing the added egress: %w", err)
		}
		return nil
	}()
	if err != nil {
		return Stack{}, err
	}

	s.netMu.Lock()
	err = s.refreshNetLocked(ctx, r.Name, false)
	s.netMu.Unlock()
	if err != nil {
		return Stack{}, err
	}

	specs := make([]string, len(out))
	for i, e := range out {
		specs[i] = fmt.Sprintf("%s %s", e.To, FormatPortSpec(e.Port, e.PortEnd, e.Proto))
	}
	s.log.Info("stack egress set", "stack", name, "egress", specs)
	return s.Get(ctx, name)
}

// concreteAddedEgress resolves operator-added egress entries against the
// host's current networks into concrete Egress rules for nftRuleset.
func concreteAddedEgress(added []storedEgress, nets Nets) []Egress {
	if len(added) == 0 {
		return nil
	}
	out := make([]Egress, 0, len(added))
	add := func(e Egress) {
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	for _, e := range added {
		if e.To == EgressHost {
			add(Egress{To: EgressHost, Port: e.Port, PortEnd: e.PortEnd, Proto: e.Proto})
			continue
		}
		if cidrs, ok := nets.Word(e.To); ok {
			for _, c := range cidrs {
				add(Egress{To: c, Port: e.Port, PortEnd: e.PortEnd, Proto: e.Proto})
			}
			continue
		}
		add(Egress{To: egressCIDR(e.To), Port: e.Port, PortEnd: e.PortEnd, Proto: e.Proto})
	}
	return out
}

// addedEgressView builds the API view of a stack's added egress entries.
func addedEgressView(added []storedEgress, gw string, nets Nets) []StackEgress {
	out := make([]StackEgress, 0, len(added))
	for _, e := range added {
		v := StackEgress{
			To:        e.To,
			Port:      e.Port,
			PortEnd:   e.PortEnd,
			Proto:     StackEgressProto(e.Proto),
			UpdatedAt: time.UnixMilli(e.UpdatedAt),
		}
		switch {
		case e.To == EgressHost:
			v.Addresses = nonEmptySlice(gw)
		default:
			if cidrs, ok := nets.Word(e.To); ok {
				if len(cidrs) == 0 {
					v.Idle = true
					v.IdleReasonCode = nets.whyCode(e.To)
				} else {
					v.Addresses = cidrs
				}
			} else {
				v.Addresses = []string{egressCIDR(e.To)}
			}
		}
		out = append(out, v)
	}
	return out
}

package stacks

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
)

// Port forwards a port on the host's own addresses to a port in the stack,
// for clients in From only: CIDRs, "lan" (the host's LAN) and $NAME (an
// address variable). It is for protocols Caddy cannot carry, such as Plex's
// direct connections or RTSP.
type Port struct {
	Port   int
	To     int
	Proto  string
	From   []string
	Reason string
}

type v1Port struct {
	Port      int      `json:"port"`
	StackPort int      `json:"stack_port,omitempty"`
	Proto     string   `json:"proto,omitempty"`
	From      []string `json:"from"`
	Reason    string   `json:"reason,omitempty"`
}

// portDenied are host ports a stack may not take over: SSH and Caddy's
// HTTP and HTTPS. Port 53 is allowed because systemd-resolved listens on
// loopback only (127.0.0.53/54) and prerouting DNAT skips loopback.
var portDenied = map[int]bool{22: true, 80: true, 443: true}

var loopbackV4 = netip.MustParsePrefix("127.0.0.0/8")

func (p Port) GrantKind() StackGrantKind { return GrantPort }
func (p Port) GrantKey() string          { return fmt.Sprintf("port:%d/%s", p.Port, p.Proto) }
func (p Port) GrantSubject() string      { return fmt.Sprintf("%d/%s", p.Port, p.Proto) }
func (p Port) GrantReason() string       { return p.Reason }

func (p Port) GrantFields() []GrantField {
	from := make([]string, len(p.From))
	for i, c := range p.From {
		from[i] = addrValue(c)
	}
	return []GrantField{
		{Name: GrantFieldFrom, Value: strings.Join(from, ", ")},
		{Name: GrantFieldStackPort, Value: fmt.Sprintf("%d", p.To)},
	}
}

// CoveredBy reports whether approved already covers p: the same host port,
// protocol and target, and every client range of p inside one the operator
// approved.
func (p Port) CoveredBy(approved GrantEntry) bool {
	o, ok := approved.(Port)
	if !ok || o.Port != p.Port || o.Proto != p.Proto || o.To != p.To {
		return false
	}
	for _, c := range p.From {
		if !prefixCovered(o.From, c) {
			return false
		}
	}
	return true
}

func (p Port) EqualGrant(other GrantEntry) bool {
	o, ok := other.(Port)
	return ok && p.Port == o.Port && p.To == o.To && p.Proto == o.Proto && slices.Equal(p.From, o.From)
}

func prefixCovered(ranges []string, c string) bool {
	if _, ok := varRef(c); ok || c == FromLAN {
		return slices.Contains(ranges, c)
	}
	cp, err := netip.ParsePrefix(c)
	if err != nil {
		return false
	}
	for _, r := range ranges {
		rp, err := netip.ParsePrefix(r)
		if err == nil && rp.Bits() <= cp.Bits() && rp.Contains(cp.Addr()) {
			return true
		}
	}
	return false
}

func init() {
	registerGrantKind(grantKindSpec{
		Kind:        GrantPort,
		Order:       50,
		FormatOrder: 20,
		JSONKey:     "ports",
		FieldNames:  []StackGrantFieldName{GrantFieldFrom, GrantFieldStackPort},
		WireType:    reflect.TypeOf(v1Port{}),
		SchemaType:  "array",
		SchemaChecks: []schemaPropCheck{
			{Property: "port", NotIntEnum: sortedInts(portDenied)},
			{Property: "proto", Enum: validProtos},
			{Property: "reason", MaxLength: maxGrantReason},
		},
		Decode: func(raw json.RawMessage, _ string) ([]GrantEntry, error) {
			var list []v1Port
			if err := decodeGrant(raw, &list); err != nil {
				return nil, err
			}
			out := make([]GrantEntry, len(list))
			for i, p := range list {
				to := p.StackPort
				if to == 0 {
					to = p.Port
				}
				proto := p.Proto
				if proto == "" {
					proto = "tcp"
				}
				from := slices.Clone(p.From)
				if from == nil {
					from = []string{}
				}
				for j, c := range from {
					if pr, err := netip.ParsePrefix(c); err == nil {
						from[j] = pr.Masked().String()
					}
				}
				out[i] = Port{Port: p.Port, To: to, Proto: proto, From: from, Reason: p.Reason}
			}
			return out, nil
		},
		Validate: func(entries []GrantEntry, m Manifest, _ string) error {
			type portKey struct {
				port  int
				proto string
			}
			seenPort := map[portKey]bool{}
			for i, ent := range entries {
				p := ent.(Port)
				f := fmt.Sprintf("grants.ports[%d]", i)
				if err := validPort(p.Port); err != nil {
					return fmt.Errorf("%s.port: %w", f, err)
				}
				if portDenied[p.Port] {
					return fmt.Errorf("%s.port: %d belongs to the host", f, p.Port)
				}
				if err := validPort(p.To); err != nil {
					return fmt.Errorf("%s.stack_port: %w", f, err)
				}
				if !slices.Contains(validProtos, p.Proto) {
					return fmt.Errorf("%s.proto: %q must be tcp or udp", f, p.Proto)
				}
				k := portKey{p.Port, p.Proto}
				if seenPort[k] {
					return fmt.Errorf("%s: %d/%s is listed twice", f, p.Port, p.Proto)
				}
				seenPort[k] = true
				if len(p.From) == 0 {
					return fmt.Errorf("%s.from: name the clients, such as 192.168.1.0/24", f)
				}
				for j, c := range p.From {
					if c == FromLAN {
						continue
					}
					if n, ok := varRef(c); ok {
						if err := m.addressVar(n); err != nil {
							return fmt.Errorf("%s.from[%d]: %w", f, j, err)
						}
						continue
					}
					if slices.Contains(p.From[:j], c) {
						return fmt.Errorf("%s.from[%d]: %q is listed twice", f, j, c)
					}
					pr, err := netip.ParsePrefix(c)
					if err != nil || !pr.Addr().Is4() {
						return fmt.Errorf("%s.from[%d]: %q must be an IPv4 CIDR such as 192.168.1.0/24", f, j, c)
					}
					if pr.Bits() == 0 {
						return fmt.Errorf("%s.from[%d]: %q covers every address", f, j, c)
					}
					if pr.Overlaps(loopbackV4) {
						return fmt.Errorf("%s.from[%d]: %q overlaps loopback (127.0.0.0/8)", f, j, c)
					}
				}
				if err := validGrantReason(f, p.Reason); err != nil {
					return err
				}
			}
			return nil
		},
		Encode: func(entries []GrantEntry) (json.RawMessage, bool, error) {
			if len(entries) == 0 {
				return nil, false, nil
			}
			out := make([]v1Port, len(entries))
			for i, ent := range entries {
				p := ent.(Port)
				sp := p.To
				if sp == p.Port {
					sp = 0
				}
				proto := p.Proto
				if proto == "tcp" {
					proto = ""
				}
				out[i] = v1Port{Port: p.Port, StackPort: sp, Proto: proto, From: slices.Clone(p.From), Reason: p.Reason}
			}
			return marshalGrantJSON(out)
		},
		Format: func(entries []GrantEntry) (jsonNode, bool) {
			if len(entries) == 0 {
				return jsonNode{}, false
			}
			items := make([]jsonNode, len(entries))
			for i, ent := range entries {
				p := ent.(Port)
				fields := []jsonField{{key: "port", val: intNode(p.Port)}}
				if p.To != 0 && p.To != p.Port {
					fields = append(fields, jsonField{key: "stack_port", val: intNode(p.To)})
				}
				if p.Proto != "" && p.Proto != "tcp" {
					fields = append(fields, jsonField{key: "proto", val: strNode(p.Proto)})
				}
				fields = append(fields, jsonField{key: "from", val: strArrayNode(p.From)})
				if p.Reason != "" {
					fields = append(fields, jsonField{key: "reason", val: strNode(p.Reason)})
				}
				items[i] = objNode(fields...)
			}
			return arrayNode(items), true
		},
		MinMinor: func(entries []GrantEntry) int {
			for _, ent := range entries {
				if ent.(Port).Port == 53 {
					return 2
				}
			}
			return 0
		},
	})
}

package stacks

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
)

// Egress opens one destination beyond the default (the internet and Caddy
// on 443). To is "host", a CIDR, or $NAME, an address variable whose value
// the operator gives. PortEnd is internal-only (for operator-added egress
// port ranges) and is never read from a manifest.
type Egress struct {
	To      string
	Port    int
	PortEnd int
	Proto   string
	Reason  string
}

type v1Egress struct {
	To     string `json:"to"`
	Port   int    `json:"port"`
	Proto  string `json:"proto,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func (e Egress) GrantKind() StackGrantKind { return GrantEgress }
func (e Egress) GrantKey() string {
	return "egress:" + e.To + ":" + FormatPortSpec(e.Port, e.PortEnd, e.Proto)
}
func (e Egress) GrantSubject() string { return addrValue(e.To) }
func (e Egress) GrantReason() string  { return e.Reason }

func (e Egress) GrantFields() []GrantField {
	return []GrantField{{Name: GrantFieldPort, Value: FormatPortSpec(e.Port, e.PortEnd, e.Proto)}}
}

func (e Egress) CoveredBy(approved GrantEntry) bool {
	return e.EqualGrant(approved)
}

func (e Egress) EqualGrant(other GrantEntry) bool {
	o, ok := other.(Egress)
	return ok && e.To == o.To && e.Port == o.Port && e.PortEnd == o.PortEnd && e.Proto == o.Proto
}

func init() {
	registerGrantKind(grantKindSpec{
		Kind:        GrantEgress,
		Order:       40,
		FormatOrder: 30,
		JSONKey:     "egress",
		FieldNames:  []StackGrantFieldName{GrantFieldPort},
		WireType:    reflect.TypeOf(v1Egress{}),
		SchemaType:  "array",
		SchemaChecks: []schemaPropCheck{
			{Property: "proto", Enum: validProtos},
			{Property: "reason", MaxLength: maxGrantReason},
		},
		Decode: func(raw json.RawMessage, _ string) ([]GrantEntry, error) {
			var list []v1Egress
			if err := decodeStrict(raw, &list); err != nil {
				return nil, err
			}
			out := make([]GrantEntry, len(list))
			for i, e := range list {
				proto := e.Proto
				if proto == "" {
					proto = "tcp"
				}
				to := e.To
				if p, err := netip.ParsePrefix(to); err == nil {
					to = p.Masked().String()
				}
				out[i] = Egress{To: to, Port: e.Port, Proto: proto, Reason: e.Reason}
			}
			return out, nil
		},
		Validate: func(entries []GrantEntry, m Manifest, _ string) error {
			for i, ent := range entries {
				e := ent.(Egress)
				f := fmt.Sprintf("grants.egress[%d]", i)
				if n, ok := varRef(e.To); ok {
					if err := m.addressVar(n); err != nil {
						return fmt.Errorf("%s.to: %w", f, err)
					}
				} else if e.To != EgressHost {
					p, err := netip.ParsePrefix(e.To)
					if err != nil {
						return fmt.Errorf("%s.to: %q must be \"host\" or a CIDR such as 10.0.0.5/32", f, e.To)
					}
					if p.Bits() == 0 {
						return fmt.Errorf("%s.to: %q covers every address", f, e.To)
					}
				}
				if err := validPort(e.Port); err != nil {
					return fmt.Errorf("%s.port: %w", f, err)
				}
				if !slices.Contains(validProtos, e.Proto) {
					return fmt.Errorf("%s.proto: %q must be tcp or udp", f, e.Proto)
				}
				if err := validGrantReason(f, e.Reason); err != nil {
					return err
				}
			}
			return nil
		},
		Encode: func(entries []GrantEntry) (json.RawMessage, bool, error) {
			if len(entries) == 0 {
				return nil, false, nil
			}
			out := make([]v1Egress, len(entries))
			for i, ent := range entries {
				e := ent.(Egress)
				proto := e.Proto
				if proto == "tcp" {
					proto = ""
				}
				out[i] = v1Egress{To: e.To, Port: e.Port, Proto: proto, Reason: e.Reason}
			}
			return marshalGrantJSON(out)
		},
		Format: func(entries []GrantEntry) (jsonNode, bool) {
			if len(entries) == 0 {
				return jsonNode{}, false
			}
			items := make([]jsonNode, len(entries))
			for i, ent := range entries {
				e := ent.(Egress)
				fields := []jsonField{
					{key: "to", val: strNode(e.To)},
					{key: "port", val: intNode(e.Port)},
				}
				if e.Proto != "" && e.Proto != "tcp" {
					fields = append(fields, jsonField{key: "proto", val: strNode(e.Proto)})
				}
				if e.Reason != "" {
					fields = append(fields, jsonField{key: "reason", val: strNode(e.Reason)})
				}
				items[i] = objNode(fields...)
			}
			return arrayNode(items), true
		},
	})
}

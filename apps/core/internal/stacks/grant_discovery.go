package stacks

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"homelab-ngx.com/core/internal/mcast"
)

// Discovery is one way LAN devices find the stack. Port is a UDP port whose
// IPv4 broadcasts the host relays both ways between its LAN and the stack,
// for local discovery such as Syncthing's (21027). Protocol is a multicast
// discovery protocol (mcast.Protocols) the host tunnels to the stack's
// relay, which puts the host's LAN address in place of the stack's own
// (mcast.go). An entry has one or the other.
type Discovery struct {
	Port     int
	Protocol string
	Reason   string
}

type v1Discovery struct {
	Port     int    `json:"port,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// discoveryDenied are ports whose broadcasts are the host's own network:
// DNS and DHCP.
var discoveryDenied = map[int]bool{53: true, 67: true, 68: true}

func (d Discovery) GrantKind() StackGrantKind { return GrantDiscovery }
func (d Discovery) GrantReason() string       { return d.Reason }

func (d Discovery) GrantKey() string {
	if d.Protocol != "" {
		return "discovery:" + d.Protocol
	}
	return fmt.Sprintf("discovery:%d", d.Port)
}

func (d Discovery) GrantSubject() string {
	if _, ok := mcast.Protocols[d.Protocol]; ok {
		return d.Protocol
	}
	return fmt.Sprintf("%d/udp", d.Port)
}

func (d Discovery) GrantFields() []GrantField {
	if p, ok := mcast.Protocols[d.Protocol]; ok {
		mode := "searches, announcements"
		if p.Announces == nil {
			mode = "searches"
		}
		return []GrantField{
			{Name: GrantFieldGroup, Value: p.Group.String()},
			{Name: GrantFieldMode, Value: mode},
		}
	}
	return []GrantField{{Name: GrantFieldMode, Value: "broadcast"}}
}

func (d Discovery) CoveredBy(approved GrantEntry) bool {
	return d.EqualGrant(approved)
}

func (d Discovery) EqualGrant(other GrantEntry) bool {
	o, ok := other.(Discovery)
	return ok && d.Port == o.Port && d.Protocol == o.Protocol
}

func init() {
	registerGrantKind(grantKindSpec{
		Kind:        GrantDiscovery,
		Order:       60,
		FormatOrder: 40,
		JSONKey:     "discovery",
		FieldNames:  []StackGrantFieldName{GrantFieldGroup, GrantFieldMode},
		WireType:    reflect.TypeOf(v1Discovery{}),
		SchemaType:  "array",
		SchemaChecks: []schemaPropCheck{
			{Property: "port", NotIntEnum: sortedInts(discoveryDenied)},
			{Property: "protocol", Enum: mcast.ProtocolNames()},
			{Property: "reason", MaxLength: maxGrantReason},
		},
		Decode: func(raw json.RawMessage, _ string) ([]GrantEntry, error) {
			var list []v1Discovery
			if err := decodeStrict(raw, &list); err != nil {
				return nil, err
			}
			out := make([]GrantEntry, len(list))
			for i, d := range list {
				out[i] = Discovery{Port: d.Port, Protocol: d.Protocol, Reason: d.Reason}
			}
			return out, nil
		},
		Validate: func(entries []GrantEntry, _ Manifest, _ string) error {
			for i, ent := range entries {
				d := ent.(Discovery)
				f := fmt.Sprintf("grants.discovery[%d]", i)
				if d.Protocol != "" {
					if d.Port != 0 {
						return fmt.Errorf("%s: give a port or a protocol, not both", f)
					}
					if _, ok := mcast.Protocols[d.Protocol]; !ok {
						return fmt.Errorf("%s.protocol: %q is not one of %s", f, d.Protocol, strings.Join(mcast.ProtocolNames(), ", "))
					}
					if slices.ContainsFunc(entries[:i], func(o GrantEntry) bool { return o.(Discovery).Protocol == d.Protocol }) {
						return fmt.Errorf("%s.protocol: %s is listed twice", f, d.Protocol)
					}
				} else {
					if err := validPort(d.Port); err != nil {
						return fmt.Errorf("%s.port: %w", f, err)
					}
					if discoveryDenied[d.Port] {
						return fmt.Errorf("%s.port: %d belongs to the host", f, d.Port)
					}
					if slices.ContainsFunc(entries[:i], func(o GrantEntry) bool {
						od := o.(Discovery)
						return od.Protocol == "" && od.Port == d.Port
					}) {
						return fmt.Errorf("%s.port: %d is listed twice", f, d.Port)
					}
				}
				if err := validGrantReason(f, d.Reason); err != nil {
					return err
				}
			}
			return nil
		},
		Encode: func(entries []GrantEntry) (json.RawMessage, bool, error) {
			if len(entries) == 0 {
				return nil, false, nil
			}
			out := make([]v1Discovery, len(entries))
			for i, ent := range entries {
				d := ent.(Discovery)
				out[i] = v1Discovery{Port: d.Port, Protocol: d.Protocol, Reason: d.Reason}
			}
			return marshalGrantJSON(out)
		},
		Format: func(entries []GrantEntry) (jsonNode, bool) {
			if len(entries) == 0 {
				return jsonNode{}, false
			}
			items := make([]jsonNode, len(entries))
			for i, ent := range entries {
				d := ent.(Discovery)
				var fields []jsonField
				if d.Port != 0 {
					fields = append(fields, jsonField{key: "port", val: intNode(d.Port)})
				}
				if d.Protocol != "" {
					fields = append(fields, jsonField{key: "protocol", val: strNode(d.Protocol)})
				}
				if d.Reason != "" {
					fields = append(fields, jsonField{key: "reason", val: strNode(d.Reason)})
				}
				items[i] = objNode(fields...)
			}
			return arrayNode(items), true
		},
	})
}

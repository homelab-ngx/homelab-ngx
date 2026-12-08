package stacks

import (
	"encoding/json"
	"fmt"
	"reflect"
)

// Route publishes one hostname through Caddy to a port in the stack. Host
// may be a single label, which the host serves under its private domain
// (Host.Domain): "immich" is immich.<domain>.
type Route struct {
	Host string
	Port int
	// MaxBody raises Caddy's request body limit, e.g. "50GB". Empty keeps
	// the default.
	MaxBody string
	// Reason is why the stack asks for this route, as the manifest states it.
	Reason string
}

type v1Route struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	MaxBody string `json:"max_body,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func (r Route) GrantKind() StackGrantKind { return GrantRoute }
func (r Route) GrantKey() string          { return "route:" + r.Host }
func (r Route) GrantSubject() string      { return r.Host }
func (r Route) GrantReason() string       { return r.Reason }

func (r Route) GrantFields() []GrantField {
	fields := []GrantField{}
	if r.Port > 0 {
		fields = append(fields, GrantField{Name: GrantFieldPort, Value: fmt.Sprintf("%d", r.Port)})
	}
	if r.MaxBody != "" {
		fields = append(fields, GrantField{Name: GrantFieldMaxBody, Value: r.MaxBody})
	}
	return fields
}

func (r Route) CoveredBy(approved GrantEntry) bool {
	o, ok := approved.(Route)
	return ok && o.Host == r.Host
}

func (r Route) EqualGrant(other GrantEntry) bool {
	o, ok := other.(Route)
	return ok && r.Host == o.Host && r.Port == o.Port && r.MaxBody == o.MaxBody
}

func init() {
	registerGrantKind(grantKindSpec{
		Kind:        GrantRoute,
		Order:       10,
		FormatOrder: 10,
		JSONKey:     "routes",
		FieldNames:  []StackGrantFieldName{GrantFieldPort, GrantFieldMaxBody},
		WireType:    reflect.TypeOf(v1Route{}),
		SchemaType:  "array",
		SchemaChecks: []schemaPropCheck{
			{Property: "max_body", Pattern: maxBodyRE.String()},
			{Property: "reason", MaxLength: maxGrantReason},
		},
		Decode: func(raw json.RawMessage, domain string) ([]GrantEntry, error) {
			var list []v1Route
			if err := decodeStrict(raw, &list); err != nil {
				return nil, err
			}
			out := make([]GrantEntry, len(list))
			for i, r := range list {
				host := r.Host
				if domain != "" && IsLabel(host) {
					host += "." + domain
				}
				out[i] = Route{Host: host, Port: r.Port, MaxBody: r.MaxBody, Reason: r.Reason}
			}
			return out, nil
		},
		Validate: func(entries []GrantEntry, _ Manifest, _ string) error {
			seenHost := map[string]bool{}
			for i, e := range entries {
				r := e.(Route)
				f := fmt.Sprintf("grants.routes[%d]", i)
				if !IsLabel(r.Host) && (!hostRE.MatchString(r.Host) || len(r.Host) > 253) {
					return fmt.Errorf("%s.host: %q is not a lower-case label such as \"photos\" or a hostname", f, r.Host)
				}
				if seenHost[r.Host] {
					return fmt.Errorf("%s.host: %q is listed twice", f, r.Host)
				}
				seenHost[r.Host] = true
				if err := validPort(r.Port); err != nil {
					return fmt.Errorf("%s.port: %w", f, err)
				}
				if r.MaxBody != "" && !maxBodyRE.MatchString(r.MaxBody) {
					return fmt.Errorf("%s.max_body: %q must look like 500MB or 50GB", f, r.MaxBody)
				}
				if err := validGrantReason(f, r.Reason); err != nil {
					return err
				}
			}
			return nil
		},
		Encode: func(entries []GrantEntry) (json.RawMessage, bool, error) {
			if len(entries) == 0 {
				return nil, false, nil
			}
			out := make([]v1Route, len(entries))
			for i, e := range entries {
				r := e.(Route)
				out[i] = v1Route{Host: r.Host, Port: r.Port, MaxBody: r.MaxBody, Reason: r.Reason}
			}
			return marshalGrantJSON(out)
		},
		Format: func(entries []GrantEntry) (jsonNode, bool) {
			if len(entries) == 0 {
				return jsonNode{}, false
			}
			items := make([]jsonNode, len(entries))
			for i, e := range entries {
				r := e.(Route)
				fields := []jsonField{
					{key: "host", val: strNode(r.Host)},
					{key: "port", val: intNode(r.Port)},
				}
				if r.MaxBody != "" {
					fields = append(fields, jsonField{key: "max_body", val: strNode(r.MaxBody)})
				}
				if r.Reason != "" {
					fields = append(fields, jsonField{key: "reason", val: strNode(r.Reason)})
				}
				items[i] = objNode(fields...)
			}
			return arrayNode(items), true
		},
	})
}

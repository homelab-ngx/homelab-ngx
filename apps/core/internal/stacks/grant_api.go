package stacks

import (
	"encoding/json"
	"fmt"
	"slices"
)

// API scopes a manifest may ask for. They are the scopes of the same name
// the daemon registers its operations with.
const (
	// APIRead is every GET on the stack listener.
	APIRead = "read"
	// APIControl starts, stops and restarts stack units and stacks.
	APIControl = "control"
)

var apiScopes = []string{APIRead, APIControl}

// APIGrant is one daemon API scope the stack may call on the stack listener
// with its token.
type APIGrant struct {
	Scope string
}

func (a APIGrant) GrantKind() StackGrantKind { return GrantAPI }
func (a APIGrant) GrantKey() string          { return "api:" + a.Scope }
func (a APIGrant) GrantSubject() string      { return a.Scope }
func (a APIGrant) GrantFields() []GrantField { return []GrantField{} }
func (a APIGrant) GrantReason() string       { return "" }

func (a APIGrant) CoveredBy(approved GrantEntry) bool {
	return a.EqualGrant(approved)
}

func (a APIGrant) EqualGrant(other GrantEntry) bool {
	o, ok := other.(APIGrant)
	return ok && a.Scope == o.Scope
}

func init() {
	registerGrantKind(grantKindSpec{
		Kind:        GrantAPI,
		Order:       90,
		FormatOrder: 80,
		JSONKey:     "api",
		SchemaType:  "array",
		SchemaChecks: []schemaPropCheck{
			{ItemEnum: apiScopes},
		},
		Decode: func(raw json.RawMessage, _ string) ([]GrantEntry, error) {
			var list []string
			if err := decodeStrict(raw, &list); err != nil {
				return nil, err
			}
			out := make([]GrantEntry, len(list))
			for i, scope := range list {
				out[i] = APIGrant{Scope: scope}
			}
			return out, nil
		},
		Validate: func(entries []GrantEntry, _ Manifest, _ string) error {
			for i, ent := range entries {
				scope := ent.(APIGrant).Scope
				if !slices.Contains(apiScopes, scope) {
					return fmt.Errorf("grants.api[%d]: %q must be %q or %q", i, scope, APIRead, APIControl)
				}
				if slices.ContainsFunc(entries[:i], func(o GrantEntry) bool { return o.(APIGrant).Scope == scope }) {
					return fmt.Errorf("grants.api[%d]: %q is listed twice", i, scope)
				}
			}
			return nil
		},
		Encode: func(entries []GrantEntry) (json.RawMessage, bool, error) {
			if len(entries) == 0 {
				return nil, false, nil
			}
			out := make([]string, len(entries))
			for i, ent := range entries {
				out[i] = ent.(APIGrant).Scope
			}
			return marshalGrantJSON(out)
		},
		Format: func(entries []GrantEntry) (jsonNode, bool) {
			if len(entries) == 0 {
				return jsonNode{}, false
			}
			out := make([]string, len(entries))
			for i, ent := range entries {
				out[i] = ent.(APIGrant).Scope
			}
			return strArrayNode(out), true
		},
	})
}

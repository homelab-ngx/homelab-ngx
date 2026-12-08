package stacks

import "encoding/json"

// GPUGrant asks for the host's GPU devices (/dev/dri) and drivers inside the
// stack.
type GPUGrant struct{}

func (GPUGrant) GrantKind() StackGrantKind { return GrantGPU }
func (GPUGrant) GrantKey() string          { return "gpu" }
func (GPUGrant) GrantSubject() string      { return "/dev/dri" }
func (GPUGrant) GrantFields() []GrantField { return []GrantField{} }
func (GPUGrant) GrantReason() string       { return "" }

func (GPUGrant) CoveredBy(approved GrantEntry) bool {
	_, ok := approved.(GPUGrant)
	return ok
}

func (GPUGrant) EqualGrant(other GrantEntry) bool {
	_, ok := other.(GPUGrant)
	return ok
}

func init() {
	registerGrantKind(grantKindSpec{
		Kind:        GrantGPU,
		Order:       30,
		FormatOrder: 60,
		JSONKey:     "gpu",
		MayFail:     true,
		SchemaType:  "boolean",
		Decode: func(raw json.RawMessage, _ string) ([]GrantEntry, error) {
			var on bool
			if err := decodeStrict(raw, &on); err != nil {
				return nil, err
			}
			if !on {
				return nil, nil
			}
			return []GrantEntry{GPUGrant{}}, nil
		},
		Encode: func(entries []GrantEntry) (json.RawMessage, bool, error) {
			if len(entries) == 0 {
				return nil, false, nil
			}
			return marshalGrantJSON(true)
		},
		Format: func(entries []GrantEntry) (jsonNode, bool) {
			if len(entries) == 0 {
				return jsonNode{}, false
			}
			return boolNode(true), true
		},
	})
}

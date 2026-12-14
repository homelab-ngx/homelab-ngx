package stacks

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
		Decode:      boolGrantDecode(GPUGrant{}),
		Encode:      boolGrantEncode,
		Format:      boolGrantFormat,
	})
}

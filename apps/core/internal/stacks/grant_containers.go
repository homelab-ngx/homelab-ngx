package stacks

// ContainersGrant lets the stack run podman, which needs the bpf, add_key
// and keyctl system calls nspawn refuses by default.
type ContainersGrant struct{}

func (ContainersGrant) GrantKind() StackGrantKind { return GrantContainers }
func (ContainersGrant) GrantKey() string          { return "containers" }
func (ContainersGrant) GrantSubject() string      { return "podman" }
func (ContainersGrant) GrantReason() string       { return "" }

func (ContainersGrant) GrantFields() []GrantField {
	return []GrantField{{Name: GrantFieldSyscalls, Value: "bpf, add_key, keyctl"}}
}

func (ContainersGrant) CoveredBy(approved GrantEntry) bool {
	_, ok := approved.(ContainersGrant)
	return ok
}

func (ContainersGrant) EqualGrant(other GrantEntry) bool {
	_, ok := other.(ContainersGrant)
	return ok
}

func init() {
	registerGrantKind(grantKindSpec{
		Kind:        GrantContainers,
		Order:       80,
		FormatOrder: 70,
		JSONKey:     "containers",
		MayFail:     true,
		FieldNames:  []StackGrantFieldName{GrantFieldSyscalls},
		SchemaType:  "boolean",
		Decode:      boolGrantDecode(ContainersGrant{}),
		Encode:      boolGrantEncode,
		Format:      boolGrantFormat,
	})
}

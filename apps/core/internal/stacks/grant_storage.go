package stacks

import (
	"fmt"
	"slices"
)

// StorageGrant is one path variable a manifest declares as a host directory
// bind. Its file shape lives in variables[] with kind "path".
type StorageGrant struct {
	Variable
}

func (s StorageGrant) GrantKind() StackGrantKind { return GrantStorage }
func (s StorageGrant) GrantKey() string          { return "storage:" + s.Name }
func (s StorageGrant) GrantSubject() string      { return s.Name }
func (s StorageGrant) GrantReason() string       { return "" }

func (s StorageGrant) GrantFields() []GrantField {
	mode := "read-write"
	if s.ReadOnly {
		mode = "read-only"
	}
	fields := []GrantField{
		{Name: GrantFieldMount, Value: s.Mount},
		{Name: GrantFieldMode, Value: mode},
	}
	if s.Default != nil {
		fields = append(fields, GrantField{Name: GrantFieldDefault, Value: *s.Default})
	}
	return fields
}

func (s StorageGrant) CoveredBy(approved GrantEntry) bool {
	o, ok := approved.(StorageGrant)
	return ok && o.Mount == s.Mount && (s.ReadOnly || !o.ReadOnly)
}

func (s StorageGrant) EqualGrant(other GrantEntry) bool {
	o, ok := other.(StorageGrant)
	return ok && s.Name == o.Name && s.Mount == o.Mount && s.ReadOnly == o.ReadOnly && equalStrPtr(s.Default, o.Default)
}

func equalStrPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func init() {
	registerGrantKind(grantKindSpec{
		Kind:       GrantStorage,
		Order:      20,
		MayFail:    true,
		FieldNames: []StackGrantFieldName{GrantFieldMount, GrantFieldMode, GrantFieldDefault},
		FromManifest: func(m Manifest) []GrantEntry {
			var out []GrantEntry
			for _, v := range m.Variables {
				if v.Kind == VarPath {
					out = append(out, StorageGrant{Variable: v})
				}
			}
			return out
		},
		Validate: func(entries []GrantEntry, m Manifest, stateDir string) error {
			seenMount := map[string]bool{}
			for _, e := range entries {
				vr := e.(StorageGrant).Variable
				idx := slices.IndexFunc(m.Variables, func(v Variable) bool { return v.Name == vr.Name })
				f := fmt.Sprintf("variables[%d]", idx)
				if vr.Owner != "" || vr.Group != "" {
					switch {
					case vr.Owner != "" && !accountRE.MatchString(vr.Owner):
						return fmt.Errorf("%s.owner: %q is not a user name", f, vr.Owner)
					case vr.Group != "" && !accountRE.MatchString(vr.Group):
						return fmt.Errorf("%s.group: %q is not a group name", f, vr.Group)
					case vr.Owner == "root" || vr.Group == "root":
						return fmt.Errorf("%s: root cannot take a host directory's ids", f)
					}
				}
				if d := vr.Default; d != nil {
					if *d == "" {
						return fmt.Errorf("%s.default: empty; leave it out for no default", f)
					}
					if len(*d) > maxVarValue {
						return fmt.Errorf("%s.default: longer than %d bytes", f, maxVarValue)
					}
					if err := validHostPath(*d, stateDir); err != nil {
						return fmt.Errorf("%s.default: %w", f, err)
					}
				}
				if vr.Mount == "" {
					return fmt.Errorf("%s.mount: a path needs the mount point inside the stack", f)
				}
				if err := validMount(vr.Mount); err != nil {
					return fmt.Errorf("%s.mount: %w", f, err)
				}
				if seenMount[vr.Mount] {
					return fmt.Errorf("%s.mount: %q is used twice", f, vr.Mount)
				}
				seenMount[vr.Mount] = true
			}
			return nil
		},
		SchemaCustom: func(_, defs map[string]any) []string {
			var errs []string
			vDef, ok := defs["variable"].(map[string]any)
			if !ok {
				return []string{"storage: definitions.variable missing from schema"}
			}
			props, _ := vDef["properties"].(map[string]any)
			kindProp, _ := props["kind"].(map[string]any)
			var kindEnum []string
			for _, raw := range kindProp["enum"].([]any) {
				if s, ok := raw.(string); ok {
					kindEnum = append(kindEnum, s)
				}
			}
			if !slices.Contains(kindEnum, VarPath) {
				errs = append(errs, fmt.Sprintf("storage: definitions.variable.properties.kind.enum %v lacks %q", kindEnum, VarPath))
			}
			for _, field := range []string{"owner", "group"} {
				p, _ := props[field].(map[string]any)
				if pat, _ := p["pattern"].(string); pat != accountRE.String() {
					errs = append(errs, fmt.Sprintf("storage: variable.%s pattern = %q, want %q", field, pat, accountRE.String()))
				}
			}
			return errs
		},
	})
}

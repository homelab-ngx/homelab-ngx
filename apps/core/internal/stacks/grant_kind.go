package stacks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
)

// GrantEntry is one grant a manifest asks of the host. Every grant kind
// implements it in its own grant_<kind>.go file.
type GrantEntry interface {
	GrantKind() StackGrantKind
	GrantKey() string
	GrantSubject() string
	GrantFields() []GrantField
	GrantReason() string
	// CoveredBy reports whether approved (an entry of the same kind in an
	// approved manifest) already covers this entry without asking the operator
	// again.
	CoveredBy(approved GrantEntry) bool
	// EqualGrant reports whether this entry has the same effective host
	// semantics as other (ignoring author prose such as Reason).
	EqualGrant(other GrantEntry) bool
}

// StackGrantFieldName is the closed set of field names a grant may carry.
type StackGrantFieldName string

// Field names declared by the grant kinds.
const (
	GrantFieldPort      StackGrantFieldName = "port"
	GrantFieldMaxBody   StackGrantFieldName = "max_body"
	GrantFieldMount     StackGrantFieldName = "mount"
	GrantFieldMode      StackGrantFieldName = "mode"
	GrantFieldDefault   StackGrantFieldName = "default"
	GrantFieldFrom      StackGrantFieldName = "from"
	GrantFieldStackPort StackGrantFieldName = "stack_port"
	GrantFieldGroup     StackGrantFieldName = "group"
	GrantFieldName      StackGrantFieldName = "name"
	GrantFieldTXT       StackGrantFieldName = "txt"
	GrantFieldSyscalls  StackGrantFieldName = "syscalls"
)

// validProtos are the transport protocols accepted by port and egress grants.
var validProtos = []string{"tcp", "udp"}

// schemaPropCheck names one validation constraint in manifest.schema.json that
// must match the constant the Go validator uses.
type schemaPropCheck struct {
	Property      string
	Pattern       string
	Enum          []string
	ItemEnum      []string
	NotIntEnum    []int
	MaxLength     int
	ItemMaxLength int
}

// grantKindSpec is the single declaration of one grant kind, registered by its
// own grant_<kind>.go file.
type grantKindSpec struct {
	Kind        StackGrantKind
	Order       int                   // canonical order in Manifest.Grants()
	FormatOrder int                   // key order inside "grants" in FormatManifest (0 if not under "grants")
	JSONKey     string                // key under "grants" in homelab-stack.json ("" for storage)
	MayFail     bool                  // declining this grant may keep the stack from starting
	FieldNames  []StackGrantFieldName // closed set of field names this kind can emit

	WireType     reflect.Type
	SchemaType   string
	SchemaChecks []schemaPropCheck
	SchemaCustom func(root, defs map[string]any) []string

	Decode       func(raw json.RawMessage, domain string) ([]GrantEntry, error)
	FromManifest func(m Manifest) []GrantEntry
	Validate     func(entries []GrantEntry, m Manifest, stateDir string) error
	Encode       func(entries []GrantEntry) (json.RawMessage, bool, error)
	Format       func(entries []GrantEntry) (jsonNode, bool)
	MinMinor     func(entries []GrantEntry) int
}

var (
	grantKindList   []grantKindSpec
	grantKindByKind = map[StackGrantKind]grantKindSpec{}
	grantKindByKey  = map[string]grantKindSpec{}
)

func registerGrantKind(spec grantKindSpec) {
	if _, dup := grantKindByKind[spec.Kind]; dup {
		panic(fmt.Sprintf("stacks: duplicate grant kind %q", spec.Kind))
	}
	if spec.JSONKey != "" {
		if _, dup := grantKindByKey[spec.JSONKey]; dup {
			panic(fmt.Sprintf("stacks: duplicate grant JSON key %q", spec.JSONKey))
		}
		grantKindByKey[spec.JSONKey] = spec
	}
	grantKindByKind[spec.Kind] = spec
	grantKindList = append(grantKindList, spec)
	sort.Slice(grantKindList, func(i, j int) bool { return grantKindList[i].Order < grantKindList[j].Order })
}

func grantKindsInOrder() []grantKindSpec {
	return grantKindList
}

func grantKindsForFormat() []grantKindSpec {
	var out []grantKindSpec
	for _, s := range grantKindList {
		if s.JSONKey != "" {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FormatOrder < out[j].FormatOrder })
	return out
}

func grantKindByJSONKey(key string) (grantKindSpec, bool) {
	s, ok := grantKindByKey[key]
	return s, ok
}

func grantMayFail(kind StackGrantKind) bool {
	return grantKindByKind[kind].MayFail
}

func allGrantKinds() []StackGrantKind {
	out := make([]StackGrantKind, len(grantKindList))
	for i, s := range grantKindList {
		out[i] = s.Kind
	}
	return out
}

func allGrantFieldNames() []StackGrantFieldName {
	var out []StackGrantFieldName
	for _, s := range grantKindList {
		for _, f := range s.FieldNames {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// grantsOf extracts all entries of concrete grant type T from entries, in order.
func grantsOf[T GrantEntry](entries []GrantEntry) []T {
	var out []T
	for _, e := range entries {
		if v, ok := e.(T); ok {
			out = append(out, v)
		}
	}
	return out
}

// entriesOfKind filters entries to those of kind k, preserving order.
func entriesOfKind(entries []GrantEntry, k StackGrantKind) []GrantEntry {
	var out []GrantEntry
	for _, e := range entries {
		if e.GrantKind() == k {
			out = append(out, e)
		}
	}
	return out
}

// grantOf builds the public Grant view of one GrantEntry.
func grantOf(e GrantEntry) Grant {
	fields := e.GrantFields()
	if fields == nil {
		fields = []GrantField{}
	}
	return Grant{
		Key:     e.GrantKey(),
		Kind:    string(e.GrantKind()),
		Subject: e.GrantSubject(),
		Fields:  fields,
		Reason:  e.GrantReason(),
	}
}

// filterGrants returns entries without those whose key is in declined.
func filterGrants(entries []GrantEntry, declined []string) []GrantEntry {
	if len(declined) == 0 {
		return entries
	}
	skip := make(map[string]bool, len(declined))
	for _, k := range declined {
		skip[k] = true
	}
	kept := make([]GrantEntry, 0, len(entries))
	for _, e := range entries {
		if !skip[e.GrantKey()] {
			kept = append(kept, e)
		}
	}
	return kept
}

// equalGrantEntries reports whether two grant lists have the same effective
// entries in order.
func equalGrantEntries(a, b []GrantEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].GrantKind() != b[i].GrantKind() || !a[i].EqualGrant(b[i]) {
			return false
		}
	}
	return true
}

// decodeGrant unmarshals raw into dst, ignoring unknown fields and rejecting
// trailing data.
func decodeGrant(raw json.RawMessage, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if dec.More() {
		return fmt.Errorf("decode: trailing data")
	}
	return nil
}

func marshalGrantJSON(v any) (json.RawMessage, bool, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false, err
	}
	return json.RawMessage(b), true, nil
}

func decodeGrantList[T GrantEntry](raw json.RawMessage) ([]GrantEntry, error) {
	var list []T
	if err := decodeGrant(raw, &list); err != nil {
		return nil, err
	}
	out := make([]GrantEntry, len(list))
	for i, item := range list {
		out[i] = item
	}
	return out, nil
}

func encodeGrantList[T GrantEntry](entries []GrantEntry) (json.RawMessage, bool, error) {
	if len(entries) == 0 {
		return nil, false, nil
	}
	return marshalGrantJSON(grantsOf[T](entries))
}

func boolGrantDecode(entry GrantEntry) func(json.RawMessage, string) ([]GrantEntry, error) {
	return func(raw json.RawMessage, _ string) ([]GrantEntry, error) {
		var on bool
		if err := decodeGrant(raw, &on); err != nil {
			return nil, err
		}
		if !on {
			return nil, nil
		}
		return []GrantEntry{entry}, nil
	}
}

func boolGrantEncode(entries []GrantEntry) (json.RawMessage, bool, error) {
	if len(entries) == 0 {
		return nil, false, nil
	}
	return marshalGrantJSON(true)
}

func boolGrantFormat(entries []GrantEntry) (jsonNode, bool) {
	if len(entries) == 0 {
		return jsonNode{}, false
	}
	return boolNode(true), true
}

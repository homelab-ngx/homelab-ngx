package stacks

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Announce is a DNS-SD service the host announces on its LAN for the
// stack. Name is the instance name a client shows: the stack's name when
// empty, or $NAME, an env variable whose value is the name (the host's own
// name while it has none). Type is the service type, Port the host port a
// LAN port grant forwards, and TXT its text record as key=value strings.
type Announce struct {
	Name   string
	Type   string
	Port   int
	TXT    []string
	Reason string
}

type v1Announce struct {
	Name   string   `json:"name,omitempty"`
	Type   string   `json:"type"`
	Port   int      `json:"port,omitempty"`
	TXT    []string `json:"txt,omitempty"`
	Reason string   `json:"reason,omitempty"`
}

var announceTypeRE = regexp.MustCompile(`^_[a-z0-9-]{1,15}\._(tcp|udp)$`)

// announceMeta are the types that describe another service rather than
// one a client connects to: Time Machine's disks and the Finder icon. They
// take no port and need no port grant; they are announced on port 9, as
// is the custom.
var announceMeta = map[string]bool{"_adisk._tcp": true, "_device-info._tcp": true}

const (
	announceMetaPort = 9
	announceNameMax  = 63
	announceTXTMax   = 255
	announceTXTTotal = 1024
)

func (a Announce) equal(b Announce) bool {
	return a.Name == b.Name && a.Type == b.Type && a.Port == b.Port && slices.Equal(a.TXT, b.TXT)
}

// instance is the name a client shows for a stack's entry.
func (a Announce) instance(stack string) string {
	if a.Name != "" {
		return a.Name
	}
	return stack
}

// nameVar is the env variable a's name is, if it is one.
func (a Announce) nameVar() (string, bool) {
	return strings.CutPrefix(a.Name, "$")
}

// proto is the transport the type names.
func (a Announce) proto() string { return a.Type[strings.LastIndexByte(a.Type, '_')+1:] }

func (a Announce) GrantKind() StackGrantKind { return GrantAnnounce }
func (a Announce) GrantSubject() string      { return a.Type }
func (a Announce) GrantReason() string       { return a.Reason }

func (a Announce) GrantKey() string {
	if a.Name != "" {
		return "announce:" + a.Type + ":" + a.Name
	}
	return "announce:" + a.Type
}

func (a Announce) GrantFields() []GrantField {
	name := a.Name
	if v, ok := a.nameVar(); ok {
		name = v
	}
	fields := []GrantField{{Name: GrantFieldName, Value: name}}
	if !announceMeta[a.Type] {
		fields = append(fields, GrantField{Name: GrantFieldPort, Value: fmt.Sprintf("%d", a.Port)})
	}
	if len(a.TXT) > 0 {
		fields = append(fields, GrantField{Name: GrantFieldTXT, Value: strings.Join(a.TXT, ", ")})
	}
	return fields
}

func (a Announce) CoveredBy(approved GrantEntry) bool {
	return a.EqualGrant(approved)
}

func (a Announce) EqualGrant(other GrantEntry) bool {
	o, ok := other.(Announce)
	return ok && a.equal(o)
}

func plainText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func init() {
	registerGrantKind(grantKindSpec{
		Kind:        GrantAnnounce,
		Order:       70,
		FormatOrder: 50,
		JSONKey:     "announce",
		FieldNames:  []StackGrantFieldName{GrantFieldName, GrantFieldPort, GrantFieldTXT},
		WireType:    reflect.TypeOf(v1Announce{}),
		SchemaType:  "array",
		SchemaChecks: []schemaPropCheck{
			{Property: "type", Pattern: announceTypeRE.String()},
			{Property: "name", MaxLength: announceNameMax},
			{Property: "txt", ItemMaxLength: announceTXTMax},
			{Property: "reason", MaxLength: maxGrantReason},
		},
		Decode: func(raw json.RawMessage, _ string) ([]GrantEntry, error) {
			var list []v1Announce
			if err := decodeStrict(raw, &list); err != nil {
				return nil, err
			}
			out := make([]GrantEntry, len(list))
			for i, a := range list {
				var txt []string
				if len(a.TXT) > 0 {
					txt = slices.Clone(a.TXT)
				}
				out[i] = Announce{Name: a.Name, Type: a.Type, Port: a.Port, TXT: txt, Reason: a.Reason}
			}
			return out, nil
		},
		Validate: func(entries []GrantEntry, m Manifest, _ string) error {
			ports := grantsOf[Port](m.GrantEntries())
			for i, ent := range entries {
				a := ent.(Announce)
				f := fmt.Sprintf("grants.announce[%d]", i)
				if !announceTypeRE.MatchString(a.Type) {
					return fmt.Errorf("%s.type: %q must be _name._tcp or _name._udp, such as _smb._tcp", f, a.Type)
				}
				if nameVar, ok := a.nameVar(); ok {
					d, declared := m.Variable(nameVar)
					if !declared || d.Kind != VarEnv || (d.Type != "" && d.Type != TypeString) {
						return fmt.Errorf("%s.name: %s must be a declared env variable of type string", f, a.Name)
					}
				} else if a.Name != "" && (len(a.Name) > announceNameMax || !plainText(a.Name)) {
					return fmt.Errorf("%s.name: at most %d bytes of text without control characters", f, announceNameMax)
				}
				if announceMeta[a.Type] {
					if a.Port != 0 {
						return fmt.Errorf("%s.port: %s describes another service and takes no port", f, a.Type)
					}
				} else {
					if err := validPort(a.Port); err != nil {
						return fmt.Errorf("%s.port: %w", f, err)
					}
					if !slices.ContainsFunc(ports, func(p Port) bool {
						return p.Port == a.Port && p.Proto == a.proto() && slices.Contains(p.From, FromLAN)
					}) {
						return fmt.Errorf("%s.port: announcing port %d needs a ports grant from lan on host port %d/%s", f, a.Port, a.Port, a.proto())
					}
				}
				keys, total := map[string]bool{}, 0
				for j, t := range a.TXT {
					tf := fmt.Sprintf("%s.txt[%d]", f, j)
					key, _, _ := strings.Cut(t, "=")
					switch {
					case key == "":
						return fmt.Errorf("%s: %q needs a key before any =", tf, t)
					case len(t) > announceTXTMax:
						return fmt.Errorf("%s: at most %d bytes", tf, announceTXTMax)
					case strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r > 0x7e }):
						return fmt.Errorf("%s: the key %q must be printable ASCII", tf, key)
					case !plainText(t):
						return fmt.Errorf("%s: no control characters", tf)
					case keys[strings.ToLower(key)]:
						return fmt.Errorf("%s: the key %q is given twice", tf, key)
					}
					keys[strings.ToLower(key)] = true
					total += len(t) + 1
				}
				if total > announceTXTTotal {
					return fmt.Errorf("%s.txt: at most %d bytes in all", f, announceTXTTotal)
				}
				for _, prev := range entries[:i] {
					b := prev.(Announce)
					if b.Name == a.Name && b.Type == a.Type {
						return fmt.Errorf("%s: %s as %s is listed twice", f, a.instance("the stack's name"), a.Type)
					}
				}
				if err := validGrantReason(f, a.Reason); err != nil {
					return err
				}
			}
			return nil
		},
		Encode: func(entries []GrantEntry) (json.RawMessage, bool, error) {
			if len(entries) == 0 {
				return nil, false, nil
			}
			out := make([]v1Announce, len(entries))
			for i, ent := range entries {
				a := ent.(Announce)
				out[i] = v1Announce{Name: a.Name, Type: a.Type, Port: a.Port, TXT: slices.Clone(a.TXT), Reason: a.Reason}
			}
			return marshalGrantJSON(out)
		},
		Format: func(entries []GrantEntry) (jsonNode, bool) {
			if len(entries) == 0 {
				return jsonNode{}, false
			}
			items := make([]jsonNode, len(entries))
			for i, ent := range entries {
				a := ent.(Announce)
				var fields []jsonField
				if a.Name != "" {
					fields = append(fields, jsonField{key: "name", val: strNode(a.Name)})
				}
				fields = append(fields, jsonField{key: "type", val: strNode(a.Type)})
				if a.Port != 0 {
					fields = append(fields, jsonField{key: "port", val: intNode(a.Port)})
				}
				if len(a.TXT) > 0 {
					fields = append(fields, jsonField{key: "txt", val: strArrayNode(a.TXT)})
				}
				if a.Reason != "" {
					fields = append(fields, jsonField{key: "reason", val: strNode(a.Reason)})
				}
				items[i] = objNode(fields...)
			}
			return arrayNode(items), true
		},
	})
}

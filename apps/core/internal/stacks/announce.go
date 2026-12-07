package stacks

// A stack's services can be found on the LAN by DNS-SD over mDNS, the way
// a Mac's Finder lists file servers. The stack sits on a routed link and
// never sees the LAN's link-local multicast, so the host announces them for
// it: systemd-resolved, which already answers for the host's name by mDNS
// on the LAN, publishes each approved announce entry with the host's name
// as its target. A LAN port grant on the same port forwards the client's
// connection to the stack.
//
// The services are registered over resolved's D-Bus API, not as .dnssd
// files: a reload re-reads new files but leaves a removed one answering
// until resolved restarts, while UnregisterService sends the goodbye at
// once. A registration lasts as long as the daemon's bus connection, so
// the announcer registers again when resolved or the connection restarts.
//
// resolved also runs mDNS on every stack link (they are not networkd's),
// where each stack would hear the host's announcements with the host's
// address on that link. The announcer turns mDNS off on each stack's link.

import (
	"fmt"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"

	"homelab-ngx.com/core/internal/httpx"
)

// Announce is a DNS-SD service the host announces on its LAN for the
// stack. Name is the instance name a client shows: the stack's name when
// empty, and from version 15 $NAME, an env variable whose value is the
// name, the host's own name while it has none. Type is the service type,
// Port the host port a LAN port grant forwards, and TXT its text record as
// key=value strings.
type Announce struct {
	Name string   `json:"name,omitempty"`
	Type string   `json:"type"`
	Port int      `json:"port,omitempty"`
	TXT  []string `json:"txt,omitempty"`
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
	// announceSync is how often the announcer checks resolved and the
	// stack links.
	announceSync = 15 * time.Second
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

func (a Announce) grantKey() string {
	if a.Name != "" {
		return "announce:" + a.Type + ":" + a.Name
	}
	return "announce:" + a.Type
}

// nameVar is the env variable a's name is, if it is one.
func (a Announce) nameVar() (string, bool) {
	return strings.CutPrefix(a.Name, "$")
}

func (a Announce) detail() string {
	name := "the stack's name"
	if v, ok := a.nameVar(); ok {
		name = fmt.Sprintf("the value of %s (the host's name when empty)", v)
	} else if a.Name != "" {
		name = fmt.Sprintf("%q", a.Name)
	}
	s := fmt.Sprintf("%s as %s", name, a.Type)
	if !announceMeta[a.Type] {
		s += fmt.Sprintf(" on host port %d", a.Port)
	}
	if len(a.TXT) > 0 {
		s += " (" + strings.Join(a.TXT, ", ") + ")"
	}
	return s + " on the LAN"
}

// proto is the transport the type names.
func (a Announce) proto() string { return a.Type[strings.LastIndexByte(a.Type, '_')+1:] }

func plainText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func (m Manifest) validAnnounce() error {
	if len(m.Announce) > 0 && m.Version < 14 {
		return fmt.Errorf("version: announce needs version 14")
	}
	for i, a := range m.Announce {
		f := fmt.Sprintf("announce[%d]", i)
		if !announceTypeRE.MatchString(a.Type) {
			return fmt.Errorf("%s.type: %q must be _name._tcp or _name._udp, such as _smb._tcp", f, a.Type)
		}
		if v, ok := a.nameVar(); ok {
			d, declared := m.Variable(v)
			switch {
			case m.Version < 15:
				return fmt.Errorf("version: %s.name as a variable needs version 15", f)
			case !declared || d.Kind != VarEnv || (d.Type != "" && d.Type != TypeString):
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
			if !slices.ContainsFunc(m.Ports, func(p Port) bool {
				return p.Port == a.Port && p.Proto == a.proto() && slices.Contains(p.From, FromLAN)
			}) {
				return fmt.Errorf("%s.port: announcing port %d needs a ports grant from lan on host port %d/%s", f, a.Port, a.Port, a.proto())
			}
		}
		keys, total := map[string]bool{}, 0
		for j, t := range a.TXT {
			g := fmt.Sprintf("%s.txt[%d]", f, j)
			key, _, _ := strings.Cut(t, "=")
			switch {
			case key == "":
				return fmt.Errorf("%s: %q needs a key before any =", g, t)
			case len(t) > announceTXTMax:
				return fmt.Errorf("%s: at most %d bytes", g, announceTXTMax)
			case strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r > 0x7e }):
				return fmt.Errorf("%s: the key %q must be printable ASCII", g, key)
			case !plainText(t):
				return fmt.Errorf("%s: no control characters", g)
			case keys[strings.ToLower(key)]:
				return fmt.Errorf("%s: the key %q is given twice", g, key)
			}
			keys[strings.ToLower(key)] = true
			total += len(t) + 1
		}
		if total > announceTXTTotal {
			return fmt.Errorf("%s.txt: at most %d bytes in all", f, announceTXTTotal)
		}
		for _, b := range m.Announce[:i] {
			if b.Name == a.Name && b.Type == a.Type {
				return fmt.Errorf("%s: %s as %s is listed twice", f, a.instance("the stack's name"), a.Type)
			}
		}
	}
	return nil
}

// announceClash refuses an entry another stack's approved manifest already
// announces under the same instance name and type: resolved would rename
// one of them.
func announceClash(name string, m Manifest, other string, o Manifest) error {
	for _, a := range m.Announce {
		for _, b := range o.Announce {
			if a.Type == b.Type && a.instance(name) == b.instance(other) {
				return httpx.Conflict("announce_taken", "stack %q already announces %q as %s", other, a.instance(name), a.Type)
			}
		}
	}
	return nil
}

// reset6 are the TCP ports m announces. The LAN reaches them over IPv4
// only, but a client that looks up the host's name also gets its IPv6
// address and may try that first; the host answers it with a reset, so the
// client falls back to IPv4 at once.
func (m Manifest) reset6() []int {
	var out []int
	for _, a := range m.Announce {
		if !announceMeta[a.Type] && a.proto() == "tcp" && !slices.Contains(out, a.Port) {
			out = append(out, a.Port)
		}
	}
	return out
}

// announceService is one registration with resolved.
type announceService struct {
	ID   string // the object path's last element, unique on the host
	Name string // the instance name, with resolved's specifiers escaped
	Type string
	Port uint16
	TXT  map[string][]byte
}

// announceName is the name resolved registers for a: its text, or the
// value of its variable among vars. resolved expands %H to the host's own
// name; an empty or unfit value gets that.
func announceName(stack string, a Announce, vars []storedVar) string {
	v, ok := a.nameVar()
	if !ok {
		return strings.ReplaceAll(a.instance(stack), "%", "%%")
	}
	for _, s := range vars {
		if s.Name == v && s.Value != "" && len(s.Value) <= announceNameMax && plainText(s.Value) {
			return strings.ReplaceAll(s.Value, "%", "%%")
		}
	}
	return "%H"
}

// announceUses reports whether an announce entry's name is the variable
// name.
func (m Manifest) announceUses(name string) bool {
	return slices.ContainsFunc(m.Announce, func(a Announce) bool {
		v, ok := a.nameVar()
		return ok && v == name
	})
}

// announceServices are stack's entries as resolved registers them, with
// their name variables' values from vars.
func announceServices(stack string, m Manifest, vars []storedVar) []announceService {
	out := make([]announceService, 0, len(m.Announce))
	for i, a := range m.Announce {
		port := a.Port
		if announceMeta[a.Type] {
			port = announceMetaPort
		}
		txt := map[string][]byte{}
		for _, t := range a.TXT {
			k, v, _ := strings.Cut(t, "=")
			txt[k] = []byte(v)
		}
		out = append(out, announceService{
			ID:   fmt.Sprintf("homelab_%s_%d", strings.ReplaceAll(stack, "-", "_"), i),
			Name: announceName(stack, a, vars),
			Type: a.Type, Port: uint16(port), TXT: txt,
		})
	}
	return out
}

// dnssdBus is what the announcer needs of resolved; a seam for tests.
type dnssdBus interface {
	// owner is resolved's unique name on the bus, which changes when
	// resolved or the connection restarts and the registrations are gone.
	owner() (string, error)
	register(s announceService) (dbus.ObjectPath, error)
	unregister(p dbus.ObjectPath) error
	// noMDNS turns mDNS off on the link.
	noMDNS(ifindex int) error
}

// announceStack is what the announcer keeps for one stack.
type announceStack struct {
	iface    string
	services []announceService
	paths    []dbus.ObjectPath // registered; nil until they are
	ifindex  int               // the link whose mDNS is off; 0 until it is
}

type announcer struct {
	log     *slog.Logger
	bus     dnssdBus
	ifindex func(name string) (int, error)

	mu      sync.Mutex
	stacks  map[string]*announceStack
	owner   string // resolved's name when the stacks' paths were registered
	failing bool   // the last sync could not reach resolved, and said so
	started bool
}

func newAnnouncer(log *slog.Logger, bus dnssdBus) *announcer {
	return &announcer{
		log: log, bus: bus, stacks: map[string]*announceStack{},
		ifindex: func(name string) (int, error) {
			ifc, err := net.InterfaceByName(name)
			if err != nil {
				return 0, err
			}
			return ifc.Index, nil
		},
	}
}

// set announces services for stack, whose link to the host is iface,
// replacing what it announced before, and keeps mDNS off on iface.
func (a *announcer) set(stack, iface string, services []announceService) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.stacks[stack]
	if st == nil {
		st = &announceStack{}
		a.stacks[stack] = st
	}
	if st.iface != iface {
		st.iface, st.ifindex = iface, 0
	}
	if !reflect.DeepEqual(st.services, services) {
		a.unregisterLocked(stack, st)
		st.services = services
	}
	a.syncLocked()
	if !a.started {
		a.started = true
		go func() {
			for range time.Tick(announceSync) {
				a.mu.Lock()
				a.syncLocked()
				a.mu.Unlock()
			}
		}()
	}
}

// drop withdraws stack's services.
func (a *announcer) drop(stack string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if st := a.stacks[stack]; st != nil {
		a.unregisterLocked(stack, st)
		delete(a.stacks, stack)
	}
}

func (a *announcer) unregisterLocked(stack string, st *announceStack) {
	for _, p := range st.paths {
		if err := a.bus.unregister(p); err != nil {
			a.log.Warn("mDNS: withdrawing a service", "stack", stack, "path", p, "error", err)
		}
	}
	st.paths = nil
}

// syncLocked registers what is not registered, again after resolved or
// the bus restarted, and turns mDNS off on stack links that came up.
func (a *announcer) syncLocked() {
	owner, err := a.bus.owner()
	if err != nil {
		if !a.failing {
			a.log.Warn("mDNS: cannot reach systemd-resolved; the stacks' services are not announced", "error", err)
			a.failing = true
		}
		return
	}
	a.failing = false
	if owner != a.owner {
		for _, st := range a.stacks {
			st.paths, st.ifindex = nil, 0
		}
		a.owner = owner
	}
	for _, name := range slices.Sorted(maps.Keys(a.stacks)) {
		st := a.stacks[name]
		if st.paths == nil && len(st.services) > 0 {
			for _, s := range st.services {
				p, err := a.bus.register(s)
				if err != nil {
					a.log.Error("mDNS: announcing a service", "stack", name, "name", s.Name, "type", s.Type, "error", err)
					a.unregisterLocked(name, st)
					break
				}
				st.paths = append(st.paths, p)
			}
		}
		if i, err := a.ifindex(st.iface); err == nil && i != st.ifindex {
			if err := a.bus.noMDNS(i); err != nil {
				a.log.Warn("mDNS: turning it off on the stack's link", "stack", name, "link", st.iface, "error", err)
			} else {
				st.ifindex = i
			}
		}
	}
}

// resolvedBus is resolved's D-Bus API on the system bus.
type resolvedBus struct {
	mu   sync.Mutex
	conn *dbus.Conn
}

const (
	resolvedName    = "org.freedesktop.resolve1"
	resolvedPath    = dbus.ObjectPath("/org/freedesktop/resolve1")
	resolvedManager = "org.freedesktop.resolve1.Manager"
)

func (b *resolvedBus) connLocked() (*dbus.Conn, error) {
	if b.conn != nil && b.conn.Connected() {
		return b.conn, nil
	}
	c, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	b.conn = c
	return c, nil
}

func (b *resolvedBus) call(method string, out any, args ...any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, err := b.connLocked()
	if err != nil {
		return err
	}
	call := c.Object(resolvedName, resolvedPath).Call(resolvedManager+"."+method, 0, args...)
	if out == nil {
		return call.Err
	}
	return call.Store(out)
}

func (b *resolvedBus) owner() (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, err := b.connLocked()
	if err != nil {
		return "", err
	}
	var owner string
	if err := c.BusObject().Call("org.freedesktop.DBus.GetNameOwner", 0, resolvedName).Store(&owner); err != nil {
		return "", err
	}
	// A new connection lost the old one's registrations too.
	return c.Names()[0] + " " + owner, nil
}

func (b *resolvedBus) register(s announceService) (dbus.ObjectPath, error) {
	var p dbus.ObjectPath
	err := b.call("RegisterService", &p, s.ID, s.Name, s.Type, s.Port, uint16(0), uint16(0), []map[string][]byte{s.TXT})
	return p, err
}

func (b *resolvedBus) unregister(p dbus.ObjectPath) error {
	return b.call("UnregisterService", nil, p)
}

func (b *resolvedBus) noMDNS(ifindex int) error {
	return b.call("SetLinkMulticastDNS", nil, int32(ifindex), "no")
}

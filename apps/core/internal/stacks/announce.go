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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"homelab-ngx.com/core/internal/httpx"
)

// announceSync is how often the announcer checks resolved and the stack links.
const announceSync = 15 * time.Second

// announceEnforcer publishes a stack's DNS-SD services on the LAN through
// systemd-resolved.
var announceEnforcer = grantEnforcer{
	name: "announce",
	owns: map[StackGrantKind]bool{
		GrantRoute:      false,
		GrantStorage:    false,
		GrantGPU:        false,
		GrantEgress:     false,
		GrantPort:       false,
		GrantDiscovery:  false,
		GrantAnnounce:   true,
		GrantContainers: false,
		GrantAPI:        false,
	},
	canBeIdle: map[StackGrantKind]bool{
		GrantAnnounce: true,
	},
	idle: func(e GrantEntry, m Manifest, vars []storedVar, nets Nets) (IdleGrant, bool) {
		a, ok := e.(Announce)
		if !ok {
			return IdleGrant{}, false
		}
		if why, code, v, idle := idleRefs(m, vars, nets, []string{FromLAN}); idle {
			return IdleGrant{Grant: grantOf(a), Reason: why, ReasonCode: code, Variable: v}, true
		}
		return IdleGrant{}, false
	},
	clash: func(name string, mine []GrantEntry, other string, theirs []GrantEntry) error {
		otherAnn := grantsOf[Announce](theirs)
		for _, a := range grantsOf[Announce](mine) {
			for _, b := range otherAnn {
				if a.Type == b.Type && a.instance(name) == b.instance(other) {
					return httpx.Conflict("announce_taken", "stack %q already announces %q as %s", other, a.instance(name), a.Type)
				}
			}
		}
		return nil
	},
}

// reset6From are the TCP ports announced in entries. The LAN reaches them over
// IPv4 only, but a client that looks up the host's name also gets its IPv6
// address and may try that first; the host answers it with a reset, so the
// client falls back to IPv4 at once.
func reset6From(entries []GrantEntry) []int {
	var out []int
	for _, a := range grantsOf[Announce](entries) {
		if !announceMeta[a.Type] && a.proto() == "tcp" && !slices.Contains(out, a.Port) {
			out = append(out, a.Port)
		}
	}
	return out
}

func (m Manifest) reset6() []int {
	return reset6From(announceEnforcer.selectFrom(m.GrantEntries()))
}

// AnnounceService is one registration with systemd-resolved.
type AnnounceService struct {
	ID   string // the object path's last element, unique on the host
	Name string // the instance name, with resolved's specifiers escaped
	Type string
	Port uint16
	TXT  map[string][]byte
}

// Announcer publishes a running stack's mDNS services through systemd-resolved
// and keeps mDNS off on the stack's veth.
type Announcer interface {
	Set(stack, iface string, services []AnnounceService)
	Drop(stack string)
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
	return slices.ContainsFunc(grantsOf[Announce](announceEnforcer.selectFrom(m.GrantEntries())), func(a Announce) bool {
		v, ok := a.nameVar()
		return ok && v == name
	})
}

// announceServices are stack's entries as resolved registers them, with
// their name variables' values from vars.
func announceServices(stack string, m Manifest, vars []storedVar) []AnnounceService {
	ann := grantsOf[Announce](announceEnforcer.selectFrom(m.GrantEntries()))
	out := make([]AnnounceService, 0, len(ann))
	for i, a := range ann {
		port := a.Port
		if announceMeta[a.Type] {
			port = announceMetaPort
		}
		txt := map[string][]byte{}
		for _, t := range a.TXT {
			k, v, _ := strings.Cut(t, "=")
			txt[k] = []byte(v)
		}
		out = append(out, AnnounceService{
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
	register(s AnnounceService) (dbus.ObjectPath, error)
	unregister(p dbus.ObjectPath) error
	// noMDNS turns mDNS off on the link.
	noMDNS(ifindex int) error
}

// announceStack is what the announcer keeps for one stack.
type announceStack struct {
	iface    string
	services []AnnounceService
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

// NewAnnouncer returns the host's systemd-resolved mDNS announcer.
func NewAnnouncer(log *slog.Logger) Announcer {
	return newAnnouncer(log, &resolvedBus{})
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

// Set announces services for stack, whose link to the host is iface,
// replacing what it announced before, and keeps mDNS off on iface.
func (a *announcer) Set(stack, iface string, services []AnnounceService) {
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

// Drop withdraws stack's services.
func (a *announcer) Drop(stack string) {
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

func (b *resolvedBus) register(s AnnounceService) (dbus.ObjectPath, error) {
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

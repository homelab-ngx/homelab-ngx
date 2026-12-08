package stacks

import (
	"fmt"

	"homelab-ngx.com/core/internal/mcast"
	"os"
	"slices"
	"strings"
	"syscall"
)

// statOwner is the uid and gid that own a host path.
func statOwner(path string) (uid, gid uint32, err error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("%s: no owner", path)
	}
	return sys.Uid, sys.Gid, nil
}

// hostModuleKinds names every grant kind and whether BuildHostModule reads it
// into the stack's generated NixOS module. TestEveryGrantKindHasAnEnforcer
// fails if a grant kind is omitted.
var hostModuleKinds = map[StackGrantKind]bool{
	GrantRoute:      true,
	GrantStorage:    true,
	GrantGPU:        true,
	GrantEgress:     false,
	GrantPort:       true,
	GrantDiscovery:  true,
	GrantAnnounce:   false,
	GrantContainers: false,
	GrantAPI:        false,
}

// BuildHostModule is what a stack is given beyond the base module.
// paths are the host directories its path variables resolve to (by name; an
// unset optional one is absent), stat reads who owns one, and gpu is the
// host's graphics stack. ids is the module's users and groups as one string,
// which a generation records: when the ids change, the stack has to be built
// again.
func BuildHostModule(m Manifest, paths map[string]string, stat func(string) (uint32, uint32, error), gpu GPU) (h *HostModule, ids string, err error) {
	h = &HostModule{Users: map[string]uint32{}, Groups: map[string]uint32{}}
	take := func(kind, name, from string, id uint32, into map[string]uint32) error {
		if id == 0 {
			return fmt.Errorf("%s is owned by root, and the stack's %s %s cannot be root: change its owner on the stack's page (the folder's menu), or with homelab stacks folder own", from, kind, name)
		}
		if old, ok := into[name]; ok && old != id {
			return fmt.Errorf("the stack's %s %s would take two ids, %d and %d, from its folders", kind, name, old, id)
		}
		into[name] = id
		return nil
	}
	tcp, udp := map[int]bool{}, map[int]bool{}
	if m.Health.HTTP != nil {
		tcp[m.Health.HTTP.Port] = true
	}
	for _, entry := range m.GrantEntries() {
		if !hostModuleKinds[entry.GrantKind()] {
			continue
		}
		switch g := entry.(type) {
		case StorageGrant:
			v := g.Variable
			if v.Owner == "" && v.Group == "" {
				continue
			}
			p, ok := paths[v.Name]
			if !ok {
				continue
			}
			uid, gid, err := stat(p)
			if err != nil {
				return nil, "", fmt.Errorf("%s: reading the owner of %s: %w", v.Name, p, err)
			}
			if v.Owner != "" {
				if err := take("user", v.Owner, p, uid, h.Users); err != nil {
					return nil, "", err
				}
			}
			if v.Group != "" {
				if err := take("group", v.Group, p, gid, h.Groups); err != nil {
					return nil, "", err
				}
			}
		case Route:
			tcp[g.Port] = true
		case Port:
			if g.Proto == "udp" {
				udp[g.To] = true
			} else {
				tcp[g.To] = true
			}
		case Discovery:
			if g.Protocol == "" {
				udp[g.Port] = true
			} else {
				// The relay's tunnel, and the groups' ports, where the relay's
				// re-emitted searches reach the stack's services.
				udp[mcast.TunnelPort] = true
				udp[int(mcast.Protocols[g.Protocol].Group.Port())] = true
			}
		case GPUGrant:
			if len(gpu.Packages) > 0 {
				cp := gpu
				h.GPU = &cp
			}
		}
	}
	h.TCP, h.UDP = sortedInts(tcp), sortedInts(udp)
	var parts []string
	for _, n := range sortedKeys(h.Users) {
		parts = append(parts, fmt.Sprintf("user %s=%d", n, h.Users[n]))
	}
	for _, n := range sortedKeys(h.Groups) {
		parts = append(parts, fmt.Sprintf("group %s=%d", n, h.Groups[n]))
	}
	return h, strings.Join(parts, ", "), nil
}

func sortedInts(set map[int]bool) []int {
	out := make([]int, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// pathValues are the host directories m's path variables resolve to with the
// stored values vars, by name. Declined path grants keep their ids in the
// build so toggling a grant never triggers a rebuild.
func pathValues(m Manifest, vars []storedVar, stateDir string) map[string]string {
	out := map[string]string{}
	for _, d := range m.pathVars() {
		if value, src := resolve(d, vars, stateDir); src != SourceUnset {
			out[d.Name] = value
		}
	}
	return out
}

// hostModule is BuildHostModule for an installed stack, from its stored
// values and the host's settings.
func (s *Service) hostModule(name string, m Manifest) (*HostModule, string, error) {
	s.varsMu.Lock()
	vars, err := s.loadVars(name)
	s.varsMu.Unlock()
	if err != nil {
		return nil, "", err
	}
	return BuildHostModule(m, pathValues(m, vars, s.host.StateDir), s.statOwner, s.host.GPU)
}

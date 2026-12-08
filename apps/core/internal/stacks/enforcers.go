package stacks

import (
	"context"
	"slices"
	"strings"
)

// grantEnforcer is one host-side mechanism that enforces one or more grant
// kinds. Every enforcer names every registered grant kind in owns (true for
// enforced, false for explicitly ignored); TestEveryGrantKindHasAnEnforcer
// fails if a kind is missing from any enforcer or owned by none.
type grantEnforcer struct {
	name            string
	requiresRestart bool
	owns            map[StackGrantKind]bool
	canBeIdle       map[StackGrantKind]bool
	idle            func(e GrantEntry, m Manifest, vars []storedVar, nets Nets) (IdleGrant, bool)
	clash           func(name string, mine []GrantEntry, other string, theirs []GrantEntry) error
}

func (e *grantEnforcer) selectFrom(entries []GrantEntry) []GrantEntry {
	var out []GrantEntry
	for _, g := range entries {
		if e.owns[g.GrantKind()] {
			out = append(out, g)
		}
	}
	return out
}

// allEnforcers lists every grant enforcer in the daemon.
var allEnforcers = []*grantEnforcer{
	&routesEnforcer,
	&firewallEnforcer,
	&containerEnforcer,
	&discoveryEnforcer,
	&announceEnforcer,
	&tokenEnforcer,
}

// grantRequiresRestart reports whether any enforcer that owns k requires a
// container restart for changes to k to take effect.
func grantRequiresRestart(k StackGrantKind) bool {
	for _, e := range allEnforcers {
		if e.owns[k] && e.requiresRestart {
			return true
		}
	}
	return false
}

// idleGrantKinds returns every manifest grant kind that an enforcer can report
// as idle, in canonical grant order.
func idleGrantKinds() []StackGrantKind {
	var out []StackGrantKind
	for _, spec := range grantKindsInOrder() {
		for _, e := range allEnforcers {
			if e.canBeIdle[spec.Kind] {
				out = append(out, spec.Kind)
				break
			}
		}
	}
	return out
}

// idleRefs reports whether every network ref in refs resolves to no CIDR on
// this host right now, and returns the combined reason, highest-priority code,
// and variable name when it does.
func idleRefs(m Manifest, vars []storedVar, nets Nets, refs []string) (reason string, code StackIdleReasonCode, variable string, ok bool) {
	var why []string
	bestRank := 99
	for _, r := range refs {
		if len(netRef(m, vars, nets, r)) > 0 {
			return "", "", "", false
		}
		for _, c := range whyNothingCauses(m, vars, nets, r) {
			if !slices.Contains(why, c.reason) {
				why = append(why, c.reason)
			}
			if rank := idleCodeRank(c.code); rank < bestRank {
				bestRank = rank
				code = c.code
				variable = c.variable
			}
		}
	}
	return strings.Join(why, "; "), code, variable, true
}

// idleGrants asks the owning enforcers which grants of m open nothing on this
// host right now, in manifest grant order.
func idleGrants(m Manifest, vars []storedVar, nets Nets) []IdleGrant {
	out := []IdleGrant{}
	for _, entry := range m.GrantEntries() {
		kind := entry.GrantKind()
		for _, enf := range allEnforcers {
			if !enf.canBeIdle[kind] || enf.idle == nil {
				continue
			}
			if ig, ok := enf.idle(entry, m, vars, nets); ok {
				out = append(out, ig)
				break
			}
		}
	}
	return out
}

// grantClash asks every enforcer that checks cross-stack collisions whether
// name's active grants conflict with any other stack's approved active grants.
func (s *Service) grantClash(ctx context.Context, name string, active []GrantEntry) error {
	var checking []*grantEnforcer
	for _, enf := range allEnforcers {
		if enf.clash != nil && len(enf.selectFrom(active)) > 0 {
			checking = append(checking, enf)
		}
	}
	if len(checking) == 0 {
		return nil
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		other, ok, err := s.approvedManifest(r)
		if err != nil || !ok || r.Name == name {
			continue
		}
		otherActive := viewEnabledRow(r, other).effective.GrantEntries()
		for _, enf := range checking {
			mine := enf.selectFrom(active)
			theirs := enf.selectFrom(otherActive)
			if len(theirs) == 0 {
				continue
			}
			if err := enf.clash(name, mine, r.Name, theirs); err != nil {
				return err
			}
		}
	}
	return nil
}

package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/journal"
	"homelab-ngx.com/core/internal/store"
)

// enabled.go owns a stack's disabled services and declined grants:
//   - the rule for valid choices, service dependency closure, and verdicts
//   - every write path (SetEnabled, ApproveStack, reconcileForStart, restoreEnabled)
//   - the read view (enabledView) that operations read once per stack
//
// A choice never changes the build (hostModule reads the full manifest); it
// applies only when the stack runs (masks, binds, forwards, firewall, token).

// enabledView is what a stack has enabled under one manifest: its effective
// manifest (declined grants filtered out), its disabled services (main units),
// its expanded masked units (main + grouped + helpers), and its declined grant
// keys for that manifest.
type enabledView struct {
	manifest  Manifest
	effective Manifest
	disabled  []string
	masks     []string
	declined  []string
}

// viewEnabled computes the enabled view of m for the stored disabled services
// and declined grants.
func viewEnabled(m Manifest, storedDisabled, storedDeclined []string) enabledView {
	declined := liveDeclined(storedDeclined, m)
	disabled := disabledServicesFor(storedDisabled, m)
	if disabled == nil {
		disabled = []string{}
	}
	masks := expandMasks(disabled, m)
	if masks == nil {
		masks = []string{}
	}
	return enabledView{
		manifest:  m,
		effective: filterManifest(m, declined),
		disabled:  disabled,
		masks:     masks,
		declined:  declined,
	}
}

// viewEnabledRow computes the enabled view of m from row r's stored choices.
func viewEnabledRow(r store.Stack, m Manifest) enabledView {
	disabled, declined := storedEnabled(r)
	return viewEnabled(m, disabled, declined)
}

// storedEnabled reads r's raw stored disabled services and declined grants.
func storedEnabled(r store.Stack) (disabled, declined []string) {
	return storedMasks(r), storedDeclined(r)
}

// declinedAcross returns r's stored declined grants that appear in at least
// one of ms, deduplicated and in manifest order.
func declinedAcross(r store.Stack, ms ...Manifest) []string {
	return liveDeclined(storedDeclined(r), ms...)
}

// unitMasked reports whether unit of the stack is disabled now (either
// directly or as a member of a disabled service group).
func (s *Service) unitMasked(ctx context.Context, stack, unit string) bool {
	r, err := s.row(ctx, stack)
	if err != nil {
		return false
	}
	if m, err := s.runningManifest(ctx, r); err == nil && m.Present {
		return viewEnabledRow(r, m).unitMasked(unit)
	}
	return slices.Contains(storedMasks(r), unit)
}

// enabledUnits returns units with v's masked units removed.
func (v enabledView) enabledUnits(units []string) []string {
	return enabled(units, v.masks)
}

// unitMasked reports whether unit is masked in v.
func (v enabledView) unitMasked(unit string) bool {
	return slices.Contains(v.masks, unit)
}

// grantDeclined reports whether key is declined in v.
func (v enabledView) grantDeclined(key string) bool {
	return slices.Contains(v.declined, key)
}

// serviceEdge is one directed dependency edge: Dependent requires Needed.
type serviceEdge struct {
	Dependent string
	Needed    string
}

// serviceGraph holds the dependency relationships among a stack's resolved
// services: manifest `needs` plus, once built, systemd's RequiredBy=/BoundBy=
// (and built unit-file Requires=/BindsTo=) restricted to health units.
type serviceGraph struct {
	services []ServiceMeta
	byUnit   map[string]ServiceMeta
	owner    map[string]string // any service unit (main or sub-unit) -> main unit
	health   map[string]bool
	needs    map[string][]string // dependent main unit -> needed main units
	neededBy map[string][]string // needed main unit -> dependent main units
}

func newServiceGraph(m Manifest, extra ...serviceEdge) *serviceGraph {
	svcs := m.ResolvedServices()
	sg := &serviceGraph{
		services: svcs,
		byUnit:   make(map[string]ServiceMeta, len(svcs)),
		owner:    make(map[string]string, len(m.Health.Units)),
		health:   make(map[string]bool, len(m.Health.Units)),
		needs:    make(map[string][]string),
		neededBy: make(map[string][]string),
	}
	for _, u := range m.Health.Units {
		sg.health[u] = true
	}
	for _, s := range svcs {
		sg.byUnit[s.Unit] = s
		sg.owner[s.Unit] = s.Unit
		for _, u := range s.Units {
			sg.owner[u] = s.Unit
		}
	}
	for _, s := range svcs {
		for _, dep := range s.Needs {
			sg.addEdge(s.Unit, dep)
		}
	}
	for _, e := range extra {
		if sg.health[e.Dependent] && sg.health[e.Needed] {
			sg.addEdge(e.Dependent, e.Needed)
		}
	}
	return sg
}

// addEdge records that dependent requires needed. Both are mapped to their
// owning service's main unit; edges within the same service group are ignored.
func (sg *serviceGraph) addEdge(dependent, needed string) {
	depSvc, ok1 := sg.owner[dependent]
	needSvc, ok2 := sg.owner[needed]
	if !ok1 || !ok2 || depSvc == needSvc {
		return
	}
	if !slices.Contains(sg.needs[depSvc], needSvc) {
		sg.needs[depSvc] = append(sg.needs[depSvc], needSvc)
	}
	if !slices.Contains(sg.neededBy[needSvc], depSvc) {
		sg.neededBy[needSvc] = append(sg.neededBy[needSvc], depSvc)
	}
}

func (sg *serviceGraph) inOrder(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for _, s := range sg.services {
		if set[s.Unit] {
			out = append(out, s.Unit)
		}
	}
	return out
}

func (sg *serviceGraph) inOrderSlice(units []string) []string {
	if len(units) == 0 {
		return nil
	}
	set := make(map[string]bool, len(units))
	for _, u := range units {
		set[u] = true
	}
	return sg.inOrder(set)
}

// dependentsOf returns every service (by main unit, excluding mains) that
// directly or transitively depends on any service in mains, in manifest order.
func (sg *serviceGraph) dependentsOf(mains []string) []string {
	seen := make(map[string]bool, len(mains))
	queue := make([]string, 0, len(mains))
	for _, u := range mains {
		if !seen[u] {
			seen[u] = true
			queue = append(queue, u)
		}
	}
	found := map[string]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, dep := range sg.neededBy[cur] {
			if !seen[dep] {
				seen[dep] = true
				found[dep] = true
				queue = append(queue, dep)
			}
		}
	}
	return sg.inOrder(found)
}

// needsOf returns every service (by main unit, excluding mains) that any
// service in mains directly or transitively needs, in manifest order.
func (sg *serviceGraph) needsOf(mains []string) []string {
	seen := make(map[string]bool, len(mains))
	queue := make([]string, 0, len(mains))
	for _, u := range mains {
		if !seen[u] {
			seen[u] = true
			queue = append(queue, u)
		}
	}
	found := map[string]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, need := range sg.needs[cur] {
			if !seen[need] {
				seen[need] = true
				found[need] = true
				queue = append(queue, need)
			}
		}
	}
	return sg.inOrder(found)
}

// requiredDependent returns the first required service that depends on unit,
// or "" when none does.
func (sg *serviceGraph) requiredDependent(unit string) string {
	for _, dep := range sg.dependentsOf([]string{unit}) {
		if sg.byUnit[dep].Required {
			return dep
		}
	}
	return ""
}

// isEffectivelyRequired reports whether unit is required itself or needed by a
// required service.
func (sg *serviceGraph) isEffectivelyRequired(unit string) bool {
	return sg.byUnit[unit].Required || sg.requiredDependent(unit) != ""
}

// resolveService resolves a toggle service name (main unit, grouped unit,
// short name without .service, or host unit name <stack>-<unit>) to its owning
// service's main unit.
func (sg *serviceGraph) resolveService(stackName, raw string) (string, bool) {
	try := func(candidate string) (string, bool) {
		if own, ok := sg.owner[candidate]; ok {
			return own, true
		}
		if !strings.Contains(candidate, ".") {
			if own, ok := sg.owner[candidate+".service"]; ok {
				return own, true
			}
		}
		return "", false
	}
	if own, ok := try(raw); ok {
		return own, true
	}
	if stackName != "" {
		if rest, ok := strings.CutPrefix(raw, stackName+"-"); ok && rest != "" {
			if own, ok := try(rest); ok {
				return own, true
			}
		}
	}
	return "", false
}

// parseMainUnits resolves an explicit list of main units (allowing omitted
// .service) and rejects sub-units and unknown names with 422 unknown_service.
func (sg *serviceGraph) parseMainUnits(stackName string, requested []string) (map[string]bool, error) {
	set := make(map[string]bool, len(requested))
	for _, raw := range requested {
		u := raw
		if _, ok := sg.byUnit[u]; !ok && !strings.Contains(u, ".") {
			if _, ok2 := sg.byUnit[u+".service"]; ok2 {
				u += ".service"
			}
		}
		if _, ok := sg.byUnit[u]; !ok {
			if own, isSub := sg.owner[u]; isSub {
				return nil, httpx.Unprocessable("unknown_service", "%q belongs to service %q; name %q instead", raw, own, own)
			}
			if !strings.Contains(raw, ".") {
				if own, isSub := sg.owner[raw+".service"]; isSub {
					return nil, httpx.Unprocessable("unknown_service", "%q belongs to service %q; name %q instead", raw, own, own)
				}
			}
			return nil, httpx.Unprocessable("unknown_service", "stack %q has no service named %q", stackName, raw)
		}
		set[u] = true
	}
	return set, nil
}

// validateDisabledSet checks that disabledSet is a valid set of disabled
// services under sg and returns it in manifest order.
func (sg *serviceGraph) validateDisabledSet(stackName string, disabledSet map[string]bool) ([]string, error) {
	disabled := sg.inOrder(disabledSet)
	for _, u := range disabled {
		if sg.byUnit[u].Required {
			return nil, httpx.Conflict("required_service", "%s is required by stack %q and cannot be disabled", u, stackName)
		}
		if req := sg.requiredDependent(u); req != "" {
			return nil, httpx.Conflict("required_service", "%s is needed by required service %s of stack %q and cannot be disabled", u, req, stackName)
		}
	}
	if len(sg.services) > 0 && len(disabled) >= len(sg.services) {
		return nil, httpx.Conflict("last_unit", "cannot disable every service of stack %q; stop the stack instead", stackName)
	}
	var enabledDeps []string
	for _, dep := range sg.dependentsOf(disabled) {
		if !disabledSet[dep] {
			enabledDeps = append(enabledDeps, dep)
		}
	}
	if len(enabledDeps) > 0 {
		return nil, httpx.Conflict("needed_by", "disabled services are needed by %s", strings.Join(enabledDeps, ", ")).
			With("needed_by", enabledDeps)
	}
	return disabled, nil
}

// validateDisabled validates a full set of disabled services (by main unit)
// against sg and returns them normalized and ordered by sg.services.
func (sg *serviceGraph) validateDisabled(stackName string, requested []string) ([]string, error) {
	set, err := sg.parseMainUnits(stackName, requested)
	if err != nil {
		return nil, err
	}
	return sg.validateDisabledSet(stackName, set)
}

// closeDisabled closes stored disabled services over sg for a manifest that is
// about to start (or be checked). Any non-required service that depends on a
// disabled service is disabled with it (returned in added). If a required
// service is disabled or needs a disabled service, or closing leaves no
// service enabled, blocker describes what keeps the manifest from starting.
func closeDisabled(sg *serviceGraph, stored []string) (closed, added []string, blocker *StackDisabledBlocker) {
	present := map[string]bool{}
	for _, u := range stored {
		if _, ok := sg.byUnit[u]; ok {
			present[u] = true
		}
	}
	if len(present) == 0 {
		return []string{}, nil, nil
	}
	presentOrdered := sg.inOrder(present)
	reqSet := map[string]bool{}
	causeSet := map[string]bool{}
	for _, u := range presentOrdered {
		if sg.byUnit[u].Required {
			reqSet[u] = true
			causeSet[u] = true
		}
		for _, dep := range sg.dependentsOf([]string{u}) {
			if sg.byUnit[dep].Required {
				reqSet[dep] = true
				causeSet[u] = true
			}
		}
	}
	if len(reqSet) > 0 {
		return presentOrdered, nil, &StackDisabledBlocker{
			Required: sg.inOrder(reqSet),
			Disabled: sg.inOrder(causeSet),
		}
	}
	closedSet := make(map[string]bool, len(present))
	for u := range present {
		closedSet[u] = true
	}
	for _, dep := range sg.dependentsOf(presentOrdered) {
		closedSet[dep] = true
	}
	closed = sg.inOrder(closedSet)
	for _, u := range closed {
		if !present[u] {
			added = append(added, u)
		}
	}
	if len(sg.services) > 0 && len(closed) >= len(sg.services) {
		return closed, added, &StackDisabledBlocker{
			Disabled:    presentOrdered,
			AllDisabled: true,
		}
	}
	return closed, added, nil
}

func blockerProblem(stackName string, b *StackDisabledBlocker) *httpx.Problem {
	if b.AllDisabled {
		return httpx.Conflict("last_unit",
			"stack %q: disabled services (%s) leave no service enabled under the manifest; enable one first",
			stackName, strings.Join(b.Disabled, ", ")).
			With("disabled", b.Disabled)
	}
	return httpx.Conflict("required_service",
		"stack %q: required service %s cannot run while %s is disabled; enable %s first",
		stackName, strings.Join(b.Required, ", "), strings.Join(b.Disabled, ", "), strings.Join(b.Disabled, ", ")).
		With("required", b.Required).
		With("disabled", b.Disabled)
}

// enabledCheckInput is the pure input to evaluateEnabled.
type enabledCheckInput struct {
	StackName         string
	Manifest          Manifest
	ExtraEdges        []serviceEdge
	StoredDisabled    []string
	StoredDeclined    []string
	ApprovalCarryover bool
	NewGrantKeys      []string
	// HasRev is set when the check is for a fetched commit (in.Rev); Approved
	// is then the approved manifest, empty when nothing is approved yet.
	HasRev          bool
	Approved        Manifest
	Vars            []storedVar
	VarsReadable    bool
	Running         bool
	StateDir        string
	RestartNeededFn func(declined []string) bool
	In              StackEnabledCheckIn
}

// evaluateEnabled is the pure decision function behind checkStackEnabled.
func evaluateEnabled(in enabledCheckInput) (StackEnabledCheck, error) {
	sg := newServiceGraph(in.Manifest, in.ExtraEdges...)
	var (
		disabledSet map[string]bool
		blocker     *StackDisabledBlocker
	)
	explicitDisabled := in.In.Disabled != nil
	if explicitDisabled {
		var err error
		disabledSet, err = sg.parseMainUnits(in.StackName, *in.In.Disabled)
		if err != nil {
			return StackEnabledCheck{}, err
		}
	} else if pre, ok := preselectDisabled(sg, in.Manifest, in.StackName, in.In.App); ok {
		disabledSet = pre
	} else {
		closed, _, b := closeDisabled(sg, in.StoredDisabled)
		blocker = b
		disabledSet = make(map[string]bool, len(closed))
		if b != nil {
			for _, u := range in.StoredDisabled {
				if _, ok := sg.byUnit[u]; ok {
					disabledSet[u] = true
				}
			}
		} else {
			for _, u := range closed {
				disabledSet[u] = true
			}
		}
	}

	baseDeclined := liveDeclined(in.StoredDeclined, in.Manifest)
	if in.ApprovalCarryover && len(in.NewGrantKeys) > 0 {
		newSet := make(map[string]bool, len(in.NewGrantKeys))
		for _, k := range in.NewGrantKeys {
			newSet[k] = true
		}
		baseDeclined = slices.DeleteFunc(slices.Clone(baseDeclined), func(k string) bool { return newSet[k] })
	}

	declinedSet := map[string]bool{}
	if in.In.Declined != nil {
		validated, err := validateDeclined(*in.In.Declined, in.StackName, in.Manifest)
		if err != nil {
			return StackEnabledCheck{}, err
		}
		for _, k := range validated {
			declinedSet[k] = true
		}
	} else {
		for _, k := range baseDeclined {
			declinedSet[k] = true
		}
	}

	switched := []string{}
	toggleTarget := ""
	if in.In.Toggle != nil {
		t := in.In.Toggle
		if (t.Service == "") == (t.Grant == "") {
			return StackEnabledCheck{}, httpx.Unprocessable("invalid_toggle", "toggle must set either service or grant, not both")
		}
		if t.Service != "" {
			target, ok := sg.resolveService(in.StackName, t.Service)
			if !ok {
				return StackEnabledCheck{}, httpx.Unprocessable("unknown_service", "stack %q has no service named %q", in.StackName, t.Service)
			}
			toggleTarget = target
			if !t.On {
				if !disabledSet[target] {
					if sg.byUnit[target].Required {
						return StackEnabledCheck{}, httpx.Conflict("required_service", "%s is required by stack %q and cannot be disabled", target, in.StackName)
					}
					cascadeSet := map[string]bool{}
					for _, dep := range sg.dependentsOf([]string{target}) {
						if disabledSet[dep] {
							continue
						}
						if sg.byUnit[dep].Required {
							return StackEnabledCheck{}, httpx.Conflict("required_service", "%s is needed by required service %s of stack %q and cannot be disabled", target, dep, in.StackName)
						}
						cascadeSet[dep] = true
					}
					nextSet := make(map[string]bool, len(disabledSet)+1+len(cascadeSet))
					for u := range disabledSet {
						nextSet[u] = true
					}
					nextSet[target] = true
					for u := range cascadeSet {
						nextSet[u] = true
					}
					if len(sg.services) > 0 && len(nextSet) >= len(sg.services) {
						return StackEnabledCheck{}, httpx.Conflict("last_unit", "cannot disable every service of stack %q; stop the stack instead", in.StackName)
					}
					switched = sg.inOrder(cascadeSet)
					disabledSet = nextSet
				}
			} else {
				if disabledSet[target] {
					cascadeSet := map[string]bool{}
					for _, need := range sg.needsOf([]string{target}) {
						if disabledSet[need] {
							cascadeSet[need] = true
						}
					}
					switched = sg.inOrder(cascadeSet)
					delete(disabledSet, target)
					for u := range cascadeSet {
						delete(disabledSet, u)
					}
				}
			}
		} else {
			allowed := manifestGrantKeys(in.Manifest)
			if !slices.Contains(allowed, t.Grant) {
				return StackEnabledCheck{}, httpx.Unprocessable("unknown_grant", "stack %q has no grant %q", in.StackName, t.Grant)
			}
			toggleTarget = t.Grant
			if t.On {
				delete(declinedSet, t.Grant)
			} else {
				declinedSet[t.Grant] = true
			}
		}
	}

	if explicitDisabled && in.In.Toggle == nil {
		if _, err := sg.validateDisabledSet(in.StackName, disabledSet); err != nil {
			return StackEnabledCheck{}, err
		}
		blocker = nil
	} else {
		_, _, blocker = closeDisabled(sg, sg.inOrder(disabledSet))
	}

	disabled := sg.inOrder(disabledSet)
	declinedRaw := make([]string, 0, len(declinedSet))
	for k := range declinedSet {
		declinedRaw = append(declinedRaw, k)
	}
	declined := liveDeclined(declinedRaw, in.Manifest)

	addedSvc := map[string]bool{}
	if in.HasRev {
		for _, svc := range NewServices(in.Approved, in.Manifest) {
			addedSvc[svc.Unit] = true
		}
	}

	services := make([]StackServiceVerdict, 0, len(sg.services))
	for _, svc := range sg.services {
		on := !disabledSet[svc.Unit]
		var (
			locked       bool
			lockReason   StackServiceLockReason
			switchesWith []string
		)
		if sg.isEffectivelyRequired(svc.Unit) {
			locked = true
			lockReason = ServiceLockRequired
		} else if on {
			cascade := make([]string, 0)
			for _, dep := range sg.dependentsOf([]string{svc.Unit}) {
				if !disabledSet[dep] {
					cascade = append(cascade, dep)
				}
			}
			if len(sg.services) > 0 && len(disabledSet)+1+len(cascade) >= len(sg.services) {
				locked = true
				lockReason = ServiceLockLastService
			} else if len(cascade) > 0 {
				switchesWith = cascade
			}
		} else {
			for _, need := range sg.needsOf([]string{svc.Unit}) {
				if disabledSet[need] {
					switchesWith = append(switchesWith, need)
				}
			}
		}
		services = append(services, StackServiceVerdict{
			Unit:         svc.Unit,
			Label:        svc.Label,
			Icon:         svc.Icon,
			Units:        slices.Clone(svc.Units),
			Needs:        sg.inOrderSlice(sg.needs[svc.Unit]),
			On:           on,
			Locked:       locked,
			LockReason:   lockReason,
			SwitchesWith: switchesWith,
			Added:        addedSvc[svc.Unit],
		})
	}

	manifestGrants := in.Manifest.Grants()
	changeByKey := map[string]StackGrantChange{}
	var removed []StackGrantChange
	if in.HasRev {
		for _, ch := range grantChanges(in.Approved, in.Manifest) {
			if ch.Change == GrantChangeRemoved {
				removed = append(removed, ch)
			} else {
				changeByKey[ch.Key] = ch
			}
		}
	}
	grants := make([]StackGrantVerdict, 0, len(manifestGrants)+len(removed))
	for _, g := range manifestGrants {
		v := StackGrantVerdict{
			Key:          g.Key,
			Kind:         StackGrantKind(g.Kind),
			Subject:      g.Subject,
			Fields:       unchangedFieldChanges(g.Fields),
			Reason:       g.Reason,
			On:           !declinedSet[g.Key],
			MayFail:      g.MayFail(),
			NeedsRestart: g.RequiresRestart(),
		}
		if ch, ok := changeByKey[g.Key]; ok {
			v.Change = ch.Change
			v.NeedsApproval = ch.NeedsApproval
			v.Fields = ch.Fields
		}
		grants = append(grants, v)
	}
	for _, ch := range removed {
		grants = append(grants, StackGrantVerdict{
			Key:          ch.Key,
			Kind:         ch.Kind,
			Subject:      ch.Subject,
			Fields:       ch.Fields,
			Reason:       ch.Reason,
			MayFail:      ch.MayFail,
			NeedsRestart: ch.RequiresRestart,
			Change:       GrantChangeRemoved,
		})
	}

	missing := missingIn(in.Manifest, in.Vars, declined, in.StateDir)
	if missing == nil {
		missing = []string{}
	}
	varsReady := in.VarsReadable && len(missing) == 0

	restartNeeded := false
	if in.Running {
		if in.RestartNeededFn != nil {
			restartNeeded = in.RestartNeededFn(declined)
		} else {
			prevSet := map[string]bool{}
			for _, k := range liveDeclined(in.StoredDeclined, in.Manifest) {
				prevSet[k] = true
			}
			for _, g := range manifestGrants {
				if g.RequiresRestart() && (prevSet[g.Key] != declinedSet[g.Key]) {
					restartNeeded = true
					break
				}
			}
		}
	}

	return StackEnabledCheck{
		Disabled:         disabled,
		Declined:         declined,
		Switched:         switched,
		ToggleTarget:     toggleTarget,
		Services:         services,
		Grants:           grants,
		VariablesReady:   varsReady,
		MissingVariables: missing,
		RestartNeeded:    restartNeeded,
		Blocker:          blocker,
	}, nil
}

// preselectDisabled returns the disabled set that starts a check from the
// picked app: the app, the required services and the support services (not
// apps), with every service they need, stay on; the other apps are off. ok is
// false when app is empty or not one of m's apps, so the stored set applies.
// When preselection would disable every service, nothing is disabled.
func preselectDisabled(sg *serviceGraph, m Manifest, stackName, app string) (map[string]bool, bool) {
	if app == "" {
		return nil, false
	}
	picked, ok := sg.resolveService(stackName, app)
	if !ok {
		return nil, false
	}
	isApp := map[string]bool{}
	for _, a := range Apps(m) {
		isApp[a.Unit] = true
	}
	if !isApp[picked] {
		return nil, false
	}
	keep := []string{picked}
	for _, svc := range sg.services {
		if svc.Unit != picked && (!isApp[svc.Unit] || sg.isEffectivelyRequired(svc.Unit)) {
			keep = append(keep, svc.Unit)
		}
	}
	keep = append(keep, sg.needsOf(keep)...)
	disabled := map[string]bool{}
	for _, svc := range sg.services {
		if !slices.Contains(keep, svc.Unit) {
			disabled[svc.Unit] = true
		}
	}
	if len(disabled) >= len(sg.services) {
		return map[string]bool{}, true
	}
	return disabled, true
}

// extraServiceEdges reads systemd RequiredBy=/BoundBy= (when running and not
// frozen) and built unit-file Requires=/BindsTo= (when g is built) for m.
func (s *Service) extraServiceEdges(ctx context.Context, name string, m Manifest, g *store.StackGeneration, running, frozen bool) []serviceEdge {
	if g == nil || len(m.Health.Units) == 0 {
		return nil
	}
	var edges []serviceEdge
	if running && !frozen {
		for unit, deps := range s.systemdDependents(ctx, name, m.Health.Units) {
			for _, dep := range deps {
				edges = append(edges, serviceEdge{Dependent: dep, Needed: unit})
			}
		}
	}
	if g.System != "" {
		for _, u := range m.Health.Units {
			for _, target := range unitFileHardDeps(g.System, u) {
				edges = append(edges, serviceEdge{Dependent: u, Needed: target})
			}
		}
	}
	return edges
}

// serviceDeps builds the full service dependency graph for stack r under
// manifest m.
func (s *Service) serviceDeps(ctx context.Context, r store.Stack, m Manifest, g *store.StackGeneration, running, frozen bool) *serviceGraph {
	return newServiceGraph(m, s.extraServiceEdges(ctx, r.Name, m, g, running, frozen)...)
}

// systemdDependents reads RequiredBy= and BoundBy= for units inside a running
// stack in one systemctl show call.
func (s *Service) systemdDependents(ctx context.Context, stack string, units []string) map[string][]string {
	args := append([]string{"--machine=" + stack, "show", "--property=Id,RequiredBy,BoundBy", "--"}, units...)
	res, err := s.r.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: "systemctl", Args: args})
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, block := range strings.Split(res.Stdout, "\n\n") {
		p := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				p[k] = v
			}
		}
		id := p["Id"]
		if id == "" {
			continue
		}
		for _, dep := range slices.Concat(strings.Fields(p["RequiredBy"]), strings.Fields(p["BoundBy"])) {
			if !slices.Contains(out[id], dep) {
				out[id] = append(out[id], dep)
			}
		}
	}
	return out
}

// unitFileHardDeps reads Requires= and BindsTo= (including .d/*.conf drop-ins
// and .requires/ directory symlinks) for unit from a built NixOS system's
// etc/systemd/system directory. Systemd drops a unit's fragment while masked
// (reporting empty RequiredBy/BoundBy/Requires/BindsTo), and a stopped stack
// has no running systemd, so reading the built system keeps the hard
// dependency edges available for enabling and stopped-stack checks.
func unitFileHardDeps(systemPath, unit string) []string {
	unitsDir := filepath.Join(systemPath, "etc", "systemd", "system")
	var reqs, binds []string
	if b, err := os.ReadFile(filepath.Join(unitsDir, unit)); err == nil {
		parseUnitHardDeps(string(b), &reqs, &binds)
	}
	if entries, err := os.ReadDir(filepath.Join(unitsDir, unit+".d")); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(unitsDir, unit+".d", e.Name())); err == nil {
				parseUnitHardDeps(string(b), &reqs, &binds)
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Join(unitsDir, unit+".requires")); err == nil {
		for _, e := range entries {
			reqs = append(reqs, e.Name())
		}
	}
	var out []string
	for _, u := range slices.Concat(reqs, binds) {
		if u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

// parseUnitHardDeps parses [Unit] Requires= and BindsTo= directives from a
// systemd unit file or drop-in, honouring empty-value resets and trailing-\
// line continuations per systemd.unit(5).
func parseUnitHardDeps(content string, reqs, binds *[]string) {
	lines := strings.Split(content, "\n")
	inUnit := false
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		for strings.HasSuffix(line, `\`) && i+1 < len(lines) {
			line = strings.TrimSuffix(line, `\`) + " " + strings.TrimSpace(lines[i+1])
			i++
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inUnit = line == "[Unit]"
			continue
		}
		if !inUnit {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "Requires":
			if v == "" {
				*reqs = nil
			} else {
				*reqs = append(*reqs, strings.Fields(v)...)
			}
		case "BindsTo":
			if v == "" {
				*binds = nil
			} else {
				*binds = append(*binds, strings.Fields(v)...)
			}
		}
	}
}

// CheckEnabled evaluates a proposed disabled-services and declined-grants
// state (or a single toggle) for stack name without changing anything.
// When in.Rev is set, checks against the fetched manifest (for an approval);
// otherwise checks against the running generation's manifest with systemd
// edges (or the approved/fetched manifest before the first build).
func (s *Service) CheckEnabled(ctx context.Context, name string, in StackEnabledCheckIn) (StackEnabledCheck, error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return StackEnabledCheck{}, err
	}
	var (
		m                 Manifest
		edges             []serviceEdge
		approvalCarryover bool
		newGrantKeys      []string
		g                 *store.StackGeneration
		running           bool
		hasRev            bool
		approvedM         Manifest
	)
	if in.Rev != "" {
		if r.FetchedRev != in.Rev {
			return StackEnabledCheck{}, httpx.Conflict("stale_rev",
				"stack %q is now at commit %s, not %s; look at it again before approving", name, r.FetchedRev, in.Rev)
		}
		m, err = s.fetchedManifest(r)
		if err != nil {
			return StackEnabledCheck{}, err
		}
		hasRev = true
		if approved, hasApproved, aerr := s.approvedManifest(r); aerr == nil && hasApproved {
			approvedM = approved
			approvalCarryover = true
			for _, ng := range NewGrants(approved, m) {
				newGrantKeys = append(newGrantKeys, ng.Key)
			}
		}
	} else {
		g, err = s.generation(ctx, r)
		if err != nil {
			return StackEnabledCheck{}, err
		}
		if g != nil {
			m, err = s.genManifest(g)
			if err != nil {
				return StackEnabledCheck{}, err
			}
			running = s.isRunning(ctx, name)
			frozen := running && s.frozen(ctx, name)
			edges = s.extraServiceEdges(ctx, name, m, g, running, frozen)
		} else {
			m, err = s.targetManifest(r)
			if err != nil {
				return StackEnabledCheck{}, err
			}
		}
	}

	stored, varsErr := s.loadStored(name)
	storedDis, storedDec := storedEnabled(r)

	loc := s.resolveState(ctx, name)
	var restartFn func([]string) bool
	if running && g != nil && varsErr == nil && loc.Path != "" {
		gens := []store.StackGeneration{*g}
		prevAPI := tokenEnforcer.selectFrom(filterManifest(m, storedDec).GrantEntries())
		restartFn = func(declined []string) bool {
			cand := r
			cand.DeclinedGrants = encodeDeclined(declined)
			if s.restartNeeded(cand, loc.Path, gens, stored.Variables, stored.Folders) {
				return true
			}
			nextAPI := tokenEnforcer.selectFrom(filterManifest(m, declined).GrantEntries())
			return !equalGrantEntries(prevAPI, nextAPI)
		}
	}

	return evaluateEnabled(enabledCheckInput{
		StackName:         name,
		StateDir:          s.host.StateDir,
		Manifest:          m,
		ExtraEdges:        edges,
		StoredDisabled:    storedDis,
		StoredDeclined:    storedDec,
		ApprovalCarryover: approvalCarryover,
		NewGrantKeys:      newGrantKeys,
		HasRev:            hasRev,
		Approved:          approvedM,
		Vars:              stored.Variables,
		VarsReadable:      varsErr == nil,
		Running:           running,
		RestartNeededFn:   restartFn,
		In:                in,
	})
}

// SetEnabled sets a stack's disabled services and/or declined grants under the
// stack's lock. An absent field keeps its stored value; an empty slice enables
// all services or approves all grants. Checked against the running generation's
// manifest (with systemd edges) once built, or against the approved/fetched
// manifest before the first build.
func (s *Service) SetEnabled(ctx context.Context, name string, in StackEnabledSet) (Stack, error) {
	if _, err := s.row(ctx, name); err != nil {
		return Stack{}, err
	}
	if in.Disabled == nil && in.Declined == nil {
		return s.Get(ctx, name)
	}
	release, err := s.hold(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	defer release()
	r, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	g, err := s.generation(ctx, r)
	if err != nil {
		return Stack{}, err
	}
	var m Manifest
	if g != nil {
		m, err = s.genManifest(g)
		if err != nil {
			return Stack{}, err
		}
	} else {
		m, err = s.targetManifest(r)
		if err != nil {
			return Stack{}, err
		}
	}
	approved, hasApproved, err := s.approvedManifest(r)
	if err != nil {
		return Stack{}, err
	}
	running := g != nil && s.isRunning(ctx, name)
	frozen := running && s.frozen(ctx, name)

	prevDisabled, prevDeclined := storedEnabled(r)
	var (
		nextDisabledToStore []string
		oldGenMasks         []string
		newGenMasks         []string
		updateDisabled      bool
	)
	if in.Disabled != nil {
		if s.host.UnitsDir == "" && len(*in.Disabled) > 0 {
			return Stack{}, errors.New("no directory for disabled services is configured")
		}
		if frozen {
			return Stack{}, stackFrozen(name)
		}
		sg := s.serviceDeps(ctx, r, m, g, running, frozen)
		nextDisabled, err := sg.validateDisabled(name, *in.Disabled)
		if err != nil {
			return Stack{}, err
		}
		// Keep disabled entries stored for services that only exist in a
		// pending approved update not yet built.
		nextDisabledToStore = slices.Clone(nextDisabled)
		if g != nil && hasApproved {
			for _, u := range disabledServicesFor(prevDisabled, approved) {
				if _, inGen := sg.byUnit[u]; !inGen && !slices.Contains(nextDisabledToStore, u) {
					nextDisabledToStore = append(nextDisabledToStore, u)
				}
			}
		}
		if g != nil {
			oldGenMasks = viewEnabled(m, prevDisabled, prevDeclined).masks
			newGenMasks = viewEnabled(m, nextDisabledToStore, prevDeclined).masks
		}
		updateDisabled = true
	}

	var (
		nextDeclinedToStore []string
		updateDeclined      bool
	)
	if in.Declined != nil {
		nextDeclined, err := validateDeclined(*in.Declined, name, m)
		if err != nil {
			return Stack{}, err
		}
		// Keep declined entries stored for grants that only exist in a pending
		// approved update not yet built.
		nextDeclinedToStore = slices.Clone(nextDeclined)
		if g != nil && hasApproved {
			genKeys := manifestGrantKeys(m)
			for _, k := range liveDeclined(prevDeclined, approved) {
				if !slices.Contains(genKeys, k) && !slices.Contains(nextDeclinedToStore, k) {
					nextDeclinedToStore = append(nextDeclinedToStore, k)
				}
			}
		}
		if err := s.grantClash(ctx, name, filterManifest(m, nextDeclinedToStore).GrantEntries()); err != nil {
			return Stack{}, err
		}
		if hasApproved {
			if err := s.grantClash(ctx, name, filterManifest(approved, nextDeclinedToStore).GrantEntries()); err != nil {
				return Stack{}, err
			}
		}
		updateDeclined = true
	}

	if err := s.st.Tx(ctx, func(q *store.Queries) error {
		if updateDisabled {
			if err := q.SetStackMaskedUnits(ctx, store.SetStackMaskedUnitsParams{
				Name: name, MaskedUnits: encodeMasks(nextDisabledToStore),
			}); err != nil {
				return err
			}
		}
		if updateDeclined {
			if err := q.SetStackDeclinedGrants(ctx, store.SetStackDeclinedGrantsParams{
				Name: name, DeclinedGrants: encodeDeclined(nextDeclinedToStore),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return Stack{}, err
	}

	if updateDisabled && g != nil {
		if err := s.writeMasks(name, newGenMasks); err != nil {
			return Stack{}, fmt.Errorf("writing the stack's disabled services: %w", err)
		}
		if running {
			if err := s.applyLiveMasks(ctx, r, oldGenMasks, newGenMasks); err != nil {
				return Stack{}, err
			}
		}
		s.mu.Lock()
		s.unitsAt = time.Time{}
		s.mu.Unlock()
	}
	if updateDeclined {
		if hasApproved {
			s.materializePathsLogged(name, filterManifest(approved, nextDeclinedToStore))
			s.syncAPITokenLogged(ctx, name)
		}
		r.DeclinedGrants = encodeDeclined(nextDeclinedToStore)
		if err := s.applyLiveGrants(ctx, r, prevDeclined, nextDeclinedToStore); err != nil {
			return Stack{}, err
		}
	}
	s.writeLock(ctx)
	s.log.Info("stack enabled state updated", "stack", name,
		"disabled_set", updateDisabled, "declined_set", updateDeclined)
	return s.Get(ctx, name)
}

// approveWithEnabled runs ApproveStack under the stack's lock, validating
// disabled services and declined grants against the fetched manifest being
// approved and committing approval + choices in one transaction.
func (s *Service) approveWithEnabled(ctx context.Context, name string, req StackApprove) (Stack, error) {
	if _, err := s.row(ctx, name); err != nil {
		return Stack{}, err
	}
	release, err := s.hold(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	defer release()
	r, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	if err := s.invalid(ctx, r); err != nil {
		return Stack{}, err
	}
	fetched, err := s.fetchedManifest(r)
	if err != nil {
		return Stack{}, err
	}
	if r.FetchedRev != req.Rev {
		return Stack{}, httpx.Conflict("stale_rev",
			"stack %q is now at commit %s, not %s; look at it again before approving", name, r.FetchedRev, req.Rev)
	}
	approved, hasApproved, err := s.approvedManifest(r)
	if err != nil {
		return Stack{}, err
	}
	g, err := s.generation(ctx, r)
	if err != nil {
		return Stack{}, err
	}
	var (
		gm      Manifest
		running bool
		frozen  bool
	)
	if g != nil {
		gm, err = s.genManifest(g)
		if err != nil {
			return Stack{}, err
		}
		running = s.isRunning(ctx, name)
		frozen = running && s.frozen(ctx, name)
	}

	prevDisabled, prevDeclined := storedEnabled(r)
	nextDeclined := slices.Clone(prevDeclined)
	updateDeclined := false
	if req.Declined != nil {
		validated, err := validateDeclined(*req.Declined, name, fetched)
		if err != nil {
			return Stack{}, err
		}
		nextDeclined = slices.Clone(validated)
		// Preserve declined choices for grants that only exist in the still-running
		// generation until the approved update switches to fetched.
		if g != nil {
			fetchedKeys := manifestGrantKeys(fetched)
			for _, k := range liveDeclined(prevDeclined, gm) {
				if !slices.Contains(fetchedKeys, k) && !slices.Contains(nextDeclined, k) {
					nextDeclined = append(nextDeclined, k)
				}
			}
		}
		updateDeclined = true
	} else if hasApproved && len(nextDeclined) > 0 {
		newKeys := map[string]bool{}
		for _, ng := range NewGrants(approved, fetched) {
			newKeys[ng.Key] = true
		}
		if len(newKeys) > 0 {
			nextDeclined = slices.DeleteFunc(nextDeclined, func(k string) bool { return newKeys[k] })
			updateDeclined = len(nextDeclined) != len(prevDeclined)
		}
	}
	if err := s.grantClash(ctx, name, filterManifest(fetched, nextDeclined).GrantEntries()); err != nil {
		return Stack{}, err
	}
	if g != nil {
		if err := s.grantClash(ctx, name, filterManifest(gm, nextDeclined).GrantEntries()); err != nil {
			return Stack{}, err
		}
	}

	var (
		nextDisabledToStore []string
		oldGenMasks         []string
		newGenMasks         []string
	)
	if req.Disabled != nil {
		if s.host.UnitsDir == "" && len(*req.Disabled) > 0 {
			return Stack{}, errors.New("no directory for disabled services is configured")
		}
		sg := newServiceGraph(fetched)
		nextDisabled, err := sg.validateDisabled(name, *req.Disabled)
		if err != nil {
			return Stack{}, err
		}
		nextDisabledToStore = slices.Clone(nextDisabled)
		if g != nil {
			// Preserve disabled entries for services that only exist in the
			// still-running generation until the update switches to fetched.
			for _, u := range disabledServicesFor(prevDisabled, gm) {
				if _, inFetched := sg.byUnit[u]; !inFetched && !slices.Contains(nextDisabledToStore, u) {
					nextDisabledToStore = append(nextDisabledToStore, u)
				}
			}
			oldGenMasks = viewEnabled(gm, prevDisabled, prevDeclined).masks
			newGenMasks = viewEnabled(gm, nextDisabledToStore, prevDeclined).masks
			if running && !slices.Equal(oldGenMasks, newGenMasks) && frozen {
				return Stack{}, stackFrozen(name)
			}
		}
	}

	now := s.now().UnixMilli()
	err = s.st.Tx(ctx, func(q *store.Queries) error {
		n, err := q.ApproveStackFetched(ctx, store.ApproveStackFetchedParams{
			Name: name, Rev: req.Rev, Now: now,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.Conflict("stale_rev",
				"stack %q is now at commit %s, not %s; look at it again before approving", name, r.FetchedRev, req.Rev)
		}
		// The first approval installs the stack: from then on it starts
		// at boot. A later approval leaves the operator's choice alone.
		if r.ApprovedRev == "" {
			if err := q.SetStackAutostart(ctx, store.SetStackAutostartParams{Name: name, Autostart: 1}); err != nil {
				return err
			}
		}
		if req.Disabled != nil {
			if err := q.SetStackMaskedUnits(ctx, store.SetStackMaskedUnitsParams{
				Name: name, MaskedUnits: encodeMasks(nextDisabledToStore),
			}); err != nil {
				return err
			}
		}
		if updateDeclined {
			if err := q.SetStackDeclinedGrants(ctx, store.SetStackDeclinedGrantsParams{
				Name: name, DeclinedGrants: encodeDeclined(nextDeclined),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Stack{}, err
	}
	if req.Disabled != nil && g != nil {
		if err := s.writeMasks(name, newGenMasks); err != nil {
			return Stack{}, fmt.Errorf("writing the stack's disabled services: %w", err)
		}
		if running {
			if err := s.applyLiveMasks(ctx, r, oldGenMasks, newGenMasks); err != nil {
				return Stack{}, err
			}
		}
		s.mu.Lock()
		s.unitsAt = time.Time{}
		s.mu.Unlock()
	}
	s.log.Info("stack approved", "stack", name, "rev", req.Rev)
	// Approving a path with a default chooses that directory; it stays the
	// stack's when a later commit changes the default.
	s.materializePathsLogged(name, filterManifest(fetched, nextDeclined))
	s.syncAPITokenLogged(ctx, name)
	s.refreshNixpkgs(ctx, name)
	s.refreshHostIDs(ctx, name)
	if updateDeclined {
		r.DeclinedGrants = encodeDeclined(nextDeclined)
		if err := s.applyLiveGrants(ctx, r, prevDeclined, nextDeclined); err != nil {
			s.log.Warn("stack live grants not refreshed after approve", "stack", name, "error", err)
		}
	}
	s.writeLock(ctx)
	return s.Get(ctx, name)
}

// updateBlocker reports whether r's stored disabled services block r's
// approved manifest from starting.
func updateBlocker(r store.Stack, approved Manifest, hasApproved bool) *StackDisabledBlocker {
	if !hasApproved {
		return nil
	}
	storedDis, _ := storedEnabled(r)
	if len(storedDis) == 0 {
		return nil
	}
	_, _, blocker := closeDisabled(newServiceGraph(approved), storedDis)
	return blocker
}

// disabledGate refuses to start or update r when its stored disabled services
// block its approved manifest.
func (s *Service) disabledGate(r store.Stack) error {
	approved, hasApproved, err := s.approvedManifest(r)
	if err != nil || !hasApproved {
		return err
	}
	if b := updateBlocker(r, approved, true); b != nil {
		return blockerProblem(r.Name, b)
	}
	return nil
}

// reconcileForStart closes r's stored disabled services over m (including built
// unit-file hard deps when g is non-nil) before m starts. Any non-required
// service that depends on a disabled one is persisted as disabled and recorded
// in o's update attempt log. If a required service is blocked or no service
// remains enabled, it returns a conflict error without modifying the row.
func (s *Service) reconcileForStart(ctx context.Context, r store.Stack, g *store.StackGeneration, m Manifest, o *operation) (store.Stack, error) {
	storedDis, _ := storedEnabled(r)
	if len(storedDis) == 0 {
		return r, nil
	}
	var edges []serviceEdge
	if g != nil && g.System != "" {
		for _, u := range m.Health.Units {
			for _, target := range unitFileHardDeps(g.System, u) {
				edges = append(edges, serviceEdge{Dependent: u, Needed: target})
			}
		}
	}
	sg := newServiceGraph(m, edges...)
	closed, added, blocker := closeDisabled(sg, storedDis)
	if blocker != nil {
		return r, blockerProblem(r.Name, blocker)
	}
	if len(added) == 0 {
		return r, nil
	}
	toStore := slices.Clone(closed)
	if approved, hasApproved, err := s.approvedManifest(r); err == nil && hasApproved {
		for _, u := range disabledServicesFor(storedDis, approved) {
			if _, inM := sg.byUnit[u]; !inM && !slices.Contains(toStore, u) {
				toStore = append(toStore, u)
			}
		}
	}
	encoded := encodeMasks(toStore)
	if err := s.st.Queries().SetStackMaskedUnits(ctx, store.SetStackMaskedUnitsParams{
		Name: r.Name, MaskedUnits: encoded,
	}); err != nil {
		return r, err
	}
	r.MaskedUnits = encoded
	s.writeLock(ctx)
	s.mu.Lock()
	s.unitsAt = time.Time{}
	s.mu.Unlock()
	if o != nil {
		s.logf(o, "disabled %s (needs disabled service)", strings.Join(added, ", "))
	}
	s.event(r.Name, journal.Info, "disabled %s (needs disabled service)", strings.Join(added, ", "))
	s.log.Info("stack disabled services closed for manifest", "stack", r.Name, "added", added, "disabled", toStore)
	return r, nil
}

// restoreEnabled normalizes and closes a lock entry's disabled services and
// declined grants for m.
func restoreEnabled(m Manifest, lockedDisabled, lockedDeclined []string) (disabled, declined []string, effective Manifest) {
	declined = liveDeclined(lockedDeclined, m)
	effective = filterManifest(m, declined)
	sg := newServiceGraph(m)
	closed, _, blocker := closeDisabled(sg, lockedDisabled)
	if blocker != nil {
		// Keep only non-required stored entries if a lock came from an edited file.
		disabled = disabledServicesFor(lockedDisabled, m)
	} else {
		disabled = closed
	}
	return disabled, declined, effective
}

// storedMasks are the disabled services (by main unit) stored on r.
func storedMasks(r store.Stack) []string {
	var out []string
	if r.MaskedUnits == "" || json.Unmarshal([]byte(r.MaskedUnits), &out) != nil {
		return nil
	}
	return out
}

func encodeMasks(masks []string) string {
	if masks == nil {
		masks = []string{}
	}
	b, _ := json.Marshal(masks)
	return string(b)
}

// storedDeclined are the grant keys r's operator declined, as stored.
func storedDeclined(r store.Stack) []string {
	var out []string
	if r.DeclinedGrants == "" || json.Unmarshal([]byte(r.DeclinedGrants), &out) != nil {
		return nil
	}
	return out
}

func encodeDeclined(keys []string) string {
	if keys == nil {
		keys = []string{}
	}
	b, _ := json.Marshal(keys)
	return string(b)
}

// disabledServicesFor returns the main units of m's resolved services that are
// present in stored and not marked required, in m.ResolvedServices() order.
// A stored entry that m no longer has (or that is now grouped under another
// service) is ignored.
func disabledServicesFor(stored []string, m Manifest) []string {
	if len(stored) == 0 {
		return nil
	}
	var out []string
	for _, s := range m.ResolvedServices() {
		if !s.Required && slices.Contains(stored, s.Unit) {
			out = append(out, s.Unit)
		}
	}
	return out
}

// expandMasks expands disabled services (by main unit) into every unit that
// must be masked under m: each disabled service's main unit plus its grouped
// units and helpers, in manifest order.
func expandMasks(disabledServices []string, m Manifest) []string {
	if len(disabledServices) == 0 {
		return nil
	}
	var out []string
	for _, s := range m.ResolvedServices() {
		if !slices.Contains(disabledServices, s.Unit) {
			continue
		}
		for _, u := range s.AllUnits() {
			if !slices.Contains(out, u) {
				out = append(out, u)
			}
		}
	}
	return out
}

// enabled is units without the disabled ones.
func enabled(units, masks []string) []string {
	out := []string{}
	for _, u := range units {
		if !slices.Contains(masks, u) {
			out = append(out, u)
		}
	}
	return out
}

// manifestGrantKeys returns the unique grant keys declared by ms, in order.
func manifestGrantKeys(ms ...Manifest) []string {
	var out []string
	for _, m := range ms {
		for _, g := range m.Grants() {
			if !slices.Contains(out, g.Key) {
				out = append(out, g.Key)
			}
		}
	}
	return out
}

// liveDeclined returns the keys from declined that appear in ms, deduplicated
// and in manifest order.
func liveDeclined(declined []string, ms ...Manifest) []string {
	out := []string{}
	if len(declined) == 0 {
		return out
	}
	for _, k := range manifestGrantKeys(ms...) {
		if slices.Contains(declined, k) {
			out = append(out, k)
		}
	}
	return out
}

// validateDeclined checks that every key in declined is a grant of at least
// one manifest in ms, and returns the deduplicated set in manifest order.
func validateDeclined(declined []string, name string, ms ...Manifest) ([]string, error) {
	allowed := manifestGrantKeys(ms...)
	for _, k := range declined {
		if !slices.Contains(allowed, k) {
			return nil, httpx.Unprocessable("unknown_grant", "stack %q has no grant %q", name, k)
		}
	}
	return liveDeclined(declined, ms...), nil
}

// filterManifest returns a copy of m with every grant whose key is in
// declined removed.
func filterManifest(m Manifest, declined []string) Manifest {
	if len(declined) == 0 {
		return m
	}
	out := m
	out.grants = filterGrants(m.grants, declined)
	return out
}

// applyLiveGrants updates Caddy routes and firewall/relay/tunnel/mDNS rules
// for a running stack when its declined grants change. Grants owned by a
// restart-requiring enforcer touch nothing live and instead flag
// restart_needed.
func (s *Service) applyLiveGrants(ctx context.Context, r store.Stack, prev, next []string) error {
	if !s.isRunning(ctx, r.Name) || r.Subnet == "" {
		return nil
	}
	m, err := s.runningManifest(ctx, r)
	if err != nil {
		return err
	}
	prevEntries := filterManifest(m, prev).GrantEntries()
	nextEntries := filterManifest(m, next).GrantEntries()
	if !equalGrantEntries(routesEnforcer.selectFrom(prevEntries), routesEnforcer.selectFrom(nextEntries)) {
		if err := s.writeRoutes(ctx, r.Name, stackAddr(r.Subnet), nextEntries); err != nil {
			return err
		}
	}
	netChanged := false
	for _, enf := range []*grantEnforcer{&firewallEnforcer, &discoveryEnforcer, &announceEnforcer} {
		if !equalGrantEntries(enf.selectFrom(prevEntries), enf.selectFrom(nextEntries)) {
			netChanged = true
			break
		}
	}
	if netChanged {
		s.netMu.Lock()
		err := s.refreshNetLocked(ctx, r.Name, false)
		s.netMu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

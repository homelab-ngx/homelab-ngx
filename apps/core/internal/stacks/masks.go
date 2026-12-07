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
	"homelab-ngx.com/core/internal/store"
)

// A disabled service is a service of the stack's manifest (by its main unit)
// that the operator masked: its main unit and every unit in its units list
// (helpers included) stop at once, stay stopped across restarts and updates,
// and cannot be started until enabled again.
//
// /etc in a stack is its NixOS system's, rebuilt on every switch, and a
// runtime mask (/run/systemd/system) ranks below it, so neither can mask a
// NixOS unit. /run/systemd/system.control ranks above /etc: a "<unit> ->
// /dev/null" link there masks it. The daemon keeps those links in a
// directory on the host's tmpfs (Host.UnitsDir/<name>) and binds it
// read-only at /run/systemd/system.control when it boots a stack that has a
// disabled service. A stack booted without that bind gets the link written
// into its own /run instead; either way a daemon-reload makes it count.

// stackMaskDir is where a stack's systemd reads the masks.
const stackMaskDir = "/run/systemd/system.control"

// unitsDir is the host's directory of the stack's mask links.
func (s *Service) unitsDir(name string) string { return filepath.Join(s.host.UnitsDir, name) }

// storedMasks are the disabled services (by main unit) stored on r.
func storedMasks(r store.Stack) []string {
	var out []string
	if r.MaskedUnits == "" || json.Unmarshal([]byte(r.MaskedUnits), &out) != nil {
		return nil
	}
	return out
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

// liveMasks are all units of manifest m that must be masked for r: each
// disabled service expanded to its main unit and every unit in its units list
// (helpers included). A unit a disabled service gains in a newer manifest is
// included automatically.
func liveMasks(r store.Stack, m Manifest) []string {
	return expandMasks(disabledServicesFor(storedMasks(r), m), m)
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

// diffMasks returns units present only in newMasks (added) and only in
// oldMasks (removed).
func diffMasks(oldMasks, newMasks []string) (added, removed []string) {
	for _, u := range newMasks {
		if !slices.Contains(oldMasks, u) {
			added = append(added, u)
		}
	}
	for _, u := range oldMasks {
		if !slices.Contains(newMasks, u) {
			removed = append(removed, u)
		}
	}
	return added, removed
}

// stackMasks are the masked units of the stack name under manifest m;
// none when the stack cannot be read.
func (s *Service) stackMasks(ctx context.Context, name string, m Manifest) []string {
	r, err := s.st.Queries().GetStack(ctx, name)
	if err != nil {
		return nil
	}
	return liveMasks(r, m)
}

// writeMasks makes the stack's mask directory hold a link for each of
// masks and nothing else. The directory is changed in place, never
// replaced: a running stack may have it bound.
func (s *Service) writeMasks(name string, masks []string) error {
	if s.host.UnitsDir == "" {
		return nil
	}
	dir := s.unitsDir(name)
	// Readable by all: inside the stack the directory belongs to nobody,
	// and the stack's systemd must read it.
	if err := mkdirs(0o755, s.host.UnitsDir, dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !slices.Contains(masks, e.Name()) {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	for _, u := range masks {
		p := filepath.Join(dir, u)
		if t, err := os.Readlink(p); err == nil && t == os.DevNull {
			continue
		}
		_ = os.RemoveAll(p)
		errs = append(errs, os.Symlink(os.DevNull, p))
	}
	return errors.Join(errs...)
}

// removeMasks deletes a removed stack's mask directory.
func (s *Service) removeMasks(name string) error {
	if s.host.UnitsDir == "" {
		return nil
	}
	return os.RemoveAll(s.unitsDir(name))
}

// maskBound reports whether the boot arguments bind the mask directory.
func maskBound(args []string) bool {
	return slices.ContainsFunc(args, isMaskBind)
}

func isMaskBind(arg string) bool {
	return strings.HasPrefix(arg, "--bind-ro=") && strings.HasSuffix(arg, ":"+stackMaskDir)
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

func newServiceGraph(m Manifest) *serviceGraph {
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
	var out []string
	for _, s := range sg.services {
		if set[s.Unit] {
			out = append(out, s.Unit)
		}
	}
	return out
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

// validateDisabled validates a full set of disabled services (by main unit)
// against sg and returns them normalized and ordered by sg.services.
func (sg *serviceGraph) validateDisabled(stackName string, requested []string) ([]string, error) {
	disabledSet := make(map[string]bool, len(requested))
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
		disabledSet[u] = true
	}
	disabled := sg.inOrder(disabledSet)
	for _, u := range disabled {
		if sg.byUnit[u].Required {
			return nil, httpx.Conflict("required_service", "%s is required by stack %q and cannot be disabled", u, stackName)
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

// serviceDeps builds the full service dependency graph for stack r under
// manifest m: manifest needs plus, when generation g is built, systemd's
// RequiredBy=/BoundBy= (live when running) and the built generation's unit
// files (Requires=/BindsTo= and .requires/, which stay readable even when a
// stack is stopped or a unit is currently masked).
func (s *Service) serviceDeps(ctx context.Context, r store.Stack, m Manifest, g *store.StackGeneration, running bool) *serviceGraph {
	sg := newServiceGraph(m)
	if g == nil || len(m.Health.Units) == 0 {
		return sg
	}
	if running {
		for unit, deps := range s.systemdDependents(ctx, r.Name, m.Health.Units) {
			for _, dep := range deps {
				if sg.health[dep] {
					sg.addEdge(dep, unit)
				}
			}
		}
	}
	if g.System != "" {
		for _, u := range m.Health.Units {
			for _, target := range unitFileHardDeps(g.System, u) {
				if sg.health[target] {
					sg.addEdge(u, target)
				}
			}
		}
	}
	return sg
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

// SetServices replaces the stack's disabled services set (by main unit). It
// works before and after the first build. When the stack is running, newly
// disabled services (including their grouped units and helpers) are masked and
// stopped now, and newly enabled services are unmasked without starting them.
func (s *Service) SetServices(ctx context.Context, name string, disabled []string) (Stack, error) {
	if _, err := s.row(ctx, name); err != nil {
		return Stack{}, err
	}
	if s.host.UnitsDir == "" && len(disabled) > 0 {
		return Stack{}, errors.New("no directory for disabled services is configured")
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
	m, err := targetManifest(r)
	if err != nil {
		return Stack{}, err
	}
	g, err := s.generation(ctx, r)
	if err != nil {
		return Stack{}, err
	}
	running := g != nil && s.isRunning(ctx, name)
	if running && s.frozen(ctx, name) {
		return Stack{}, stackFrozen(name)
	}
	sg := s.serviceDeps(ctx, r, m, g, running)
	nextDisabled, err := sg.validateDisabled(name, disabled)
	if err != nil {
		return Stack{}, err
	}
	if err := s.st.Queries().SetStackMaskedUnits(ctx, store.SetStackMaskedUnitsParams{
		Name: name, MaskedUnits: encodeMasks(nextDisabled),
	}); err != nil {
		return Stack{}, err
	}
	s.writeLock(ctx)
	if g != nil {
		gm, err := decode(g.Manifest)
		if err != nil {
			return Stack{}, err
		}
		oldMasks := liveMasks(r, gm)
		newMasks := expandMasks(disabledServicesFor(nextDisabled, gm), gm)
		if err := s.writeMasks(name, newMasks); err != nil {
			return Stack{}, fmt.Errorf("writing the stack's disabled services: %w", err)
		}
		if running {
			if err := s.applyLiveMasks(ctx, r, oldMasks, newMasks); err != nil {
				return Stack{}, err
			}
		}
	}
	s.mu.Lock()
	s.unitsAt = time.Time{}
	s.mu.Unlock()
	s.log.Info("stack disabled services updated", "stack", name, "disabled", nextDisabled)
	return s.Get(ctx, name)
}

// targetManifest returns the stack's approved manifest when approved, else its
// fetched manifest (before the first approval).
func targetManifest(r store.Stack) (Manifest, error) {
	if approved, ok, err := approvedManifest(r); err != nil || ok {
		return approved, err
	}
	return decode(r.FetchedManifest)
}

// MaskUnit disables the service that owns name (mask) or enables it again.
// name is the host's name for any unit of that service (Unit.Name). Disabling
// masks and stops every unit of the service (helpers included); enabling
// unmasks the service and any disabled services it needs, and starts nothing.
// Refuses a required service (409 required_service), the stack's last enabled
// service (409 last_unit), or a service other enabled services need (409
// needed_by, naming them in needed_by).
func (s *Service) MaskUnit(ctx context.Context, name string, mask bool) error {
	stack, unit, ok := s.UnitStack(ctx, name)
	if !ok {
		return httpx.NotFound("unknown_unit", "no stack has a service unit named %q", name)
	}
	if s.host.UnitsDir == "" {
		return errors.New("no directory for disabled services is configured")
	}
	release, err := s.hold(ctx, stack)
	if err != nil {
		return err
	}
	defer release()
	r, err := s.row(ctx, stack)
	if err != nil {
		return err
	}
	g, err := s.generation(ctx, r)
	if err != nil {
		return err
	}
	if g == nil {
		return httpx.NotFound("unknown_unit", "no stack has a service unit named %q", name)
	}
	m, err := decode(g.Manifest)
	if err != nil {
		return err
	}
	svc, ok := m.ServiceFor(unit)
	if !ok {
		return httpx.NotFound("unknown_unit", "no stack has a service unit named %q", name)
	}
	running := s.isRunning(ctx, stack)
	if running && s.frozen(ctx, stack) {
		return stackFrozen(stack)
	}
	sg := s.serviceDeps(ctx, r, m, g, running)
	disabled := disabledServicesFor(storedMasks(r), m)
	if slices.Contains(disabled, svc.Unit) == mask {
		return nil
	}

	var nextDisabled []string
	if mask {
		if svc.Required {
			return httpx.Conflict("required_service", "%s is required by stack %q and cannot be disabled", svc.Unit, stack)
		}
		if len(sg.services)-len(disabled) <= 1 {
			return httpx.Conflict("last_unit", "%s is the last enabled service of stack %q; stop the stack instead", name, stack)
		}
		var deps []string
		for _, dep := range sg.dependentsOf([]string{svc.Unit}) {
			if slices.Contains(disabled, dep) {
				continue
			}
			if sg.byUnit[dep].Required {
				return httpx.Conflict("required_service", "%s is needed by required service %s of stack %q and cannot be disabled", svc.Unit, dep, stack)
			}
			deps = append(deps, dep)
		}
		if len(deps) > 0 {
			return httpx.Conflict("needed_by", "%s is needed by %s", svc.Unit, strings.Join(deps, ", ")).
				With("needed_by", deps).
				With("service", svc.Unit)
		}
		set := map[string]bool{svc.Unit: true}
		for _, u := range disabled {
			set[u] = true
		}
		nextDisabled = sg.inOrder(set)
	} else {
		toEnable := map[string]bool{svc.Unit: true}
		for _, need := range sg.needsOf([]string{svc.Unit}) {
			toEnable[need] = true
		}
		for _, u := range disabled {
			if !toEnable[u] {
				nextDisabled = append(nextDisabled, u)
			}
		}
	}

	// Keep disabled choices stored for services that only exist in a pending
	// approved update not yet built.
	toStore := slices.Clone(nextDisabled)
	if approved, hasApproved, err := approvedManifest(r); err == nil && hasApproved {
		for _, u := range disabledServicesFor(storedMasks(r), approved) {
			if _, inGen := sg.byUnit[u]; !inGen && !slices.Contains(toStore, u) {
				toStore = append(toStore, u)
			}
		}
	}

	if err := s.st.Queries().SetStackMaskedUnits(ctx, store.SetStackMaskedUnitsParams{
		Name: stack, MaskedUnits: encodeMasks(toStore),
	}); err != nil {
		return err
	}
	s.writeLock(ctx)
	oldMasks := expandMasks(disabled, m)
	newMasks := expandMasks(nextDisabled, m)
	if err := s.writeMasks(stack, newMasks); err != nil {
		return fmt.Errorf("writing the stack's disabled services: %w", err)
	}
	if running {
		if err := s.applyLiveMasks(ctx, r, oldMasks, newMasks); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.unitsAt = time.Time{}
	s.mu.Unlock()
	verb := "enabled"
	if mask {
		verb = "disabled"
	}
	s.log.Info("stack service "+verb, "stack", stack, "service", svc.Unit)
	return nil
}

func encodeMasks(masks []string) string {
	if masks == nil {
		masks = []string{}
	}
	b, _ := json.Marshal(masks)
	return string(b)
}

// applyLiveMasks updates a running stack's masks from oldMasks to newMasks,
// reloads systemd once, and stops every newly masked unit.
func (s *Service) applyLiveMasks(ctx context.Context, r store.Stack, oldMasks, newMasks []string) error {
	added, removed := diffMasks(oldMasks, newMasks)
	if len(added) == 0 && len(removed) == 0 {
		return nil
	}
	if err := s.syncLiveMasks(ctx, r, added, removed); err != nil {
		return err
	}
	if len(added) > 0 {
		return s.stopUnits(ctx, r.Name, added)
	}
	return nil
}

// syncLiveMasks makes added and removed mask links count in a running stack.
// A stack booted with the mask directory bound sees what writeMasks wrote on
// the host; one booted without it gets the links updated in its own /run,
// which its next boot replaces with the bind.
func (s *Service) syncLiveMasks(ctx context.Context, r store.Stack, added, removed []string) error {
	name := r.Name
	if !maskBound(bootedArgs(r)) {
		bin := stackProfile + "/system/sw/bin/"
		var steps [][]string
		if len(removed) > 0 {
			cmd := []string{bin + "rm", "-f", "--"}
			for _, u := range removed {
				cmd = append(cmd, stackMaskDir+"/"+u)
			}
			steps = append(steps, cmd)
		}
		if len(added) > 0 {
			steps = append(steps, []string{bin + "mkdir", "-p", "--", stackMaskDir})
			for _, u := range added {
				steps = append(steps, []string{bin + "ln", "-sfn", "--", os.DevNull, stackMaskDir + "/" + u})
			}
		}
		for _, cmd := range steps {
			args := append([]string{"--machine=" + name, "--wait", "--collect", "--quiet", "--"}, cmd...)
			if _, err := s.run(ctx, time.Minute, "systemd-run", args...); err != nil {
				return fmt.Errorf("updating masks in stack %s: %w", name, err)
			}
		}
	}
	if _, err := s.run(ctx, time.Minute, "systemctl", "--machine="+name, "daemon-reload"); err != nil {
		return fmt.Errorf("reloading systemd in stack %s: %w", name, err)
	}
	return nil
}

// stopUnits stops one or more units inside a running stack.
func (s *Service) stopUnits(ctx context.Context, name string, units []string) error {
	if len(units) == 0 {
		return nil
	}
	args := append([]string{"--machine=" + name, "stop", "--"}, units...)
	if _, err := s.run(ctx, 5*time.Minute, "systemctl", args...); err != nil {
		return fmt.Errorf("stopping %s in stack %s: %w", strings.Join(units, ", "), name, err)
	}
	return nil
}

func maskedProblem(name string) *httpx.Problem {
	return httpx.Conflict("unit_masked", "%s is disabled; enable it first", name)
}

// unitMasked reports whether unit of the stack is disabled now (either
// directly or as a member of a disabled service group).
func (s *Service) unitMasked(ctx context.Context, stack, unit string) bool {
	r, err := s.row(ctx, stack)
	if err != nil {
		return false
	}
	if m, err := s.runningManifest(ctx, r); err == nil && m.Version > 0 {
		return slices.Contains(liveMasks(r, m), unit)
	}
	return slices.Contains(storedMasks(r), unit)
}

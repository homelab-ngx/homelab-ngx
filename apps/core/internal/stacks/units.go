package stacks

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/services"
	"homelab-ngx.com/core/internal/store"
)

// Unit is one service inside a stack, as the host's service views show it.
type Unit struct {
	Stack string
	Unit  string
	// Name is what the host calls it: "<stack>-<unit>" (hostUnitName).
	Name        string
	ActiveState string
	SubState    string
	// StartedAt is zero unless the unit is active.
	StartedAt time.Time
	// Usage is its CPU and memory; nil when unknown.
	Usage *services.Usage
	// Masked: the operator disabled it (masks.go).
	Masked bool
	// Skipped: a systemd condition (Condition*= or ExecCondition=) kept it
	// from starting. Left out of the health check, like a masked unit.
	Skipped bool
	// DiskBytes is what its user owns in the stack's root at the last
	// measurement (disk.go); nil when unknown or when it runs as root.
	DiskBytes *int64
}

// unitsTTL bounds how often the service views, which poll, make the daemon
// ask every stack's systemd.
const unitsTTL = 5 * time.Second

// Units lists the service units of every stack that has been built: the
// units its manifest's health check names. They are the stack's own choice
// of what its services are. A stopped stack's units are inactive.
func (s *Service) Units(ctx context.Context) []Unit {
	return s.unitsWith(ctx, nil)
}

// unitsWith is Units reusing container states already read in l (when non-nil)
// so a cold stack list does not read host container states twice.
func (s *Service) unitsWith(ctx context.Context, l *live) []Unit {
	s.mu.Lock()
	if s.unitsAt.Add(unitsTTL).After(time.Now()) {
		out := slices.Clone(s.units)
		s.mu.Unlock()
		return s.withUsage(out)
	}
	s.mu.Unlock()

	s.unitsRefreshMu.Lock()
	defer s.unitsRefreshMu.Unlock()
	s.mu.Lock()
	if s.unitsAt.Add(unitsTTL).After(time.Now()) {
		out := slices.Clone(s.units)
		s.mu.Unlock()
		return s.withUsage(out)
	}
	s.mu.Unlock()

	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Warn("cannot list stacks for their units", "error", err)
		return nil
	}
	type target struct {
		r     store.Stack
		m     Manifest
		masks []string
	}
	targets := make([]target, 0, len(rows))
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		g, err := s.generation(ctx, r)
		if err != nil || g == nil {
			continue
		}
		m, err := s.genManifest(g)
		if err != nil || len(m.Health.Units) == 0 {
			continue
		}
		targets = append(targets, target{r: r, m: m, masks: viewEnabledRow(r, m).masks})
		names = append(names, r.Name)
	}
	perStack := make([][]Unit, len(targets))
	if len(targets) > 0 {
		if l == nil {
			l = s.newLive()
		}
		l.read(ctx, names)
		var g errgroup.Group
		g.SetLimit(stateReads)
		for i, t := range targets {
			running, isFrozen := l.state(ctx, t.r.Name)
			if !running {
				perStack[i] = buildStackUnits(t.r.Name, t.m.Health.Units, t.masks, nil)
				continue
			}
			if isFrozen {
				frozenState := make(map[string]Unit, len(t.m.Health.Units))
				for _, u := range t.m.Health.Units {
					frozenState[u] = Unit{ActiveState: "active", SubState: "frozen"}
				}
				perStack[i] = buildStackUnits(t.r.Name, t.m.Health.Units, t.masks, frozenState)
				continue
			}
			g.Go(func() error {
				state := s.unitStates(ctx, t.r.Name, t.m.Health.Units)
				perStack[i] = buildStackUnits(t.r.Name, t.m.Health.Units, t.masks, state)
				return nil
			})
		}
		_ = g.Wait()
	}
	out := slices.Concat(perStack...)
	qualify(out)
	s.mu.Lock()
	s.units, s.unitsAt = out, time.Now()
	s.mu.Unlock()
	return s.withUsage(slices.Clone(out))
}

func buildStackUnits(stack string, units, masks []string, state map[string]Unit) []Unit {
	out := make([]Unit, 0, len(units))
	for _, u := range units {
		st, ok := state[u]
		if !ok {
			st = Unit{ActiveState: "inactive", SubState: "dead"}
		}
		st.Stack, st.Unit, st.Masked = stack, u, slices.Contains(masks, u)
		if st.Masked {
			st.Skipped = false
		}
		out = append(out, st)
	}
	return out
}

// healthOf is a stack's state from its container and its service units. A
// disabled or condition-skipped unit is left out: it is meant not to run.
func healthOf(v Stack, units []Unit) StackHealth {
	h := StackHealth{Failed: []string{}}
	for _, u := range units {
		if u.Stack != v.Name || u.Masked || u.Skipped {
			continue
		}
		h.Total++
		switch u.ActiveState {
		case "active":
			h.Active++
		case "failed":
			h.Failed = append(h.Failed, u.Name)
		}
	}
	switch {
	case v.AppData != nil && v.AppData.State == AppDataWaiting && !v.Running:
		h.State = StackWaiting
	case v.Generation == 0:
		h.State = StackNotInstalled
	case v.AppData != nil && (v.AppData.State == AppDataReadOnly || v.AppData.State == AppDataMissing) && !v.Running:
		h.State = StackStopped
	case !v.Running && v.WantRunning:
		h.State = StackStarting
	case !v.Running:
		h.State = StackStopped
	case v.Frozen:
		h.State = StackFrozen
	case len(h.Failed) > 0 || h.Active < h.Total:
		h.State = StackDegraded
	default:
		h.State = StackRunning
	}
	return h
}

// withUsage puts each unit's latest CPU and memory, and its last measured
// disk use, on it.
func (s *Service) withUsage(us []Unit) []Unit {
	for i := range us {
		us[i].Usage = s.usageOf(us[i].Stack + "/" + us[i].Unit)
		us[i].DiskBytes = s.diskOf(us[i].Stack, us[i].Unit)
	}
	return us
}

// qualify names every unit "<stack>-<unit>", so a name never depends on
// which other stacks are installed. A unit already named after its stack
// (immich-server in immich) keeps its name.
func qualify(units []Unit) {
	for i, u := range units {
		units[i].Name = hostUnitName(u.Stack, u.Unit)
	}
}

// hostUnitName is the host's name for unit inside stack.
func hostUnitName(stack, unit string) string {
	if strings.HasPrefix(unit, stack+"-") {
		return unit
	}
	return stack + "-" + unit
}

// unitStates reads the state of units inside a running stack: over the
// container's D-Bus socket on a host, or with `systemctl --machine= show`
// otherwise.
func (s *Service) unitStates(ctx context.Context, stack string, units []string) map[string]Unit {
	if s.bus != nil {
		out, err := s.bus.unitStates(ctx, stack, units)
		if err == nil {
			return out
		}
		s.log.Warn("reading stack units over D-Bus failed, falling back to systemctl", "stack", stack, "error", err)
	}
	return s.unitStatesExec(ctx, stack, units)
}

// parseSystemctlShow splits `systemctl show` output into per-unit property
// maps, skipping blocks without an Id.
func parseSystemctlShow(stdout string) []map[string]string {
	var out []map[string]string
	for _, block := range strings.Split(stdout, "\n\n") {
		p := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				p[k] = v
			}
		}
		if p["Id"] != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseSystemdUnixSec parses a `systemctl show --timestamp=unix` timestamp
// ("@<seconds>"), returning ok=false when empty, zero, or invalid.
func parseSystemdUnixSec(s string) (int64, bool) {
	sec, err := strconv.ParseInt(strings.TrimPrefix(s, "@"), 10, 64)
	return sec, err == nil && sec > 0
}

func (s *Service) unitStatesExec(ctx context.Context, stack string, units []string) map[string]Unit {
	args := append([]string{"--machine=" + stack, "show",
		"--property=Id,LoadState,ActiveState,SubState,Result,ConditionResult,ConditionTimestampMonotonic,ActiveEnterTimestampMonotonic,ActiveEnterTimestamp", "--timestamp=unix", "--"}, units...)
	res, err := s.r.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: "systemctl", Args: args})
	out := map[string]Unit{}
	if err != nil {
		return out
	}
	for _, p := range parseSystemctlShow(res.Stdout) {
		u := Unit{
			ActiveState: p["ActiveState"],
			SubState:    p["SubState"],
			Skipped:     unitConditionSkipped(p),
		}
		if sec, ok := parseSystemdUnixSec(p["ActiveEnterTimestamp"]); ok && u.ActiveState == "active" {
			u.StartedAt = time.Unix(sec, 0)
		}
		out[p["Id"]] = u
	}
	return out
}

// unitConditionSkipped reports whether systemd's properties show a loaded unit
// whose start was skipped by Condition*= or ExecCondition=.
//
// Proved in a NixOS stack container (systemd 261.3):
//   - Condition*= unmet leaves LoadState=loaded, ActiveState=inactive,
//     ConditionResult=no, and ConditionTimestampMonotonic > 0 (Result=success).
//   - ExecCondition= exiting 1..254 leaves LoadState=loaded, ActiveState=inactive,
//     Result=exec-condition, ConditionResult=no, ConditionTimestampMonotonic > 0.
//   - Both a nonexistent unit (LoadState=not-found) and a unit systemd has not
//     attempted to start yet (e.g. still booting) also report
//     ActiveState=inactive and ConditionResult=no, but with
//     ConditionTimestampMonotonic=0. Checking LoadState=loaded and a non-zero
//     ConditionTimestampMonotonic (or Result=exec-condition) avoids treating
//     those as skipped.
//   - Failed, ExecCondition=255, Assert*=-failed, exited-0, and manually
//     stopped units all return false.
func unitConditionSkipped(p map[string]string) bool {
	if p["LoadState"] != "loaded" || p["ActiveState"] != "inactive" {
		return false
	}
	if p["Result"] == "exec-condition" {
		return true
	}
	return p["ConditionResult"] == "no" && p["ConditionTimestampMonotonic"] != "" && p["ConditionTimestampMonotonic"] != "0"
}

// UnitStack returns the stack a service unit belongs to and the unit's name
// inside it. name is the host's name for it (Unit.Name) and may leave out the
// ".service" suffix.
func (s *Service) UnitStack(ctx context.Context, name string) (stack, unit string, ok bool) {
	for _, u := range s.Units(ctx) {
		if u.Name == name || u.Name == name+".service" {
			return u.Stack, u.Unit, true
		}
	}
	return "", "", false
}

// UnitAction starts, stops or restarts one of a stack's service units. A
// disabled one cannot be started or restarted.
func (s *Service) UnitAction(ctx context.Context, name, action string) error {
	stack, unit, ok := s.UnitStack(ctx, name)
	if !ok {
		return httpx.NotFound("unknown_unit", "no stack has a service unit named %q", name)
	}
	if action != "start" && action != "stop" && action != "restart" {
		return httpx.BadRequest("invalid_action", "%q is not start, stop or restart", action)
	}
	if action != "stop" && s.unitMasked(ctx, stack, unit) {
		return maskedProblem(name)
	}
	if !s.isRunning(ctx, stack) {
		return httpx.Conflict("stack_stopped", "stack %q is not running; start the stack first", stack)
	}
	if s.frozen(ctx, stack) {
		return stackFrozen(stack)
	}
	if _, err := s.run(ctx, 5*time.Minute, "systemctl", "--machine="+stack, action, "--", unit); err != nil {
		return fmt.Errorf("%s %s in stack %s: %w", action, unit, stack, err)
	}
	s.mu.Lock()
	s.unitsAt = time.Time{}
	s.mu.Unlock()
	s.log.Info("stack unit "+action, "stack", stack, "unit", unit)
	return nil
}

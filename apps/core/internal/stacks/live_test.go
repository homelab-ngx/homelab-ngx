package stacks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"homelab-ngx.com/core/internal/cmdrunner"
)

// The list reads every container's state in one batch, however many stacks
// there are and however they are linked: neither per-pair nor per-stack
// systemctl processes are started.
func TestListReadsEachContainerStateOnce(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()
	for _, name := range []string{"media", "books"} {
		fs.set("mmmmmmm1", `{"version":"1.0","name":"`+name+`","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"`+name+`.example.com","port":8096}]}}`)
		if _, err := svc.Add(ctx, "github:o/"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	fs.set("aaaaaaa1", immichManifest)
	finished(t, svc, svc.Start)
	if _, err := svc.AddLink(ctx, "immich", StackLinkAdd{Target: "media", TwoWay: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddLink(ctx, "books", StackLinkAdd{Target: "media"}); err != nil {
		t.Fatal(err)
	}
	svc.Units(ctx) // the units' own reads are cached; keep them out of the count

	beforeActive := len(h.CallsMatching("systemctl", "is-active"))
	beforeShow := len(h.CallsMatching("systemctl", "show", "--property=Id,FreezerState,ActiveEnterTimestamp"))
	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("stacks = %d, want 3", len(list))
	}
	if got := len(h.CallsMatching("systemctl", "is-active")) - beforeActive; got != 1 {
		t.Errorf("systemctl is-active ran %d times for 3 stacks, want 1", got)
	}
	if got := len(h.CallsMatching("systemctl", "show", "--property=Id,FreezerState,ActiveEnterTimestamp")) - beforeShow; got != 1 {
		t.Errorf("systemctl show FreezerState ran %d times for 3 stacks, want 1", got)
	}
	// The harness's one answer serves every unit, so all three run; each
	// link shows its peer's state.
	for _, s := range list {
		if !s.Running {
			t.Errorf("%s: not running", s.Name)
		}
		for _, l := range s.Links {
			if !l.Running || l.Idle {
				t.Errorf("%s: link to %s = %+v", s.Name, l.Target, l)
			}
		}
	}
	if n := len(list[1].Links); list[1].Name != "immich" || n != 1 {
		t.Errorf("immich links = %d, want 1", n)
	}
	if n := len(list[2].Links); list[2].Name != "media" || n != 2 {
		t.Errorf("media links = %d, want 2", n)
	}
}

func TestListAndFrozenBatchStatesForManyStacks(t *testing.T) {
	t.Parallel()
	svc, fs, h := newServiceOn(t)
	ctx := context.Background()

	running := map[string]bool{}
	frozen := map[string]bool{}
	for i := range 25 {
		name := fmt.Sprintf("app%02d", i)
		fs.set("rev00001", fmt.Sprintf(`{"version":"1.0","name":%q,"nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"%s.example.com","port":8080}]}}`, name, name))
		if _, err := svc.Add(ctx, "github:o/"+name, name); err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 {
			running[name] = true
		}
		if i%6 == 0 {
			frozen[name] = true
		}
	}

	// Longer prefixes beat newFakeHost's default rules.
	h.On("systemctl", "is-active", unitName("app00")).Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		var lines []string
		anyActive := false
		for _, u := range c.Args[1:] {
			name := strings.TrimSuffix(strings.TrimPrefix(u, "homelab-stack-"), ".service")
			if running[name] {
				lines = append(lines, "active")
				anyActive = true
			} else {
				lines = append(lines, "inactive")
			}
		}
		out := strings.Join(lines, "\n") + "\n"
		if anyActive {
			return ok(out)
		}
		return fail(3, out)
	})
	h.On("systemctl", "show", "--property=Id,FreezerState,ActiveEnterTimestamp", "--timestamp=unix", "--", scopeName("app00")).Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		var blocks []string
		for _, a := range c.Args {
			if name, ok := strings.CutSuffix(a, ".scope"); ok {
				fs := "running"
				if frozen[name] {
					fs = "frozen"
				}
				blocks = append(blocks, "Id="+a+"\nFreezerState="+fs)
			} else if strings.HasPrefix(a, "homelab-stack-") && strings.HasSuffix(a, ".service") {
				blocks = append(blocks, "Id="+a+"\nActiveEnterTimestamp=@1730000000")
			}
		}
		return cmdrunner.Result{Stdout: strings.Join(blocks, "\n\n") + "\n"}, nil
	})

	beforeActive := len(h.CallsMatching("systemctl", "is-active"))
	beforeShow := len(h.CallsMatching("systemctl", "show", "--property=Id,FreezerState,ActiveEnterTimestamp"))
	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 25 {
		t.Fatalf("stacks = %d, want 25", len(list))
	}
	if got := len(h.CallsMatching("systemctl", "is-active")) - beforeActive; got != 1 {
		t.Errorf("List ran systemctl is-active %d times for 25 stacks, want 1", got)
	}
	if got := len(h.CallsMatching("systemctl", "show", "--property=Id,FreezerState,ActiveEnterTimestamp")) - beforeShow; got != 1 {
		t.Errorf("List ran systemctl show FreezerState %d times for 25 stacks, want 1", got)
	}
	for _, s := range list {
		if s.Running != running[s.Name] || s.Frozen != frozen[s.Name] {
			t.Errorf("%s: got running=%v frozen=%v, want running=%v frozen=%v",
				s.Name, s.Running, s.Frozen, running[s.Name], frozen[s.Name])
		}
		if s.Running && (s.StartedAt == nil || s.StartedAt.Unix() != 1730000000) {
			t.Errorf("%s: started_at = %v, want @1730000000", s.Name, s.StartedAt)
		}
		if !s.Running && s.StartedAt != nil {
			t.Errorf("%s: stopped stack has started_at = %v", s.Name, s.StartedAt)
		}
	}

	beforeActive = len(h.CallsMatching("systemctl", "is-active"))
	beforeShow = len(h.CallsMatching("systemctl", "show", "--property=Id,FreezerState,ActiveEnterTimestamp"))
	gotFrozen := svc.Frozen(ctx)
	if got := len(h.CallsMatching("systemctl", "is-active")) - beforeActive; got != 1 {
		t.Errorf("Frozen ran systemctl is-active %d times for 25 stacks, want 1", got)
	}
	if got := len(h.CallsMatching("systemctl", "show", "--property=Id,FreezerState,ActiveEnterTimestamp")) - beforeShow; got != 1 {
		t.Errorf("Frozen ran systemctl show FreezerState %d times for 25 stacks, want 1", got)
	}
	wantFrozen := []string{"app00", "app06", "app12", "app18", "app24"}
	if !slices.Equal(gotFrozen, wantFrozen) {
		t.Errorf("Frozen = %v, want %v", gotFrozen, wantFrozen)
	}
}

type fakeStateBus struct {
	mu             sync.Mutex
	states         map[string]containerState
	units          map[string]map[string]Unit
	containerCalls int
	unitCalls      int
	unitStacks     []string
	errContainer   error
	errUnitStates  error
}

func (f *fakeStateBus) containerStates(_ context.Context, names []string) (map[string]containerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containerCalls++
	if f.errContainer != nil {
		return nil, f.errContainer
	}
	out := make(map[string]containerState, len(names))
	for _, name := range names {
		out[name] = f.states[name]
	}
	return out, nil
}

func (f *fakeStateBus) unitState(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errContainer != nil {
		return "", f.errContainer
	}
	if f.states[name].running {
		return "active", nil
	}
	return "inactive", nil
}

func (f *fakeStateBus) frozen(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errContainer != nil {
		return false, f.errContainer
	}
	return f.states[name].frozen, nil
}

func (f *fakeStateBus) unitStates(_ context.Context, stack string, _ []string) (map[string]Unit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unitCalls++
	f.unitStacks = append(f.unitStacks, stack)
	if f.errUnitStates != nil {
		return nil, f.errUnitStates
	}
	out := map[string]Unit{}
	for k, v := range f.units[stack] {
		out[k] = v
	}
	return out, nil
}

func TestStateBusReadsListAndColdUnitsWithZeroProcesses(t *testing.T) {
	t.Parallel()
	svc, fs, h := newServiceOn(t)
	ctx := context.Background()

	// Install and build 24 stacks (12 running, 2 of them frozen, 12 stopped).
	bus := &fakeStateBus{
		states: map[string]containerState{},
		units:  map[string]map[string]Unit{},
	}
	startedAt := time.Unix(1730000000, 0)
	for i := range 24 {
		name := fmt.Sprintf("svc%02d", i)
		unit := name + "-app.service"
		aux := name + "-aux.service"
		m := fmt.Sprintf(`{"version":"1.0","name":%q,"nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"%s.example.com","port":8080}]},"health":{"units":[%q,%q]}}`, name, name, unit, aux)
		fs.set("rev00001", m)
		if _, err := svc.Add(ctx, "github:o/"+name, name); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Approve(ctx, name, "rev00001"); err != nil {
			t.Fatal(err)
		}
		h.On("systemctl", "--machine="+name, "is-active").Reply("active\n")
		finishedOn(t, svc, name, svc.Start)
		switch {
		case i < 2:
			bus.states[name] = containerState{running: true, frozen: true}
		case i < 12:
			bus.states[name] = containerState{running: true}
			bus.units[name] = map[string]Unit{
				unit: {ActiveState: "active", SubState: "running", StartedAt: startedAt},
				aux:  {ActiveState: "inactive", SubState: "dead", Skipped: true},
			}
		default:
			bus.states[name] = containerState{}
		}
	}
	svc.bus = bus

	// Cold GET /api/stacks: zero systemctl processes, one host batch read
	// shared between List and Units, and container D-Bus only for the 10
	// running non-frozen stacks.
	svc.mu.Lock()
	svc.unitsAt = time.Time{}
	svc.mu.Unlock()
	beforeCmds := len(h.CallsMatching("systemctl"))
	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 24 {
		t.Fatalf("stacks = %d, want 24", len(list))
	}
	if got := len(h.CallsMatching("systemctl")) - beforeCmds; got != 0 {
		t.Errorf("cold List started %d systemctl processes, want 0", got)
	}
	if bus.containerCalls != 1 {
		t.Errorf("cold List called containerStates %d times, want 1 (shared with Units)", bus.containerCalls)
	}
	if bus.unitCalls != 10 {
		t.Errorf("cold List called unitStates %d times, want 10 (only running non-frozen)", bus.unitCalls)
	}
	for _, s := range list {
		want := bus.states[s.Name]
		if s.Running != want.running || s.Frozen != want.frozen {
			t.Errorf("%s: running=%v frozen=%v, want %+v", s.Name, s.Running, s.Frozen, want)
		}
		switch {
		case want.frozen:
			if s.Health.State != StackFrozen {
				t.Errorf("%s: health = %s, want frozen", s.Name, s.Health.State)
			}
		case want.running:
			// Aux is condition-skipped, so only 1 unit counts toward health.
			if s.Health.State != StackRunning || s.Health.Active != 1 || s.Health.Total != 1 {
				t.Errorf("%s: health = %+v, want running 1/1", s.Name, s.Health)
			}
		default:
			if s.Health.State != StackStarting { // WantRunning=1 from Start, container stopped
				t.Errorf("%s: health = %s, want starting", s.Name, s.Health.State)
			}
		}
	}

	// Cold GET /api/services (Units): zero systemctl processes, one host
	// batch read, container D-Bus for the 10 running non-frozen stacks.
	svc.mu.Lock()
	svc.unitsAt = time.Time{}
	svc.mu.Unlock()
	bus.containerCalls, bus.unitCalls = 0, 0
	beforeCmds = len(h.CallsMatching("systemctl"))
	units := svc.Units(ctx)
	if got := len(h.CallsMatching("systemctl")) - beforeCmds; got != 0 {
		t.Errorf("cold Units started %d systemctl processes, want 0", got)
	}
	if bus.containerCalls != 1 {
		t.Errorf("cold Units called containerStates %d times, want 1", bus.containerCalls)
	}
	if bus.unitCalls != 10 {
		t.Errorf("cold Units called unitStates %d times, want 10", bus.unitCalls)
	}
	if len(units) != 48 {
		t.Fatalf("units = %d, want 48", len(units))
	}
	byName := map[string]Unit{}
	for _, u := range units {
		byName[u.Name] = u
	}
	if u := byName["svc00-app.service"]; u.ActiveState != "active" || u.SubState != "frozen" {
		t.Errorf("frozen stack unit = %+v", u)
	}
	if u := byName["svc02-app.service"]; u.ActiveState != "active" || !u.StartedAt.Equal(startedAt) {
		t.Errorf("running stack unit = %+v", u)
	}
	if u := byName["svc02-aux.service"]; !u.Skipped {
		t.Errorf("skipped unit = %+v", u)
	}
	if u := byName["svc12-app.service"]; u.ActiveState != "inactive" || u.SubState != "dead" {
		t.Errorf("stopped stack unit = %+v", u)
	}
}

func TestStateBusFallsBackToBatchedSystemctl(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	finished(t, svc, svc.Start)

	svc.bus = &fakeStateBus{
		errContainer:  errors.New("bus unavailable"),
		errUnitStates: errors.New("container bus unavailable"),
	}
	h.On("systemctl", "--machine=immich", "show").Reply(
		"Id=immich-server.service\nLoadState=loaded\nActiveState=active\nSubState=running\nActiveEnterTimestamp=@1730000000\n",
	)
	svc.mu.Lock()
	svc.unitsAt = time.Time{}
	svc.mu.Unlock()

	beforeActive := len(h.CallsMatching("systemctl", "is-active"))
	beforeMachine := len(h.CallsMatching("systemctl", "--machine=immich", "show"))
	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].Running || list[0].Health.State != StackRunning {
		t.Fatalf("fallback list = %+v", list)
	}
	if got := len(h.CallsMatching("systemctl", "is-active")) - beforeActive; got != 1 {
		t.Errorf("fallback is-active calls = %d, want 1", got)
	}
	if got := len(h.CallsMatching("systemctl", "--machine=immich", "show")) - beforeMachine; got != 1 {
		t.Errorf("fallback machine show calls = %d, want 1", got)
	}
}

func TestSystemdBusLiveHost(t *testing.T) {
	t.Parallel()
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Skipf("no host system bus: %v", err)
	}
	defer conn.Close()

	ctx := context.Background()
	bus := &systemdBus{}
	names := make([]string, 25)
	for i := range names {
		names[i] = fmt.Sprintf("nonexistent-homelab-test-%02d", i)
	}
	states, err := bus.containerStates(ctx, names)
	if err != nil {
		t.Fatalf("containerStates over host D-Bus: %v", err)
	}
	if len(states) != 25 {
		t.Fatalf("len(states) = %d, want 25", len(states))
	}
	for _, name := range names {
		if st := states[name]; st.running || st.frozen {
			t.Errorf("%s: got %+v, want stopped", name, st)
		}
	}

	got, err := readUnitStatesBus(ctx, conn, []string{"systemd-journald.service", "nonexistent-homelab-test.service"})
	if err != nil {
		t.Fatalf("readUnitStatesBus: %v", err)
	}
	if u, ok := got["nonexistent-homelab-test.service"]; !ok || u.ActiveState != "inactive" || u.Skipped {
		t.Errorf("nonexistent unit = %+v (ok=%v)", u, ok)
	}
	if u, ok := got["systemd-journald.service"]; ok && u.ActiveState == "active" && u.StartedAt.IsZero() {
		t.Errorf("active systemd-journald.service missing StartedAt: %+v", u)
	}
}

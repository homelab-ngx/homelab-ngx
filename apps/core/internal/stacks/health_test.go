package stacks

import (
	"context"
	"slices"
	"testing"
)

func TestHealthIsTheContainerAndItsServicesTogether(t *testing.T) {
	unit := func(name, state string, masked bool) Unit {
		return Unit{Stack: "immich", Unit: name, Name: "immich-" + name, ActiveState: state, Masked: masked}
	}
	up := Stack{Name: "immich", Generation: 2, Running: true, WantRunning: true}
	cases := []struct {
		name   string
		stack  Stack
		units  []Unit
		state  StackHealthState
		counts [2]int
		failed []string
	}{
		{"never built", Stack{Name: "immich"}, nil, StackNotInstalled, [2]int{0, 0}, nil},
		{"stopped", Stack{Name: "immich", Generation: 2}, []Unit{unit("server", "inactive", false)}, StackStopped, [2]int{0, 1}, nil},
		{"wanted and down", Stack{Name: "immich", Generation: 2, WantRunning: true}, nil, StackStarting, [2]int{0, 0}, nil},
		{"all active", up, []Unit{unit("server", "active", false), unit("ml", "active", false)}, StackRunning, [2]int{2, 2}, nil},
		{"one not up yet", up, []Unit{unit("server", "active", false), unit("ml", "activating", false)}, StackDegraded, [2]int{1, 2}, nil},
		{"one failed", up, []Unit{unit("server", "active", false), unit("ml", "failed", false)}, StackDegraded, [2]int{1, 2}, []string{"immich-ml"}},
		{"a disabled one is not counted", up, []Unit{unit("server", "active", false), unit("ml", "inactive", true)}, StackRunning, [2]int{1, 1}, nil},
		{"another stack's are not counted", up, []Unit{unit("server", "active", false), {Stack: "git", Unit: "gitea", ActiveState: "failed"}}, StackRunning, [2]int{1, 1}, nil},
		{"frozen", Stack{Name: "immich", Generation: 2, Running: true, Frozen: true}, []Unit{unit("server", "active", false)}, StackFrozen, [2]int{1, 1}, nil},
	}
	for _, c := range cases {
		h := healthOf(c.stack, c.units)
		if h.State != c.state || h.Active != c.counts[0] || h.Total != c.counts[1] || !slices.Equal(h.Failed, c.failed) {
			t.Errorf("%s: %+v", c.name, h)
		}
		if h.Failed == nil {
			t.Errorf("%s: failed is null in the answer", c.name)
		}
	}
}

// The stack's own answer says it runs the moment its start has ended; a
// reader does not wait for the services to be read again.
func TestAStackIsRunningInTheAnswerThatSaysItsStartEnded(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	h.On("systemctl", "--machine=immich", "show").Reply("Id=immich-server.service\nActiveState=active\nSubState=running\n")
	// Read while it is stopped, so the units are remembered as inactive.
	if s, err := svc.Get(context.Background(), "immich"); err != nil || s.Health.State != StackNotInstalled {
		t.Fatalf("before: %+v, %v", s.Health, err)
	}
	svc.Units(context.Background())
	s := finished(t, svc, svc.Start)
	if s.Health.State != StackRunning || s.Health.Active != s.Health.Total || s.Health.Total == 0 {
		t.Errorf("after the start ended: %+v", s.Health)
	}
}
